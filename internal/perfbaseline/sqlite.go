package perfbaseline

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"zonevault/internal/database"
	"zonevault/internal/migrate"
	"zonevault/internal/testdb"
)

func sqliteScenario(ctx context.Context, dir string, r *records, smoke bool) error {
	return sqliteDiagnostic(ctx, dir, r, smoke, func() error { return resourceCheck(0, 0) })
}

// sqliteDiagnostic 的测试仅替换宿主进程争用探测；资源预算与真实 SQLite 仍被核对。
func sqliteDiagnostic(ctx context.Context, dir string, r *records, smoke bool, checkHost func() error) (err error) {
	closeTrace, e := localTrace(filepath.Join(dir, "events-diagnostic.jsonl"))
	if e != nil {
		return e
	}
	defer closeTrace()
	db, clean, e := testdb.Open()
	if e != nil {
		return e
	}
	defer func() {
		clean()
		_ = writeJSON(filepath.Join(dir, "cleanup.json"), map[string]any{"status": "clean", "fixtureRemoved": true})
	}()
	var path string
	if e = db.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); e != nil {
		return e
	}
	source, e := migrate.EmbeddedSource()
	if e != nil {
		return e
	}
	runner := migrate.Runner{DB: db, Source: source}
	if _, e = runner.Run(ctx); e != nil {
		return e
	}
	if _, e = db.ExecContext(ctx, "CREATE TABLE perf_counter (id INTEGER PRIMARY KEY,n INTEGER NOT NULL);INSERT INTO perf_counter VALUES(1,0)"); e != nil {
		return e
	}
	duration := 60 * time.Second
	if smoke {
		duration = 100 * time.Millisecond
	}
	sample := []map[string]any{}
	var sampleMu sync.Mutex
	var phase atomic.Value
	phase.Store("setup")
	ctx, cancelResource := context.WithCancelCause(ctx)
	defer cancelResource(nil)
	sampleCtx, stopSample := context.WithCancel(ctx)
	sampleDone := make(chan struct{})
	appendSample := func(v map[string]any) {
		sampleMu.Lock()
		sample = append(sample, v)
		sampleMu.Unlock()
	}
	go func() {
		defer close(sampleDone)
		bad := 0
		for {
			h, p, files := host(), process(os.Getpid()), fileSizes(filepath.Dir(path))
			v := map[string]any{"ns": mono(), "phase": phase.Load(), "files": files, "host": h, "process": p, "observer": localStats(db)}
			var dbBytes int64
			for _, n := range files {
				dbBytes += n
			}
			failure := diagnosticResourceError(h["memory"].(map[string]int64)["MemAvailable"], p["status"].(map[string]int64)["VmRSS"], dbBytes, &bad)
			if failure == nil {
				failure = checkHost()
			}
			r.mu.Lock()
			failure = errors.Join(failure, r.err)
			r.mu.Unlock()
			if failure != nil {
				v["resourceStop"] = failure.Error()
			}
			appendSample(v)
			if failure != nil {
				cancelResource(failure)
				return
			}
			select {
			case <-sampleCtx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
	defer func() {
		stopSample()
		<-sampleDone
		// 失败或取消也保存资源样本，不能只在全部诊断成功后输出。
		err = errors.Join(err, context.Cause(ctx), writeJSON(filepath.Join(dir, "sqlite-samples.json"), sample))
	}()
	for _, writers := range []int{1, 4, 16} {
		for _, hold := range []bool{false, true} {
			name := fmt.Sprintf("natural-c%d-reader%t", writers, hold)
			phase.Store(name)
			start := time.Now()
			window, cancel := context.WithCancel(ctx)
			var wg sync.WaitGroup
			if hold {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for time.Since(start) < duration && window.Err() == nil {
						tx, e := db.BeginTx(window, &sql.TxOptions{ReadOnly: true})
						if e != nil {
							return
						}
						var n int
						_ = tx.QueryRowContext(window, "SELECT n FROM perf_counter WHERE id=1").Scan(&n)
						select {
						case <-window.Done():
						case <-time.After(time.Second):
						}
						_ = tx.Rollback()
					}
				}()
			}
			e = parallel(window, writers, 1<<30, func(i int) error {
				if time.Since(start) >= duration {
					return errWindowDone
				}
				x := requestRecord{Op: "sqlite-update", Phase: name, Start: mono()}
				_, e := db.ExecContext(window, "UPDATE perf_counter SET n=n+1 WHERE id=1")
				x.End = mono()
				x.Status = 200
				if e != nil {
					x.Status = 500
					x.Error = e.Error()
					if database.IsBusy(e) {
						x.Code = "SQLITE_BUSY_OR_LOCKED"
					}
				}
				r.add(x)
				return e
			})
			cancel()
			wg.Wait()
			if e != nil {
				return e
			}
		}
	}
	other, e := database.OpenExisting(path)
	if e != nil {
		return e
	}
	defer other.Close()
	holds := []time.Duration{50 * time.Millisecond, 200 * time.Millisecond, time.Second, 5500 * time.Millisecond}
	reps := 5
	if smoke {
		holds = []time.Duration{10 * time.Millisecond}
		reps = 1
	}
	for _, hold := range holds {
		for i := 0; i < reps; i++ {
			phase.Store(fmt.Sprintf("injected-%dms", hold.Milliseconds()))
			tx, e := other.BeginTx(ctx, nil)
			if e != nil {
				return e
			}
			if _, e = tx.ExecContext(ctx, "UPDATE perf_counter SET n=n+1 WHERE id=1"); e != nil {
				tx.Rollback()
				return e
			}
			acquired := mono()
			done := make(chan error, 1)
			go func() {
				timer := time.NewTimer(hold)
				defer timer.Stop()
				select {
				case <-ctx.Done():
					done <- tx.Rollback()
				case <-timer.C:
					done <- tx.Commit()
				}
			}()
			x := requestRecord{Op: "sqlite-external-lock", Phase: fmt.Sprintf("injected-%dms", hold.Milliseconds()), Start: mono()}
			c, cancel := context.WithTimeout(ctx, 8*time.Second)
			_, e = db.ExecContext(c, "UPDATE perf_counter SET n=n+1 WHERE id=1")
			cancel()
			x.End = mono()
			x.Status = 200
			if e != nil {
				x.Status = 500
				x.Error = e.Error()
				if database.IsBusy(e) {
					x.Code = "SQLITE_BUSY_OR_LOCKED"
				}
			}
			r.add(x)
			ce := <-done
			appendSample(map[string]any{"phase": x.Phase, "lockAcquiredNS": acquired, "lockReleasedObservedNS": mono(), "requestedHoldMS": hold.Milliseconds()})
			if ce != nil {
				return ce
			}
			if hold < 5*time.Second && e != nil {
				return e
			}
			if hold > 5*time.Second && !database.IsBusy(e) {
				return fmt.Errorf("external lock expected busy timeout: %v", e)
			}
		}
	}
	var integrity string
	e = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity)
	if e != nil || integrity != "ok" {
		return fmt.Errorf("SQLite diagnostic integrity: %s %v", integrity, e)
	}
	return errors.Join(writeJSON(filepath.Join(dir, "integrity.json"), map[string]any{"integrityCheck": integrity, "database": "independent testdb fixture", "busyTimeoutMS": 5000}), writeJSON(filepath.Join(dir, "cleanup.json"), map[string]any{"status": "cleanup via held fixture deferred until connections closed"}))
}

// diagnosticResourceError 使无服务进程的 SQLite 诊断也遵守相同的内存和数据库保护。
func diagnosticResourceError(memory, rss, databaseBytes int64, bad *int) error {
	if memory < 512<<20 || rss > GiB {
		*bad = *bad + 1
	} else {
		*bad = 0
	}
	if *bad >= 10 {
		return fmt.Errorf("SQLite diagnostic resource stop: memory/RSS outside budget for 10 consecutive samples")
	}
	if databaseBytes > GiB {
		return fmt.Errorf("SQLite diagnostic database file budget exceeded")
	}
	return nil
}
