package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zonevault/internal/config"
	"zonevault/internal/database"
	"zonevault/internal/uploadcache"
)

// writeUnreachableConfig 指向尚不存在的 SQLite 文件，验证锁和只读检查先于建库。
func writeUnreachableConfig(t *testing.T) (configPath, cacheDir string) {
	t.Helper()
	root := t.TempDir()
	cacheDir = filepath.Join(root, "cache")
	body := fmt.Sprintf(`{
  "listen_addr": "127.0.0.1:0",
  "sqlite": {"path": %q},
  "upload_cache": {"dir": %q, "max_bytes": 1048576}
}`, filepath.Join(root, "metadata.db"), cacheDir)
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
		t.Fatal("run -check against a missing SQLite file succeeded")
	}
	if errors.Is(err, uploadcache.ErrInstanceLocked) {
		t.Fatalf("run -check = %v, it must not take the instance lock", err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cfg.SQLite.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("-check created database: %v", err)
	}
}

func TestRunRefusesSharedDatabaseBeforeInitialization(t *testing.T) {
	configPath, _ := writeUnreachableConfig(t)
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := database.AcquireInstanceLock(cfg.SQLite.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if err := run([]string{"-config", configPath}, strings.NewReader(""), io.Discard); !errors.Is(err, uploadcache.ErrInstanceLocked) {
		t.Fatalf("database instance lock: %v", err)
	}
	if _, err := os.Stat(cfg.SQLite.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("locked run created database: %v", err)
	}
}
