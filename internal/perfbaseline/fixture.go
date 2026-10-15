package perfbaseline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"zonevault/internal/auth"
	"zonevault/internal/config"
	"zonevault/internal/database"
	"zonevault/internal/instancelock"
	"zonevault/internal/migrate"
	"zonevault/internal/testdb"
)

type fixture struct {
	root, dir, mount, device, identity, password, owner, other string
	cfg                                                        config.Config
	lock                                                       *instancelock.InstanceLock
	cmd                                                        *exec.Cmd
	exited                                                     chan error
	pid                                                        atomic.Int64
	clients                                                    []*client
	r                                                          *records
	opt                                                        options
	readBytes, writeBytes                                      *atomic.Int64
	stopSample                                                 context.CancelFunc
	sampleDone                                                 chan struct{}
	fault                                                      atomic.Pointer[string]
	fixtureWrites                                              atomic.Int64
	registered                                                 bool
	gcUncertain                                                atomic.Bool
	lastGCStart                                                atomic.Int64
}

func newFixture(ctx context.Context, dir string, o options, r *records, reads, writes *atomic.Int64) (*fixture, error) {
	if e := os.MkdirAll(testdb.Root, 0700); e != nil {
		return nil, e
	}
	root, e := os.MkdirTemp(testdb.Root, "zvtest-perf-")
	if e != nil {
		return nil, e
	}
	f := &fixture{root: root, dir: dir, opt: o, r: r, readBytes: reads, writeBytes: writes}
	f.lock, e = instancelock.Acquire(filepath.Join(root, "fixture.lock"))
	if e != nil {
		_ = os.RemoveAll(root)
		return nil, e
	}
	if e = os.WriteFile(filepath.Join(root, "fixture.owner"), []byte("zonevault-sqlite-fixture-v1\n"), 0600); e != nil {
		return f, e
	}
	var secret [24]byte
	if _, e = rand.Read(secret[:]); e != nil {
		return f, e
	}
	f.password = hex.EncodeToString(secret[:])
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		return f, e
	}
	address := l.Addr().String()
	l.Close()
	f.cfg = config.Config{ListenAddr: address, SQLite: config.SQLiteConfig{Path: filepath.Join(root, "metadata.db")}, UploadCache: config.UploadCacheConfig{Dir: filepath.Join(root, "upload-cache"), MaxBytes: config.ByteSize(o.cache)}}
	if e = writeJSON(filepath.Join(root, "test-config.json"), f.cfg); e != nil {
		return f, e
	}
	db, e := database.Open(f.cfg.SQLite.Path)
	if e != nil {
		return f, e
	}
	defer db.Close()
	src, e := migrate.EmbeddedSource()
	if e != nil {
		return f, e
	}
	mr := migrate.Runner{DB: db, Source: src}
	if _, e = mr.Run(ctx); e != nil {
		return f, e
	}
	h, e := bcrypt.GenerateFromPassword([]byte(f.password), bcrypt.DefaultCost)
	if e != nil {
		return f, e
	}
	if _, e = db.ExecContext(ctx, "UPDATE users SET password_hash=?,must_change_password=0 WHERE username='admin'", string(h)); e != nil {
		return f, e
	}
	var admin uuid.UUID
	if e = db.QueryRowContext(ctx, "SELECT id FROM users WHERE username='admin'").Scan(&admin); e != nil {
		return f, e
	}
	a := &auth.Service{DB: db}
	u, ae := a.CreateUser(ctx, admin, auth.CreateUserParams{Username: "perf", Password: f.password})
	if ae != nil {
		return f, ae
	}
	f.owner = u.ID.String()
	v, ae := a.CreateUser(ctx, admin, auth.CreateUserParams{Username: "sentinel", Password: f.password})
	if ae != nil {
		return f, ae
	}
	f.other = v.ID.String()
	if o.mode == "synthetic" {
		f.mount, f.identity, e = synthetic(root, o.zones)
		f.device = "/dev/zvperf"
	} else {
		p, re := realDevice()
		e = re
		if re == nil {
			f.mount = *p.MountPoint
			f.identity = p.DeviceID
			f.device = p.DevicePath
		}
	}
	if e != nil {
		return f, e
	}
	for range 3 {
		c := newClient("http://"+address, r)
		c.readBytes = reads
		c.writeBytes = writes
		c.fixtureWrites = &f.fixtureWrites
		c.fixtureLimit = 4 * GiB
		if o.mode == "real" {
			c.fixtureLimit = 8 * GiB
		}
		c.fault = &f.fault
		f.clients = append(f.clients, c)
	}
	e = writeJSON(filepath.Join(dir, "fixture.json"), map[string]any{"root": root, "configuration": f.cfg, "device": f.device, "deviceID": f.identity, "mount": f.mount, "accounts": []string{"admin", "perf", "sentinel"}, "initialZones": "all empty", "zones": o.zones})
	return f, e
}

func (f *fixture) start(ctx context.Context) error {
	if f.cmd != nil {
		return fmt.Errorf("instance already started")
	}
	log, e := os.OpenFile(filepath.Join(f.dir, "server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	f.cmd = exec.Command(f.opt.binary, "-config", filepath.Join(f.root, "test-config.json"))
	f.cmd.Stdout = log
	f.cmd.Stderr = log
	f.cmd.Env = append(os.Environ(), "ZV_PERF_ROOT="+f.root, "ZV_PERF_SYNTHETIC=0")
	if f.opt.mode == "synthetic" {
		f.cmd.Env = append(f.cmd.Env, "ZV_PERF_SYNTHETIC=1")
	}
	start := mono()
	if e = f.cmd.Start(); e != nil {
		log.Close()
		f.cmd = nil
		return e
	}
	f.pid.Store(int64(f.cmd.Process.Pid))
	if out, e := os.OpenFile(filepath.Join(f.dir, "processes.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); e == nil {
		b, _ := json.Marshal(map[string]any{"pid": f.cmd.Process.Pid, "startedNS": start, "utc": time.Now().UTC(), "binary": f.opt.binary, "binarySHA256": shaFile(f.opt.binary), "config": filepath.Join(f.root, "test-config.json")})
		_, _ = out.Write(append(b, '\n'))
		out.Close()
	}
	f.exited = make(chan error, 1)
	cmd, exited := f.cmd, f.exited
	go func() { exited <- cmd.Wait(); log.Close() }()
	for {
		reqctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		e = f.clients[0].json(reqctx, "GET", "/api/v1/auth/session", nil, 200, nil)
		cancel()
		// 只以监听可达判定就绪，登录和节点数另行校验。
		conn, ce := net.DialTimeout("tcp", f.cfg.ListenAddr, 100*time.Millisecond)
		if ce == nil {
			conn.Close()
			break
		}
		select {
		case e := <-f.exited:
			f.cmd = nil
			f.pid.Store(0)
			return fmt.Errorf("server startup failed: %v", e)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
		if mono()-start > int64(60*time.Second) {
			return fmt.Errorf("startup exceeded 60s")
		}
	}
	f.r.add(requestRecord{Op: "startup", Phase: "startup", Start: start, End: mono(), Status: 200})
	for i, n := range []string{"admin", "perf", "sentinel"} {
		if e = f.clients[i].login(ctx, n, f.password); e != nil {
			return e
		}
	}
	return nil
}
func (f *fixture) register(ctx context.Context) error {
	err := f.clients[0].json(ctx, "POST", "/api/v1/admin/devices", map[string]string{"devicePath": f.device, "deviceId": f.identity}, 201, nil)
	if err == nil {
		f.registered = true
	}
	return err
}
func (f *fixture) stop() error {
	if f.cmd == nil {
		return nil
	}
	pid := f.cmd.Process.Pid
	if e := f.cmd.Process.Signal(syscall.SIGTERM); e != nil && !errors.Is(e, os.ErrProcessDone) {
		return e
	}
	select {
	case e := <-f.exited:
		f.cmd = nil
		f.pid.Store(0)
		if e != nil {
			var x *exec.ExitError
			if !errors.As(e, &x) || !x.ProcessState.Sys().(syscall.WaitStatus).Signaled() {
				return e
			}
		}
	case <-time.After(30 * time.Second):
		return fmt.Errorf("own PID %d did not exit; fixture retained", pid)
	}
	conn, e := net.DialTimeout("tcp", f.cfg.ListenAddr, 100*time.Millisecond)
	if e == nil {
		conn.Close()
		return fmt.Errorf("port still listening after own process exit")
	}
	return nil
}
func (f *fixture) readDB() (*database.DB, error) { return database.OpenReadOnly(f.cfg.SQLite.Path) }
func (f *fixture) drain(ctx context.Context) error {
	db, e := f.readDB()
	if e != nil {
		return e
	}
	defer db.Close()
	deadline := time.NewTimer(600 * time.Second)
	defer deadline.Stop()
	for {
		var q, p int
		if e = db.QueryRowContext(ctx, "SELECT count(*) FROM upload_tasks").Scan(&q); e != nil {
			return e
		}
		if e = db.QueryRowContext(ctx, "SELECT count(*) FROM zone_contents WHERE status='pending'").Scan(&p); e != nil {
			return e
		}
		if q == 0 && p == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("drain timeout: tasks=%d pending=%d", q, p)
		case <-time.After(500 * time.Millisecond):
		}
	}
}
func (f *fixture) resolve(ctx context.Context, objects []object, c *client) error {
	if e := f.drain(ctx); e != nil {
		return e
	}
	byParent := map[string]map[string]node{}
	for i := range objects {
		if !objects[i].Accepted {
			continue
		}
		p := objects[i].Parent
		if byParent[p] == nil {
			ns, e := c.list(ctx, p)
			if e != nil {
				return e
			}
			m := map[string]node{}
			for _, n := range ns {
				if _, ok := m[n.Name]; ok {
					return fmt.Errorf("duplicate listing name")
				}
				m[n.Name] = n
			}
			byParent[p] = m
		}
		n, ok := byParent[p][objects[i].Name]
		if !ok {
			return fmt.Errorf("accepted upload missing terminal publication: %s", objects[i].Name)
		}
		if n.SizeBytes != objects[i].Size {
			return fmt.Errorf("published size mismatch")
		}
		objects[i].ID = n.ID
	}
	return nil
}
func (f *fixture) verify(ctx context.Context, objects []object, c *client) error {
	if e := f.resolve(ctx, objects, c); e != nil {
		return e
	}
	for _, o := range objects {
		if o.Accepted {
			if e := c.download(ctx, o, "integrity", 0, 0, 0); e != nil {
				return e
			}
		}
	}
	return nil
}

func (f *fixture) empty(ctx context.Context, c *client) error {
	ids, e := cleanupOrder(ctx, c.list)
	if e != nil {
		return e
	}
	for len(ids) > 0 {
		n := min(100, len(ids))
		if e = c.json(ctx, "POST", "/api/v1/files/batch/delete", map[string]any{"ids": ids[:n]}, 204, nil); e != nil {
			return e
		}
		ids = ids[n:]
	}
	return c.json(ctx, "POST", "/api/v1/files/trash/empty", nil, 204, nil)
}

// cleanupOrder 在排空后的静止树上先列举，再按子孙先于父目录的顺序删除。
// 这只让测试清理避开 Issue #34，不能证明产品的大子树删除缺陷已修复。
func cleanupOrder(ctx context.Context, list func(context.Context, string) ([]node, error)) ([]string, error) {
	var ids []string
	seen := map[string]bool{}
	var walk func(string) error
	walk = func(parent string) error {
		nodes, e := list(ctx, parent)
		if e != nil {
			return e
		}
		for _, n := range nodes {
			if n.ID == "" || seen[n.ID] {
				return fmt.Errorf("duplicate or empty ID in cleanup tree")
			}
			seen[n.ID] = true
			if n.Type == "folder" {
				if e = walk(n.ID); e != nil {
					return e
				}
			}
			ids = append(ids, n.ID)
		}
		return nil
	}
	e := walk("")
	return ids, e
}
func (f *fixture) cleanup() error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	result := map[string]any{"root": f.root, "startedUTC": time.Now().UTC()}
	var e error
	defer func() {
		result["finishedUTC"] = time.Now().UTC()
		if e != nil {
			result["status"] = "retained"
			result["error"] = e.Error()
		} else {
			result["status"] = "clean"
		}
		_ = writeJSON(filepath.Join(f.dir, "cleanup.json"), result)
	}()
	// 离线造数/重启失败也可能已有 zone 字节；恢复自己的实例走正常清理，不能直接删库。
	if f.registered && f.cmd == nil {
		if e = f.start(ctx); e != nil {
			return e
		}
	}
	if f.cmd != nil && f.registered {
		if e = f.waitGC(ctx); e != nil {
			return e
		}
		if e = f.drain(ctx); e == nil {
			for _, c := range f.clients {
				if e = f.empty(ctx, c); e != nil {
					break
				}
			}
		}
		if e == nil {
			e = f.gc(ctx, "shallow", "cleanup")
		}
		if e == nil {
			zs, ze := zoneSizes(f.mount)
			e = ze
			var used int64
			for _, n := range zs {
				used += n
			}
			result["finalZoneBytes"] = used
			if e == nil && used != 0 {
				e = fmt.Errorf("zone cleanup left %d bytes", used)
			}
		}
	}
	// 即使清理失败也只终止自己的实例；若 GC 可能仍运行，则保留进程和 fixture 供核对。
	if e != nil {
		if f.stopSample != nil {
			f.stopSample()
			<-f.sampleDone
		}
		// waitGC 已确认终态时可以停止自有实例，保留库与 zone 数据用于排查。
		if !f.gcUncertain.Load() {
			_ = f.stop()
		}
		return e
	}
	if f.stopSample != nil {
		f.stopSample()
		<-f.sampleDone
	}
	if e = f.cacheEmpty(ctx, result); e != nil {
		_ = f.stop()
		return e
	}
	if e = f.stop(); e != nil {
		return e
	}
	if e = f.checkDatabase(ctx, "final-integrity.json"); e != nil {
		return e
	}
	obs := filepath.Join(f.root, "observations")
	entries, _ := os.ReadDir(obs)
	for _, x := range entries {
		if x.IsDir() {
			continue
		}
		if e = copyFile(filepath.Join(obs, x.Name()), filepath.Join(f.dir, x.Name())); e != nil {
			return e
		}
	}
	for _, c := range f.clients {
		c.http.CloseIdleConnections()
	}
	if e = os.RemoveAll(f.root); e != nil {
		return e
	}
	f.lock.Release()
	return nil
}

func (f *fixture) cacheEmpty(ctx context.Context, result map[string]any) error {
	var files []string
	err := filepath.Walk(f.cfg.UploadCache.Dir, func(p string, i os.FileInfo, e error) error {
		if os.IsNotExist(e) {
			return nil
		}
		if e != nil {
			return e
		}
		if i.Mode().IsRegular() && filepath.Base(p) != "zonevaultd.lock" {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	result["remainingCacheFiles"] = files
	if len(files) > 0 {
		return fmt.Errorf("cache content remains: %v", files)
	}
	if f.cmd != nil && !f.opt.plain {
		for {
			var s struct {
				NS    int64  `json:"ns"`
				Used  uint64 `json:"cacheUsed"`
				Queue int    `json:"queueCount"`
			}
			if e := decodeJSON(filepath.Join(f.root, "observations", "latest.json"), &s); e == nil && mono()-s.NS < int64(3*time.Second) && s.Used == 0 && s.Queue == 0 {
				result["cacheBudgetUsed"] = 0
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	return nil
}

func (f *fixture) checkDatabase(ctx context.Context, name string) error {
	db, e := f.readDB()
	if e != nil {
		return e
	}
	defer db.Close()
	result := map[string]any{}
	var integrity string
	if e = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); e != nil {
		return e
	}
	result["integrityCheck"] = integrity
	if integrity != "ok" {
		return fmt.Errorf("integrity_check: %s", integrity)
	}
	checks := map[string]string{"pending": "SELECT count(*) FROM zone_contents WHERE status!='committed'", "tasks": "SELECT count(*) FROM upload_tasks", "brokenReferences": "SELECT count(*) FROM (SELECT content_id FROM files WHERE type='file' UNION ALL SELECT content_id FROM trashed_files WHERE entry_type='file') f LEFT JOIN zone_contents c ON f.content_id=c.id LEFT JOIN devices d ON c.device_id=d.id WHERE c.id IS NULL OR c.status!='committed' OR d.id IS NULL", "wrongLength": "SELECT count(*) FROM zone_contents c WHERE c.status='committed' AND c.size_bytes != (SELECT COALESCE(sum(length),0) FROM zone_content_segments s WHERE s.content_id=c.id)", "segmentBounds": "SELECT count(*) FROM zone_content_segments WHERE offset<0 OR length<=0 OR offset+length>268435456", "overlap": "SELECT count(*) FROM (SELECT device_id,zone,offset,LAG(offset+length) OVER(PARTITION BY device_id,zone ORDER BY offset) AS previous FROM zone_content_segments s JOIN zone_contents c ON s.content_id=c.id) WHERE offset<previous"}
	for k, q := range checks {
		var n int
		if e = db.QueryRowContext(ctx, q).Scan(&n); e != nil {
			return e
		}
		result[k] = n
		if n != 0 {
			_ = writeJSON(filepath.Join(f.dir, name), result)
			return fmt.Errorf("integrity %s=%d", k, n)
		}
	}
	var version string
	_ = db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version)
	result["sqliteVersion"] = version
	return writeJSON(filepath.Join(f.dir, name), result)
}

// offlineDB 仅在自有服务停下之后允许造元数据，所有内容引用仍由正常上传产生。
func (f *fixture) offlineDB() (*database.DB, error) {
	if f.cmd != nil {
		return nil, fmt.Errorf("offline seeding requires stopped instance")
	}
	return database.OpenExisting(f.cfg.SQLite.Path)
}
