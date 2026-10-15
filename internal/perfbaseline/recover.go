package perfbaseline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/bcrypt"
	"zonevault/internal/config"
	"zonevault/internal/database"
	"zonevault/internal/instancelock"
	"zonevault/internal/storage"
	"zonevault/internal/testdb"
)

// recoverRetained 仅恢复本工具标记的已停止 fixture，通过正常 API 清理；不复用原随机口令。
func recoverRetained(caseDir, binary, out string) (err error) {
	var source struct {
		Root, Mount, Device, DeviceID string
		Configuration                 config.Config
	}
	if e := decodeJSON(filepath.Join(caseDir, "fixture.json"), &source); e != nil {
		return e
	}
	root, e := filepath.Abs(source.Root)
	if e != nil {
		return e
	}
	resolved, e := filepath.EvalSymlinks(root)
	if e != nil || resolved != root || filepath.Dir(root) != testdb.Root || !strings.HasPrefix(filepath.Base(root), "zvtest-perf-") {
		return fmt.Errorf("invalid retained fixture root")
	}
	marker, e := os.ReadFile(filepath.Join(root, "fixture.owner"))
	if e != nil || string(marker) != "zonevault-sqlite-fixture-v1\n" {
		return fmt.Errorf("invalid fixture marker")
	}
	if source.Configuration.SQLite.Path != filepath.Join(root, "metadata.db") || source.Configuration.UploadCache.Dir != filepath.Join(root, "upload-cache") {
		return fmt.Errorf("retained configuration escapes fixture")
	}
	// 在加锁、重置测试账号或启动前拒绝所有软链接，避免证据路径指向 fixture 外。
	if e = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("retained fixture contains symlink: %s", path)
		}
		return nil
	}); e != nil {
		return e
	}
	if p, e := competingProcesses(0); e != nil || len(p) > 0 {
		return fmt.Errorf("recovery requires idle service/test/build processes: %v %v", p, e)
	}
	lock, e := instancelock.Acquire(filepath.Join(root, "fixture.lock"))
	if e != nil {
		return e
	}
	defer lock.Release()
	dbLock, e := instancelock.Acquire(source.Configuration.SQLite.Path + ".lock")
	if e != nil {
		return e
	}
	defer dbLock.Release()
	mode := "synthetic"
	if source.Device == "/dev/zvperf" {
		if source.Mount != filepath.Join(root, "zones") || source.DeviceID != "zvperf-independent-device" {
			return fmt.Errorf("invalid synthetic fixture identity")
		}
	} else {
		mode = "real"
		p, e := (&storage.Scanner{}).Probe(source.Device)
		if e != nil || p.DeviceID != "naa.5000cca274c1e7e1" || p.Serial != "VFG45YYC" || p.Model != "HSH721414ALN6M0" || p.MountPoint == nil || *p.MountPoint != source.Mount || source.DeviceID != p.DeviceID {
			return fmt.Errorf("retained device identity mismatch")
		}
		if len(deviceUsers(source.Device, source.Mount)) > 0 {
			return fmt.Errorf("retained device is in use")
		}
	}
	if out == "" {
		out = filepath.Join("build", "performance-baseline", time.Now().UTC().Format("20060102T150405Z")+"-recovery")
	}
	if e = os.Mkdir(out, 0700); e != nil {
		return e
	}
	// 先保存旧观测，后续重启不改写失败场景的结论。
	forensics := filepath.Join(out, "retained-observations")
	if e = os.Mkdir(forensics, 0700); e != nil {
		return e
	}
	entries, e := os.ReadDir(filepath.Join(root, "observations"))
	if e != nil {
		return e
	}
	for _, x := range entries {
		if !x.IsDir() {
			if e = copyFile(filepath.Join(root, "observations", x.Name()), filepath.Join(forensics, x.Name())); e != nil {
				return e
			}
		}
	}
	var secret [24]byte
	if _, e = rand.Read(secret[:]); e != nil {
		return e
	}
	password := hex.EncodeToString(secret[:])
	hash, e := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if e != nil {
		return e
	}
	db, e := database.Open(source.Configuration.SQLite.Path)
	if e != nil {
		return e
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	var users, ownUsers int
	if e = db.QueryRowContext(ctx, "SELECT count(*),sum(username IN ('admin','perf','sentinel')) FROM users").Scan(&users, &ownUsers); e != nil {
		return e
	}
	if users != 3 || ownUsers != 3 {
		return fmt.Errorf("retained fixture account set changed")
	}
	result, e := db.ExecContext(ctx, "UPDATE users SET password_hash=?,must_change_password=0 WHERE username IN ('admin','perf','sentinel')", string(hash))
	if e != nil {
		return e
	}
	if n, e := result.RowsAffected(); e != nil || n != 3 {
		return fmt.Errorf("retained fixture account identity mismatch")
	}
	if e = db.Close(); e != nil {
		return e
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		return e
	}
	source.Configuration.ListenAddr = l.Addr().String()
	l.Close()
	if e = writeJSON(filepath.Join(root, "test-config.json"), source.Configuration); e != nil {
		return e
	}
	if e = dbLock.Release(); e != nil {
		return e
	}
	r, e := newRecords(out)
	if e != nil {
		return e
	}
	defer func() {
		err = errors.Join(err, r.close())
		err = errors.Join(err, checksums(out))
	}()
	reads, writes := new(atomic.Int64), new(atomic.Int64)
	f := &fixture{root: root, dir: out, mount: source.Mount, device: source.Device, identity: source.DeviceID, password: password, cfg: source.Configuration, lock: lock, r: r, registered: true, opt: options{binary: binary, mode: mode}, readBytes: reads, writeBytes: writes}
	for range 3 {
		f.clients = append(f.clients, newClient("http://"+source.Configuration.ListenAddr, r))
	}
	_ = writeJSON(filepath.Join(out, "recovery.json"), map[string]any{"sourceCase": caseDir, "root": root, "mode": mode, "notPerformanceBaseline": true, "method": "reset only isolated fixture accounts; fresh loopback port; descendant-first normal API deletion and manual shallow GC"})
	if e = f.start(ctx); e != nil {
		_ = f.stop()
		return e
	}
	e = f.cleanup()
	fmt.Printf("fixture recovery evidence: %s\n", out)
	return e
}
