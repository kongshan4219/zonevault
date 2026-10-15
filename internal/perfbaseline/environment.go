package perfbaseline

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"zonevault/internal/storage"
)

const GiB = int64(1 << 30)

const swapPolicy = "shared-host: swap-in recorded; zero swap-out during 60-second preflight"

func preflightSwapError(before, after map[string]int64) error {
	if after["pswpin"] < before["pswpin"] || after["pswpout"] < before["pswpout"] {
		return fmt.Errorf("swap counters decreased during preflight")
	}
	if after["pswpout"] != before["pswpout"] {
		return fmt.Errorf("swap-out occurred during 60 second preflight")
	}
	return nil
}

func readText(path string) string { b, _ := os.ReadFile(path); return strings.TrimSpace(string(b)) }
func numbers(path string) map[string]int64 {
	m := map[string]int64{}
	for _, line := range strings.Split(readText(path), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		n, e := strconv.ParseInt(f[1], 10, 64)
		if e != nil {
			continue
		}
		if len(f) > 2 && f[2] == "kB" {
			n *= 1024
		}
		m[strings.TrimSuffix(f[0], ":")] = n
	}
	return m
}
func process(pid int) map[string]any {
	d := fmt.Sprintf("/proc/%d", pid)
	fds, _ := os.ReadDir(d + "/fd")
	return map[string]any{"pid": pid, "stat": readText(d + "/stat"), "status": numbers(d + "/status"), "io": numbers(d + "/io"), "fds": len(fds)}
}
func host() map[string]any {
	var fs unix.Statfs_t
	_ = unix.Statfs("/srv/cache", &fs)
	return map[string]any{"utc": time.Now().UTC(), "ns": mono(), "memory": numbers("/proc/meminfo"), "vmstat": numbers("/proc/vmstat"), "cpu": readText("/proc/stat"), "diskstats": readText("/proc/diskstats"), "pressureCPU": readText("/proc/pressure/cpu"), "pressureIO": readText("/proc/pressure/io"), "pressureMemory": readText("/proc/pressure/memory"), "cacheFreeBytes": uint64(fs.Bavail) * uint64(fs.Bsize)}
}

// competingProcesses 必须在宿主可见的 /proc 中运行；不停止或重配任何别人的进程。
func competingProcesses(ownServer int) ([]string, error) {
	entries, e := os.ReadDir("/proc")
	if e != nil {
		return nil, e
	}
	var found []string
	for _, x := range entries {
		pid, e := strconv.Atoi(x.Name())
		if e != nil || pid == os.Getpid() || pid == ownServer {
			continue
		}
		comm := readText(filepath.Join("/proc", x.Name(), "comm"))
		exe, _ := os.Readlink(filepath.Join("/proc", x.Name(), "exe"))
		cmd := readText(filepath.Join("/proc", x.Name(), "cmdline"))
		if strings.Contains(comm, "zonevaultd") || strings.Contains(filepath.Base(exe), "zonevaultd") || strings.HasSuffix(comm, ".test") || (comm == "go" && (strings.Contains(cmd, "\x00test") || strings.Contains(cmd, "\x00build"))) || comm == "compile" || comm == "link" {
			found = append(found, fmt.Sprintf("%d:%s", pid, comm))
		}
	}
	return found, nil
}
func resourceCheck(minMemory int64, ownServer int) error {
	if n := numbers("/proc/meminfo")["MemAvailable"]; n < minMemory {
		return fmt.Errorf("MemAvailable=%d below required %d", n, minMemory)
	}
	var fs unix.Statfs_t
	if e := unix.Statfs("/srv/cache", &fs); e != nil {
		return e
	}
	if uint64(fs.Bavail)*uint64(fs.Bsize) < 8<<30 {
		return fmt.Errorf("/srv/cache free space below 8 GiB reserve")
	}
	p, e := competingProcesses(ownServer)
	if e != nil {
		return e
	}
	if len(p) > 0 {
		return fmt.Errorf("other service/test/build processes: %v", p)
	}
	return nil
}
func preflight(ctx context.Context, dir string, smoke bool) error {
	min := 2 * GiB
	seconds := 60
	if smoke {
		min = 512 << 20
		seconds = 1
	}
	rows := []map[string]any{}
	before := numbers("/proc/vmstat")
	for i := 0; i <= seconds; i++ {
		rows = append(rows, host())
		e := resourceCheck(min, 0)
		if e != nil {
			_ = writeJSON(filepath.Join(dir, "preflight.json"), map[string]any{"status": "blocked", "reason": e.Error(), "samples": rows})
			return e
		}
		if i == seconds {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	after := numbers("/proc/vmstat")
	e := error(nil)
	if !smoke {
		e = preflightSwapError(before, after)
	}
	s := "ready"
	if e != nil {
		s = "blocked"
	}
	_ = writeJSON(filepath.Join(dir, "preflight.json"), map[string]any{"status": s, "swapPolicy": swapPolicy, "swapInPages": after["pswpin"] - before["pswpin"], "swapOutPages": after["pswpout"] - before["pswpout"], "samples": rows})
	return e
}

// realDevice 只接受已授权的稳定身份；非空 zone 直接停止，不代用户清除既有数据。
func realDevice() (*storage.ProbeResult, error) {
	s := &storage.Scanner{}
	entries, e := os.ReadDir("/sys/block")
	if e != nil {
		return nil, e
	}
	for _, x := range entries {
		p, e := s.Probe("/dev/" + x.Name())
		if e != nil || p.DeviceID != "naa.5000cca274c1e7e1" {
			continue
		}
		if p.Serial != "VFG45YYC" || p.Model != "HSH721414ALN6M0" || p.Type != storage.TypeHMSMR || p.ZoneSizeBytes != 256<<20 || p.LogicalBlockSize != 4096 || (p.MountPoint == nil || *p.MountPoint == "") {
			return nil, fmt.Errorf("authorized device identity/geometry mismatch: %+v", p)
		}
		zs, e := zoneSizes(*p.MountPoint)
		if e != nil {
			return nil, e
		}
		if len(zs) != 51632 {
			return nil, fmt.Errorf("expected 51632 sequential zones, got %d", len(zs))
		}
		for z, n := range zs {
			if n != 0 {
				return nil, fmt.Errorf("device has nonempty zone %s (%d bytes); preserve existing data", z, n)
			}
		}
		if users := deviceUsers(p.DevicePath, *p.MountPoint); len(users) > 0 {
			return nil, fmt.Errorf("authorized device is in use: %v", users)
		}
		return p, nil
	}
	return nil, fmt.Errorf("authorized device identity not found")
}

func deviceUsers(device, mount string) []string {
	var users []string
	ps, _ := os.ReadDir("/proc")
	for _, p := range ps {
		if _, e := strconv.Atoi(p.Name()); e != nil || p.Name() == strconv.Itoa(os.Getpid()) {
			continue
		}
		base := filepath.Join("/proc", p.Name())
		fds, _ := os.ReadDir(filepath.Join(base, "fd"))
		for _, fd := range fds {
			target, e := os.Readlink(filepath.Join(base, "fd", fd.Name()))
			if e == nil && (target == device || strings.HasPrefix(target, mount+"/")) {
				users = append(users, p.Name()+":"+readText(base+"/comm"))
				break
			}
		}
	}
	return users
}
func zoneSizes(mount string) (map[string]int64, error) {
	es, e := os.ReadDir(filepath.Join(mount, "seq"))
	if e != nil {
		return nil, e
	}
	m := map[string]int64{}
	for _, x := range es {
		if x.Type()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("symlink in zone directory")
		}
		i, e := x.Info()
		if e != nil {
			return nil, e
		}
		if !i.Mode().IsRegular() {
			return nil, fmt.Errorf("nonregular zone")
		}
		m[x.Name()] = i.Size()
	}
	return m, nil
}
func synthetic(root string, zones int) (string, string, error) {
	name := "zvperf"
	base := filepath.Join(root, "sys", name)
	attrs := map[string]string{"device/wwid": "zvperf-independent-device", "device/serial": "zvperf", "device/model": "synthetic", "device/vendor": "test", "queue/zoned": "host-managed", "queue/chunk_sectors": "524288", "queue/nr_zones": strconv.Itoa(zones), "queue/max_open_zones": "128", "queue/logical_block_size": "4096", "size": strconv.FormatInt(int64(zones)*524288, 10)}
	for p, v := range attrs {
		p = filepath.Join(base, p)
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			return "", "", e
		}
		if e := os.WriteFile(p, []byte(v+"\n"), 0600); e != nil {
			return "", "", e
		}
	}
	mount := filepath.Join(root, "zones")
	if e := os.MkdirAll(filepath.Join(mount, "seq"), 0700); e != nil {
		return "", "", e
	}
	for i := 0; i < zones; i++ {
		f, e := os.OpenFile(filepath.Join(mount, "seq", strconv.Itoa(i)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return "", "", e
		}
		if e = f.Close(); e != nil {
			return "", "", e
		}
	}
	e := os.WriteFile(filepath.Join(root, "mounts"), []byte("/dev/"+name+" "+mount+" zonefs rw 0 0\n"), 0600)
	return mount, "zvperf-independent-device", e
}
func copyFile(src, dst string) error {
	a, e := os.Open(src)
	if e != nil {
		return e
	}
	defer a.Close()
	b, e := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, e = io.Copy(b, a)
	ce := b.Close()
	if e != nil {
		return e
	}
	return ce
}
func fileSizes(root string) map[string]int64 {
	m := map[string]int64{}
	for _, n := range []string{"metadata.db", "metadata.db-wal", "metadata.db-shm"} {
		if s, e := os.Stat(filepath.Join(root, n)); e == nil {
			m[n] = s.Size()
		}
	}
	return m
}
func allocated(root string) (logical, physical int64, err error) {
	err = filepath.Walk(root, func(_ string, i os.FileInfo, e error) error {
		if e != nil {
			return e
		}
		if i.Mode().IsRegular() {
			logical += i.Size()
			if s, ok := i.Sys().(*syscall.Stat_t); ok {
				physical += s.Blocks * 512
			} else {
				var v unix.Stat_t
				if e := unix.Stat(filepath.Join(root, i.Name()), &v); e == nil {
					physical += v.Blocks * 512
				}
			}
		}
		return nil
	})
	return
}
func decodeJSON(path string, out any) error {
	b, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, out)
}
