package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"zonevault/internal/instancelock"
)

func openTest(t *testing.T) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "metadata.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, path
}

func TestConnectionSettingsTimeAndReadOnly(t *testing.T) {
	db, path := openTest(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "CREATE TABLE sample (id INTEGER PRIMARY KEY, at INTEGER, until INTEGER) STRICT"); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 10, 10, 20, 30, 123456789, time.FixedZone("CST", 8*3600))
	if _, err := db.ExecContext(ctx, "INSERT INTO sample VALUES (1, ?, ?)", now, sql.NullTime{}); err != nil {
		t.Fatal(err)
	}
	var got time.Time
	var until sql.NullTime
	if err := db.QueryRowContext(ctx, "SELECT at, until FROM sample").Scan(&got, &until); err != nil {
		t.Fatal(err)
	}
	if !got.Equal(now.Truncate(time.Millisecond)) || got.Location() != time.UTC || until.Valid {
		t.Fatalf("time = %v, until = %+v", got, until)
	}
	var stored int64
	if err := db.QueryRowContext(ctx, "SELECT at FROM sample").Scan(&stored); err != nil || stored != now.UnixMilli() {
		t.Fatalf("stored timestamp: %d %v", stored, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var syncMode int
	if err := tx.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode); err != nil || syncMode != 2 {
		t.Fatalf("writer sync: %d %v", syncMode, err)
	}
	tx.Rollback()
	var wal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&wal); err != nil || wal != "wal" {
		t.Fatalf("journal: %s %v", wal, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("database permissions: %v %v", info, err)
	}
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.ExecContext(ctx, "DELETE FROM sample"); err == nil {
		t.Fatal("read-only database accepted a write")
	}
	if _, err := ro.BeginTx(ctx, nil); err == nil {
		t.Fatal("read-only database accepted a write transaction")
	}
	if _, err := db.read.ExecContext(ctx, "DELETE FROM sample"); err == nil {
		t.Fatal("reader pool accepted a write")
	}
	missing := filepath.Join(t.TempDir(), "absent.db")
	if _, err := OpenReadOnly(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing read-only: %v", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("read-only created a file")
	}
}

func TestConcurrentReadersWritersAndReopen(t *testing.T) {
	db, path := openTest(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "CREATE TABLE counter (id INTEGER PRIMARY KEY, n INTEGER); INSERT INTO counter VALUES (1, 0)"); err != nil {
		t.Fatal(err)
	}
	reader, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback()
	var old int
	if err := reader.QueryRowContext(ctx, "SELECT n FROM counter").Scan(&old); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					t.Error(err)
					return
				}
				var n int
				err = tx.QueryRowContext(ctx, "SELECT n FROM counter").Scan(&n)
				if err == nil {
					_, err = tx.ExecContext(ctx, "UPDATE counter SET n = ?", n+1)
				}
				if err == nil {
					err = tx.Commit()
				} else {
					tx.Rollback()
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	t.Logf("8 concurrent writers, 200 FULL commits with active read snapshot: %s", time.Since(start))
	var snapshot int
	if err := reader.QueryRowContext(ctx, "SELECT n FROM counter").Scan(&snapshot); err != nil || snapshot != old {
		t.Fatalf("snapshot: %d %v", snapshot, err)
	}
	reader.Rollback()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var n int
	if err := reopened.QueryRowContext(ctx, "SELECT n FROM counter").Scan(&n); err != nil || n != 200 {
		t.Fatalf("counter: %d %v", n, err)
	}
}

func TestOpenExistingDoesNotCreateDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing", "metadata.db")
	if _, err := OpenExisting(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing existing-only database: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(missing)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("existing-only open created a directory")
	}
	db, path := openTest(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "CREATE TABLE sample (n INTEGER)"); err != nil {
		t.Fatal(err)
	}
	existing, err := OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer existing.Close()
	if _, err := existing.ExecContext(ctx, "INSERT INTO sample VALUES (1)"); err != nil {
		t.Fatal(err)
	}
}

func TestBusyCancellationAndRollback(t *testing.T) {
	db, path := openTest(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "CREATE TABLE sample (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	// 使用第二个连接池模拟独立进程写锁，缩短本例的等待上限。
	if _, err := other.ExecContext(ctx, "PRAGMA busy_timeout=30"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO sample VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	_, err = other.ExecContext(ctx, "INSERT INTO sample VALUES (2)")
	if !IsBusy(err) {
		t.Fatalf("competing writer: %v", err)
	}
	tx.Rollback()
	cancelCtx, cancel := context.WithCancel(ctx)
	tx, err = db.BeginTx(cancelCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(cancelCtx, "INSERT INTO sample VALUES (3)"); err != nil {
		t.Fatal(err)
	}
	cancel()
	_ = tx.Rollback()
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sample").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rolled back rows: %d %v", n, err)
	}
}

func TestFullDatabaseDoesNotCommitPartialWrite(t *testing.T) {
	db, _ := openTest(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "CREATE TABLE sample (id INTEGER PRIMARY KEY, payload BLOB); INSERT INTO sample VALUES (1, x'01')"); err != nil {
		t.Fatal(err)
	}
	var pages int
	if err := db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("PRAGMA max_page_count=%d", pages+1)); err != nil {
		t.Fatal(err)
	}
	_, err := db.ExecContext(ctx, "INSERT INTO sample VALUES (2, zeroblob(1048576))")
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code() != sqlite3.SQLITE_FULL {
		t.Fatalf("disk full: %v", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sample").Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows: %d %v", n, err)
	}
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity: %s %v", integrity, err)
	}
}

func TestCanonicalLockAndCacheProtection(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "metadata.db")
	lock, err := AcquireInstanceLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireInstanceLock(filepath.Join(alias, "metadata.db")); !errors.Is(err, instancelock.ErrInstanceLocked) {
		t.Fatalf("alias lock: %v", err)
	}
	if err := ValidateLocation(path, alias); err == nil {
		t.Fatal("database inside aliased cache was accepted")
	}
	if err := ValidateLocation(path, filepath.Join(root, "cache")); err != nil {
		t.Fatal(err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	link := filepath.Join(root, "other.db")
	if err := os.Link(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link); err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Fatalf("hard link: %v", err)
	}
}

func TestReadOnlyDirectoryRejectsNewDatabase(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if db, err := Open(filepath.Join(dir, "metadata.db")); err == nil {
		db.Close()
		t.Fatal("created database in a read-only directory")
	}
}
