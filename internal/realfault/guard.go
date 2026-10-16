// Package realfault 限定 Issue #33 真盘专项入口；不参与普通服务或模拟故障入口。
package realfault

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const DeviceID = "naa.5000cca274c1e7e1"
const ZoneSize = 256 * 1024 * 1024

// Target 由持有专项锁的父控制器生成，不接受任意设备的授权推导。
type Target struct {
	Mount       string `json:"mount"`
	Device      string `json:"device"`
	ParentPID   int    `json:"parentPID"`
	ParentStart string `json:"parentStart"`
}

// Validate 每次启动重新核对专用目录、父进程和授权盘稳定身份，不写任何设备。
func Validate(root string) (Target, error) {
	var t Target
	bad := errors.New("real fault fixture or authorized device identity mismatch")
	if filepath.Dir(root) != "/srv/cache/zonevault-sqlite-tests" || !strings.HasPrefix(filepath.Base(root), "zvtest-real-fault-") {
		return t, bad
	}
	for _, sub := range []string{"", "upload-cache", "fixture.owner", "target.json"} {
		p := filepath.Join(root, sub)
		real, err := filepath.EvalSymlinks(p)
		if err != nil || real != p {
			return t, bad
		}
	}
	b, err := os.ReadFile(filepath.Join(root, "fixture.owner"))
	if err != nil || string(b) != "zonevault-sqlite-fixture-v1\n" {
		return t, bad
	}
	b, err = os.ReadFile(filepath.Join(root, "target.json"))
	if err != nil || json.Unmarshal(b, &t) != nil {
		return t, bad
	}
	if t.ParentPID != os.Getppid() {
		return t, bad
	}
	b, err = os.ReadFile(fmt.Sprintf("/proc/%d/stat", t.ParentPID))
	if err != nil {
		return t, err
	}
	// comm 可以含空格，字段从最后一个右括号后开始计算。
	fields := strings.Fields(string(b)[strings.LastIndex(string(b), ")")+1:])
	if len(fields) < 20 || fields[19] != t.ParentStart {
		return t, bad
	}
	byID, err := filepath.EvalSymlinks("/dev/disk/by-id/wwn-0x5000cca274c1e7e1")
	if err != nil || t.Device != byID {
		return t, bad
	}
	base := filepath.Join("/sys/class/block", filepath.Base(byID))
	for name, want := range map[string]string{"device/wwid": DeviceID, "device/serial": "VFG45YYC", "device/model": "HSH721414ALN6M0", "queue/zoned": "host-managed", "queue/chunk_sectors": strconv.Itoa(ZoneSize / 512), "queue/nr_zones": "52156"} {
		v, e := os.ReadFile(filepath.Join(base, name))
		if e != nil || strings.TrimSpace(string(v)) != want {
			return t, bad
		}
	}
	real, err := filepath.EvalSymlinks(t.Mount)
	if err != nil || real != t.Mount {
		return t, bad
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(t.Mount, &fs) != nil || fs.Type != 0x5a4f4653 {
		return t, bad
	}
	var device, mount syscall.Stat_t
	if syscall.Stat(t.Device, &device) != nil || syscall.Stat(t.Mount, &mount) != nil || device.Rdev != mount.Dev {
		return t, bad
	}
	for _, name := range []string{"metadata.db", "metadata.db-wal", "metadata.db-shm", "metadata.db.lock"} {
		i, e := os.Lstat(filepath.Join(root, name))
		if e == nil && !i.Mode().IsRegular() {
			return t, bad
		}
		if e != nil && !os.IsNotExist(e) {
			return t, e
		}
	}
	return t, nil
}
