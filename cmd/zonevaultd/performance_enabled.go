//go:build zvperf

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"zonevault/internal/config"
	"zonevault/internal/database"
	"zonevault/internal/devices"
	"zonevault/internal/perftrace"
	"zonevault/internal/storage"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// performanceRoot 将仅测试环境变量限制在带项目标记的独立 fixture，拒绝软链接别名。
func performanceRoot(cfg *config.Config) (string, error) {
	root := os.Getenv("ZV_PERF_ROOT")
	if root == "" {
		return "", nil
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if canonical != root || filepath.Dir(root) != "/srv/cache/zonevault-sqlite-tests" || cfg.SQLite.Path != filepath.Join(root, "metadata.db") || cfg.UploadCache.Dir != filepath.Join(root, "upload-cache") {
		return "", errors.New("performance mode requires a dedicated fixture")
	}
	marker, err := os.ReadFile(filepath.Join(root, "fixture.owner"))
	if err != nil || string(marker) != "zonevault-sqlite-fixture-v1\n" {
		return "", errors.New("invalid performance fixture marker")
	}
	for _, path := range []string{cfg.SQLite.Path} {
		canonical, err := database.CanonicalPath(path)
		if err != nil || canonical != path {
			return "", errors.New("performance fixture paths must not be symlinks")
		}
	}
	for _, path := range []string{cfg.UploadCache.Dir, filepath.Join(root, "observations")} {
		info, e := os.Lstat(path)
		if e != nil && !os.IsNotExist(e) {
			return "", e
		}
		if e == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return "", errors.New("performance directories must not be symlinks")
		}
	}
	if os.Getenv("ZV_PERF_SYNTHETIC") == "1" {
		for _, sub := range []string{"sys", "zones", "zones/seq", "mounts"} {
			p := filepath.Join(root, sub)
			resolved, e := filepath.EvalSymlinks(p)
			if e != nil || resolved != p {
				return "", errors.New("invalid synthetic fixture path")
			}
		}
		b, e := os.ReadFile(filepath.Join(root, "mounts"))
		if e != nil || strings.TrimSpace(string(b)) != "/dev/zvperf "+filepath.Join(root, "zones")+" zonefs rw 0 0" {
			return "", errors.New("synthetic mounts must target own fixture")
		}
	}
	return root, nil
}

func validatePerformanceConfiguration(cfg *config.Config) error {
	_, err := performanceRoot(cfg)
	return err
}

func startPerformance(cfg *config.Config, db *database.DB, dev *devices.Service, cache *uploadcache.Service, zones *zonewrite.Service) (func(), error) {
	root, err := performanceRoot(cfg)
	if err != nil {
		return nil, err
	}
	if root == "" {
		return func() {}, nil
	}
	if os.Getenv("ZV_PERF_SYNTHETIC") == "1" {
		dev.Storage = &storage.Scanner{SysBlockRoot: filepath.Join(root, "sys"), ProcMountsPath: filepath.Join(root, "mounts"), RunCommand: func(context.Context, string, ...string) ([]byte, error) {
			return nil, errors.New("format disabled in performance fixture")
		}}
	}
	dir := filepath.Join(root, "observations")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	closeTrace, err := perftrace.Open(filepath.Join(dir, fmt.Sprintf("events-%d.jsonl", os.Getpid())))
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("samples-%d.jsonl", os.Getpid())), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		closeTrace()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			qctx, qcancel := context.WithTimeout(ctx, 500*time.Millisecond)
			count, bytes, e := cache.QueueStats(qctx)
			var oldest int64
			oe := db.QueryRowContext(qctx, "SELECT COALESCE(MIN(created_at),0) FROM upload_tasks").Scan(&oldest)
			e = errors.Join(e, oe)
			if oldest > 0 {
				oldest = time.Now().UnixMilli() - oldest
			}
			qcancel()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			s := map[string]any{"ns": perftrace.Now(), "pid": os.Getpid(), "pools": db.PerformanceStats(), "queueCount": count, "queueBytes": bytes, "oldestTaskMS": oldest, "cacheUsed": cache.MaxBytes - cache.Remaining(), "cacheMax": cache.MaxBytes, "gcRunning": zones.GCInProgress(), "heapAlloc": m.HeapAlloc, "heapSys": m.HeapSys, "numGC": m.NumGC, "gcPauseNS": m.PauseTotalNs, "goroutines": runtime.NumGoroutine(), "trace": perftrace.Snapshot()}
			if e != nil {
				s["sampleError"] = e.Error()
			}
			b, e := json.Marshal(s)
			if e != nil {
				continue
			}
			if _, e = f.Write(append(b, '\n')); e != nil {
				_ = os.WriteFile(filepath.Join(dir, "observer-error.txt"), []byte(e.Error()), 0600)
				return
			}
			latest := filepath.Join(dir, "latest.json")
			if os.WriteFile(latest+".tmp", b, 0600) == nil {
				_ = os.Rename(latest+".tmp", latest)
			}
		}
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			<-done
			perftrace.Event("observer_stop", "", "", 0, "")
			_ = closeTrace()
			_ = f.Close()
		})
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		select {
		case <-sig:
			stop()
			os.Exit(0)
		case <-ctx.Done():
		}
		signal.Stop(sig)
	}()
	return stop, nil
}
