//go:build zvfault && !zvreal

package main

import (
	"os"
	"path/filepath"
	"testing"

	"zonevault/internal/config"
	"zonevault/internal/instancelock"
	"zonevault/internal/testdb"
)

func TestFaultRequiresIsolatedSyntheticConfiguration(t *testing.T) {
	if err := os.MkdirAll(testdb.Root, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(testdb.Root, "zvtest-fault-")
	if err != nil {
		t.Fatal(err)
	}
	lock, err := instancelock.Acquire(filepath.Join(root, "fixture.lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root); lock.Release() })
	if err := os.WriteFile(filepath.Join(root, "fixture.owner"), []byte("zonevault-sqlite-fixture-v1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"sys", "zones/seq", "upload-cache"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "mounts"), []byte("/dev/zvfault "+root+"/zones zonefs rw 0 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZV_FAULT_ROOT", root)
	cfg := config.Config{ListenAddr: "127.0.0.1:12345", SQLite: config.SQLiteConfig{Path: filepath.Join(root, "metadata.db")}, UploadCache: config.UploadCacheConfig{Dir: filepath.Join(root, "upload-cache")}}
	if _, err := faultRoot(&cfg); err != nil {
		t.Fatal(err)
	}
	s3cfg := cfg
	s3cfg.S3.ListenAddr = "127.0.0.1:12346"
	if _, err := faultRoot(&s3cfg); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*config.Config){
		func(c *config.Config) { c.SQLite.Path = filepath.Join(root, "other.db") },
		func(c *config.Config) { c.UploadCache.Dir = filepath.Join(root, "other-cache") },
		func(c *config.Config) { c.ListenAddr = "0.0.0.0:12345" },
		func(c *config.Config) { c.S3.ListenAddr = "0.0.0.0:12346" },
		func(c *config.Config) { c.S3.ListenAddr = c.ListenAddr },
		func(c *config.Config) { c.S3.ListenAddr = "127.0.0.1:0" },
		func(c *config.Config) { c.S3.ListenAddr = "127.0.0.1:65536" },
	} {
		bad := cfg
		change(&bad)
		if _, err := faultRoot(&bad); err == nil {
			t.Fatal("accepted unisolated configuration")
		}
	}
	for _, sub := range []string{"sqlite", "cachefs/upload-cache"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	bounded := cfg
	bounded.SQLite.Path = filepath.Join(root, "sqlite", "metadata.db")
	bounded.UploadCache.Dir = filepath.Join(root, "cachefs", "upload-cache")
	if _, err := faultRoot(&bounded); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "sqlite")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "sqlite")); err != nil {
		t.Fatal(err)
	}
	if _, err := faultRoot(&bounded); err == nil {
		t.Fatal("accepted symlinked bounded database directory")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "zones/seq/0")); err != nil {
		t.Fatal(err)
	}
	if _, err := faultRoot(&cfg); err == nil {
		t.Fatal("accepted symlinked zone")
	}
}
