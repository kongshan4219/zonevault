package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zonevault/internal/uploadcache"
)

// writeUnreachableConfig 写一份 MySQL 指向 127.0.0.1:1(必然连不上)的配置,
// 返回配置路径和其中的缓存目录。这组测试不连任何数据库:如果单实例锁排在连库
// 之后,拿到的就会是连接错误而不是锁冲突。
func writeUnreachableConfig(t *testing.T) (configPath, cacheDir string) {
	t.Helper()
	root := t.TempDir()
	cacheDir = filepath.Join(root, "cache")
	body := fmt.Sprintf(`{
  "listen_addr": "127.0.0.1:0",
  "mysql": {"host": "127.0.0.1", "port": 1, "user": "zvtest", "password": "x", "database": "zvtest", "tls": "false"},
  "upload_cache": {"dir": %q, "max_bytes": 1048576}
}`, cacheDir)
	configPath = filepath.Join(root, "config.json")
	if err := os.WriteFile(configPath, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return configPath, cacheDir
}

func TestRunRefusesBeforeDatabaseWhenInstanceLockHeld(t *testing.T) {
	configPath, cacheDir := writeUnreachableConfig(t)
	lock, err := uploadcache.AcquireInstanceLock(cacheDir)
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}
	defer lock.Release()

	err = run([]string{"-config", configPath}, strings.NewReader(""), io.Discard)
	if !errors.Is(err, uploadcache.ErrInstanceLocked) {
		t.Fatalf("run with the lock held = %v, want ErrInstanceLocked before any database access", err)
	}
}

func TestRunCheckDoesNotTakeInstanceLock(t *testing.T) {
	configPath, cacheDir := writeUnreachableConfig(t)
	lock, err := uploadcache.AcquireInstanceLock(cacheDir)
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}
	defer lock.Release()

	// -check 只读,不参与互斥:锁被占着时照常走到连库这一步,这里连不上。
	err = run([]string{"-config", configPath, "-check"}, strings.NewReader(""), io.Discard)
	if err == nil {
		t.Fatal("run -check against an unreachable MySQL succeeded")
	}
	if errors.Is(err, uploadcache.ErrInstanceLocked) {
		t.Fatalf("run -check = %v, it must not take the instance lock", err)
	}
}
