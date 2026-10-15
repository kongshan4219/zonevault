//go:build zvperf

package main

import (
	"os"
	"path/filepath"
	"testing"

	"zonevault/internal/config"
	"zonevault/internal/testdb"
)

func TestPerformanceRequiresIndependentFixture(t *testing.T) {
	db, clean, e := testdb.Open()
	if e != nil {
		t.Fatal(e)
	}
	defer clean()
	var path string
	if e = db.QueryRowContext(t.Context(), "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); e != nil {
		t.Fatal(e)
	}
	root := filepath.Dir(path)
	t.Setenv("ZV_PERF_ROOT", root)
	t.Setenv("ZV_PERF_SYNTHETIC", "0")
	cfg := &config.Config{SQLite: config.SQLiteConfig{Path: path}, UploadCache: config.UploadCacheConfig{Dir: filepath.Join(root, "upload-cache")}}
	if _, e = performanceRoot(cfg); e != nil {
		t.Fatal(e)
	}
	cfg.SQLite.Path = filepath.Join(root, "other.db")
	if _, e = performanceRoot(cfg); e == nil {
		t.Fatal("accepted wrong database")
	}
	cfg.SQLite.Path = path
	if e = os.Symlink(t.TempDir(), cfg.UploadCache.Dir); e != nil {
		t.Fatal(e)
	}
	if _, e = performanceRoot(cfg); e == nil {
		t.Fatal("accepted symlinked cache")
	}
	if e = os.Remove(cfg.UploadCache.Dir); e != nil {
		t.Fatal(e)
	}
	if e = os.Mkdir(cfg.UploadCache.Dir, 0700); e != nil {
		t.Fatal(e)
	}
	if _, e = performanceRoot(cfg); e != nil {
		t.Fatal("existing independent cache rejected", e)
	}
	t.Setenv("ZV_PERF_SYNTHETIC", "1")
	if _, e = performanceRoot(cfg); e == nil {
		t.Fatal("accepted missing synthetic boundary")
	}
}
