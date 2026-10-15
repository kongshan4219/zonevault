package perfbaseline

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"zonevault/internal/database"
	"zonevault/internal/migrate"
	"zonevault/internal/testdb"
)

func sqliteScenario(ctx context.Context, dir string, r *records, smoke bool) error {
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
	for _, writers := range []int{1, 4, 16} {
		for _, hold := range []bool{false, true} {
			phase := fmt.Sprintf("natural-c%d-reader%t", writers, hold)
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
			wg.Add(1)
			go func() {
				defer wg.Done()
				for time.Since(start) < duration && window.Err() == nil {
					sample = append(sample, map[string]any{"ns": mono(), "phase": phase, "files": fileSizes(filepath.Dir(path)), "host": host(), "process": process(os.Getpid()), "observer": localStats(db)})
					select {
					case <-window.Done():
					case <-time.After(time.Second):
					}
				}
			}()
			e = parallel(window, writers, 1<<30, func(i int) error {
				if time.Since(start) >= duration {
					return errWindowDone
				}
				x := requestRecord{Op: "sqlite-update", Phase: phase, Start: mono()}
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
			sample = append(sample, map[string]any{"phase": x.Phase, "lockAcquiredNS": acquired, "lockReleasedObservedNS": mono(), "requestedHoldMS": hold.Milliseconds()})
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
	return errors.Join(writeJSON(filepath.Join(dir, "sqlite-samples.json"), sample), writeJSON(filepath.Join(dir, "integrity.json"), map[string]any{"integrityCheck": integrity, "database": "independent testdb fixture", "busyTimeoutMS": 5000}), writeJSON(filepath.Join(dir, "cleanup.json"), map[string]any{"status": "cleanup via held fixture deferred until connections closed"}))
}
