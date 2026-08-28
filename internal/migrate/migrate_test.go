package migrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"zonevault/internal/config"
)

// These tests run against the MySQL named in config.json, per AGENTS.md §6.
// Isolation is by table name: every fixture owns a zvtest_<pid>_<n>_ prefix and
// drops everything under it, so no test ever touches the real schema_migrations
// table or any ZoneVault table.

var (
	testDBOnce   sync.Once
	testDBHandle *sql.DB
	testDBSkip   string
	testDBErr    error
	prefixSeq    atomic.Uint64
)

func TestMain(m *testing.M) {
	code := m.Run()
	if testDBHandle != nil {
		testDBHandle.Close()
	}
	os.Exit(code)
}

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	testDBOnce.Do(func() {
		path := os.Getenv("ZONEVAULT_TEST_CONFIG")
		if path == "" {
			path = filepath.Join("..", "..", "config.json")
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the schema tests", path)
			return
		}
		cfg, err := config.Load(path)
		if err != nil {
			testDBErr = err
			return
		}
		db, err := sql.Open("mysql", cfg.MySQL.DSN(true))
		if err != nil {
			testDBErr = fmt.Errorf("open mysql: %w", err)
			return
		}
		db.SetMaxOpenConns(8)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			// A configured but unreachable database is a failure, never a skip:
			// silently green schema tests are worse than red ones.
			db.Close()
			testDBErr = fmt.Errorf("connect to %s:%d/%s: %w", cfg.MySQL.Host, cfg.MySQL.Port, cfg.MySQL.Database, err)
			return
		}
		testDBHandle = db
	})
	switch {
	case testDBSkip != "":
		t.Skip(testDBSkip)
	case testDBErr != nil:
		t.Fatal(testDBErr)
	}
	return testDBHandle
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// newFixture hands a test its own table namespace, empty before and after.
func newFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db := testDB(t)
	prefix := fmt.Sprintf("zvtest_%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)
	t.Cleanup(func() { dropPrefixed(t, db, prefix) })
	return db, prefix
}

// dropPrefixed filters in Go rather than with LIKE, because '_' is a LIKE
// wildcard and every prefix is full of them.
func dropPrefixed(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	ctx := testCtx(t)
	rows, err := db.QueryContext(ctx,
		"SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var doomed []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("list tables: %v", err)
		}
		if strings.HasPrefix(name, prefix) {
			doomed = append(doomed, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	for _, name := range doomed {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
}

// bookkeepingDDL derives the fixture's bookkeeping table from the real 0000
// file, so the tests exercise the exact shape production uses.
func bookkeepingDDL(t *testing.T, table string) string {
	t.Helper()
	body, err := embedded.ReadFile(sourceDir + "/0000_" + DefaultTableName + ".up.sql")
	if err != nil {
		t.Fatalf("read the embedded bootstrap migration: %v", err)
	}
	ddl := strings.ReplaceAll(string(body), "`"+DefaultTableName+"`", "`"+table+"`")
	if !strings.Contains(ddl, "`"+table+"`") {
		t.Fatalf("could not point the bootstrap migration at %s", table)
	}
	return ddl
}

// testSource builds a migration set for one fixture: 0000 creates the prefixed
// bookkeeping table, and each name gets its own numbered file after it.
func testSource(t *testing.T, prefix string, names ...string) []Migration {
	t.Helper()
	files := fstest.MapFS{
		sourceDir + "/0000_" + DefaultTableName + ".up.sql": &fstest.MapFile{
			Data: []byte(bookkeepingDDL(t, prefix+DefaultTableName)),
		},
	}
	for i, name := range names {
		files[fmt.Sprintf("%s/%04d_%s.up.sql", sourceDir, i+1, name)] = &fstest.MapFile{
			Data: []byte(fmt.Sprintf(
				"CREATE TABLE IF NOT EXISTS `%s%s` (\n"+
					"  `id` INT UNSIGNED NOT NULL,\n"+
					"  PRIMARY KEY (`id`)\n"+
					") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;\n", prefix, name)),
		}
	}
	source, err := LoadFS(files)
	if err != nil {
		t.Fatalf("build the test migration set: %v", err)
	}
	return source
}

func newRunner(db *sql.DB, prefix string, source []Migration) *Runner {
	return &Runner{
		DB:          db,
		Source:      source,
		TableName:   prefix + DefaultTableName,
		LockTimeout: 30 * time.Second,
	}
}

// replaceSQL rewrites one migration's body and its checksum with it, standing
// in for someone editing a file on disk.
func replaceSQL(source []Migration, version int, body string) []Migration {
	out := append([]Migration(nil), source...)
	sum := sha256.Sum256([]byte(body))
	out[version].SQL = body
	out[version].Checksum = hex.EncodeToString(sum[:])
	return out
}

func tableInDB(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	err := db.QueryRowContext(testCtx(t),
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?",
		name).Scan(&n)
	if err != nil {
		t.Fatalf("look up %s: %v", name, err)
	}
	return n > 0
}

func mustExist(t *testing.T, db *sql.DB, names ...string) {
	t.Helper()
	for _, name := range names {
		if !tableInDB(t, db, name) {
			t.Errorf("table %s was not created", name)
		}
	}
}

func mustNotExist(t *testing.T, db *sql.DB, names ...string) {
	t.Helper()
	for _, name := range names {
		if tableInDB(t, db, name) {
			t.Errorf("table %s exists but should not", name)
		}
	}
}

func appliedRows(t *testing.T, db *sql.DB, prefix string) []AppliedRecord {
	t.Helper()
	ctx := testCtx(t)
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("acquire connection: %v", err)
	}
	defer conn.Close()
	r := newRunner(db, prefix, nil)
	records, err := r.loadApplied(ctx, conn, prefix+DefaultTableName)
	if err != nil {
		t.Fatalf("read bookkeeping rows: %v", err)
	}
	return records
}

func fileNames(ms []Migration) string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.FileName
	}
	return strings.Join(out, ",")
}

func TestRunCreatesSchemaFromScratch(t *testing.T) {
	db, prefix := newFixture(t)
	source := testSource(t, prefix, "alpha", "beta")

	status, err := newRunner(db, prefix, source).Run(testCtx(t))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !status.Bootstrapped {
		t.Error("Bootstrapped = false on an empty database, want true")
	}
	if status.Current != 2 {
		t.Errorf("Current = %d, want 2", status.Current)
	}
	if got, want := fileNames(status.Migrated), "0001_alpha.up.sql,0002_beta.up.sql"; got != want {
		t.Errorf("Migrated = %s, want %s", got, want)
	}
	if len(status.Applied) != 3 {
		t.Errorf("Applied = %d rows, want 3", len(status.Applied))
	}
	mustExist(t, db, prefix+DefaultTableName, prefix+"alpha", prefix+"beta")

	// Version 0 records its own file, so nothing in the chain is unchecked.
	rows := appliedRows(t, db, prefix)
	if rows[0].Version != 0 || rows[0].Checksum != source[0].Checksum {
		t.Errorf("row 0 = %+v, want version 0 with checksum %s", rows[0], source[0].Checksum)
	}
	for _, row := range rows {
		if row.State != StateSucceeded {
			t.Errorf("row %04d state = %s, want %s", row.Version, row.State, StateSucceeded)
		}
		if row.FinishedAt.IsZero() {
			t.Errorf("row %04d has no finished_at", row.Version)
		}
	}
}

func TestRunIsIdempotent(t *testing.T) {
	db, prefix := newFixture(t)
	source := testSource(t, prefix, "alpha", "beta")

	if _, err := newRunner(db, prefix, source).Run(testCtx(t)); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	status, err := newRunner(db, prefix, source).Run(testCtx(t))
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if len(status.Migrated) != 0 {
		t.Errorf("second Run applied %s, want nothing", fileNames(status.Migrated))
	}
	if status.Bootstrapped {
		t.Error("Bootstrapped = true on the second Run, want false")
	}
	if status.Current != 2 || len(status.Applied) != 3 {
		t.Errorf("Current = %d with %d rows, want 2 with 3", status.Current, len(status.Applied))
	}
}

func TestRunAppliesOnlyPending(t *testing.T) {
	db, prefix := newFixture(t)

	if _, err := newRunner(db, prefix, testSource(t, prefix, "alpha")).Run(testCtx(t)); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	status, err := newRunner(db, prefix, testSource(t, prefix, "alpha", "beta")).Run(testCtx(t))
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if got, want := fileNames(status.Migrated), "0002_beta.up.sql"; got != want {
		t.Errorf("Migrated = %s, want %s", got, want)
	}
	mustExist(t, db, prefix+"alpha", prefix+"beta")
}

func TestRunRejectsEditedMigration(t *testing.T) {
	db, prefix := newFixture(t)

	if _, err := newRunner(db, prefix, testSource(t, prefix, "alpha")).Run(testCtx(t)); err != nil {
		t.Fatalf("first Run: %v", err)
	}

	// 0001 was already applied; editing it must stop startup, and must stop it
	// before the untouched 0002 gets a chance to run.
	edited := replaceSQL(testSource(t, prefix, "alpha", "beta"), 1,
		"CREATE TABLE IF NOT EXISTS `"+prefix+"alpha` (`id` INT UNSIGNED NOT NULL, PRIMARY KEY (`id`)) ENGINE=InnoDB;\n")

	_, err := newRunner(db, prefix, edited).Run(testCtx(t))
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("Run error = %v, want ErrChecksumMismatch", err)
	}
	if !strings.Contains(err.Error(), "0001_alpha.up.sql") {
		t.Errorf("error %q does not name the offending file", err)
	}
	mustNotExist(t, db, prefix+"beta")
}

func TestRunRejectsDatabaseAheadOfCode(t *testing.T) {
	db, prefix := newFixture(t)

	if _, err := newRunner(db, prefix, testSource(t, prefix, "alpha", "beta")).Run(testCtx(t)); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	// A rolled-back deployment: the database knows 0002, this build does not.
	_, err := newRunner(db, prefix, testSource(t, prefix, "alpha")).Run(testCtx(t))
	if !errors.Is(err, ErrUnknownVersion) {
		t.Fatalf("Run error = %v, want ErrUnknownVersion", err)
	}
}

func TestRunRejectsDirtyState(t *testing.T) {
	db, prefix := newFixture(t)
	source := testSource(t, prefix, "alpha")

	if _, err := newRunner(db, prefix, source).Run(testCtx(t)); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if _, err := db.ExecContext(testCtx(t),
		"UPDATE `"+prefix+DefaultTableName+"` SET state = ?, error_text = ? WHERE version = 1",
		StateFailed, "disk full"); err != nil {
		t.Fatalf("mark row 1 failed: %v", err)
	}

	_, err := newRunner(db, prefix, source).Run(testCtx(t))
	if !errors.Is(err, ErrDirty) {
		t.Fatalf("Run error = %v, want ErrDirty", err)
	}
	if !strings.Contains(err.Error(), "disk full") {
		t.Errorf("error %q does not carry the recorded failure", err)
	}
}

func TestRunRejectsVersionGap(t *testing.T) {
	db, prefix := newFixture(t)
	source := testSource(t, prefix, "alpha", "beta")

	if _, err := newRunner(db, prefix, source).Run(testCtx(t)); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if _, err := db.ExecContext(testCtx(t),
		"DELETE FROM `"+prefix+DefaultTableName+"` WHERE version = 1"); err != nil {
		t.Fatalf("delete row 1: %v", err)
	}

	_, err := newRunner(db, prefix, source).Run(testCtx(t))
	if !errors.Is(err, ErrVersionGap) {
		t.Fatalf("Run error = %v, want ErrVersionGap", err)
	}
}

func TestRunRecordsAFailedMigration(t *testing.T) {
	db, prefix := newFixture(t)
	broken := replaceSQL(testSource(t, prefix, "alpha", "beta"), 2,
		"CREATE TABLE `"+prefix+"beta` (this is not valid sql);\n")

	_, err := newRunner(db, prefix, broken).Run(testCtx(t))
	if err == nil {
		t.Fatal("Run succeeded on invalid SQL, want an error")
	}
	if !strings.Contains(err.Error(), "0002_beta.up.sql") {
		t.Errorf("error %q does not name the failing file", err)
	}

	// MySQL cannot roll back DDL, so the row is the only trace of what broke.
	rows := appliedRows(t, db, prefix)
	if len(rows) != 3 {
		t.Fatalf("bookkeeping has %d rows, want 3", len(rows))
	}
	if rows[2].State != StateFailed {
		t.Errorf("row 0002 state = %s, want %s", rows[2].State, StateFailed)
	}
	if rows[2].ErrorText == "" {
		t.Error("row 0002 recorded no error_text")
	}
	mustExist(t, db, prefix+"alpha")
	mustNotExist(t, db, prefix+"beta")

	// And the next start refuses to continue over the wreckage.
	if _, err := newRunner(db, prefix, broken).Run(testCtx(t)); !errors.Is(err, ErrDirty) {
		t.Fatalf("restart error = %v, want ErrDirty", err)
	}
}

func TestConcurrentRunsApplyEachMigrationOnce(t *testing.T) {
	db, prefix := newFixture(t)
	source := testSource(t, prefix, "alpha", "beta")

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		migrated int
		failures []error
	)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, err := newRunner(db, prefix, source).Run(context.Background())
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failures = append(failures, err)
				return
			}
			migrated += len(status.Migrated)
		}()
	}
	wg.Wait()

	for _, err := range failures {
		t.Errorf("concurrent Run: %v", err)
	}
	if migrated != 2 {
		t.Errorf("the two runs applied %d migrations in total, want 2", migrated)
	}
	if rows := appliedRows(t, db, prefix); len(rows) != 3 {
		t.Errorf("bookkeeping has %d rows, want 3", len(rows))
	}
	mustExist(t, db, prefix+"alpha", prefix+"beta")
}

func TestCheckLeavesAnUninitializedDatabaseAlone(t *testing.T) {
	db, prefix := newFixture(t)
	source := testSource(t, prefix, "alpha")

	status, err := newRunner(db, prefix, source).Check(testCtx(t))
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if status.Initialized {
		t.Error("Initialized = true, want false")
	}
	if len(status.Pending) != 2 {
		t.Errorf("Pending = %d, want 2", len(status.Pending))
	}
	mustNotExist(t, db, prefix+DefaultTableName, prefix+"alpha")
}

func TestCheckReportsPendingThenUpToDate(t *testing.T) {
	db, prefix := newFixture(t)

	if _, err := newRunner(db, prefix, testSource(t, prefix, "alpha")).Run(testCtx(t)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	full := testSource(t, prefix, "alpha", "beta")

	status, err := newRunner(db, prefix, full).Check(testCtx(t))
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !status.Initialized || status.Current != 1 {
		t.Errorf("Initialized = %v at version %d, want true at 1", status.Initialized, status.Current)
	}
	if got, want := fileNames(status.Pending), "0002_beta.up.sql"; got != want {
		t.Errorf("Pending = %s, want %s", got, want)
	}
	// Check must not have applied it.
	mustNotExist(t, db, prefix+"beta")

	if _, err := newRunner(db, prefix, full).Run(testCtx(t)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	status, err = newRunner(db, prefix, full).Check(testCtx(t))
	if err != nil {
		t.Fatalf("Check after Run: %v", err)
	}
	if len(status.Pending) != 0 || status.Current != 2 {
		t.Errorf("Pending = %d at version %d, want 0 at 2", len(status.Pending), status.Current)
	}
}
