package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"zonevault/internal/database"
)

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// newFixture 每例使用磁盘上的独立 SQLite 文件。
func newFixture(t *testing.T) (*database.DB, string) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db, "zvtest_migration_"
}

// bookkeepingDDL 从真实的 0000 文件推导出 fixture 用的记账表,这样测试用的就是
// 生产环境实际用的那个表结构。
func bookkeepingDDL(t *testing.T, table string) string {
	t.Helper()
	body, err := embedded.ReadFile("sqlite/" + sourceDir + "/0000_" + DefaultTableName + ".up.sql")
	if err != nil {
		t.Fatalf("read the embedded bootstrap migration: %v", err)
	}
	ddl := strings.ReplaceAll(string(body), "`"+DefaultTableName+"`", "`"+table+"`")
	if !strings.Contains(ddl, "`"+table+"`") {
		t.Fatalf("could not point the bootstrap migration at %s", table)
	}
	return ddl
}

// testSource 为一个 fixture 构造一套迁移:0000 创建带前缀的记账表,之后每个
// name 各自拥有一个编号递增的文件。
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
					"  `id` INTEGER NOT NULL,\n"+
					"  PRIMARY KEY (`id`)\n"+
					");\n", prefix, name)),
		}
	}
	source, err := LoadFS(files)
	if err != nil {
		t.Fatalf("build the test migration set: %v", err)
	}
	return source
}

func newRunner(db *database.DB, prefix string, source []Migration) *Runner {
	return &Runner{
		DB:        db,
		Source:    source,
		TableName: prefix + DefaultTableName,
	}
}

// replaceSQL 改写一条迁移的内容和对应的校验和,模拟有人直接改了磁盘上的文件。
func replaceSQL(source []Migration, version int, body string) []Migration {
	out := append([]Migration(nil), source...)
	sum := sha256.Sum256([]byte(body))
	out[version].SQL = body
	out[version].Checksum = hex.EncodeToString(sum[:])
	return out
}

func tableInDB(t *testing.T, db *database.DB, name string) bool {
	t.Helper()
	var n int
	err := db.QueryRowContext(testCtx(t),
		"SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = ?",
		name).Scan(&n)
	if err != nil {
		t.Fatalf("look up %s: %v", name, err)
	}
	return n > 0
}

func mustExist(t *testing.T, db *database.DB, names ...string) {
	t.Helper()
	for _, name := range names {
		if !tableInDB(t, db, name) {
			t.Errorf("table %s was not created", name)
		}
	}
}

func mustNotExist(t *testing.T, db *database.DB, names ...string) {
	t.Helper()
	for _, name := range names {
		if tableInDB(t, db, name) {
			t.Errorf("table %s exists but should not", name)
		}
	}
}

func appliedRows(t *testing.T, db *database.DB, prefix string) []AppliedRecord {
	t.Helper()
	ctx := testCtx(t)
	r := newRunner(db, prefix, nil)
	records, err := r.loadApplied(ctx, db, prefix+DefaultTableName)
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

	// 版本 0 会记录自己那个文件,所以整条链条里没有校验不到的环节。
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

	// 0001 已经执行过了;改动它必须让启动中止,而且要在还没被碰过的 0002
	// 有机会执行之前就中止。
	edited := replaceSQL(testSource(t, prefix, "alpha", "beta"), 1,
		"CREATE TABLE IF NOT EXISTS `"+prefix+"alpha` (`id` INTEGER NOT NULL, PRIMARY KEY (`id`));\n")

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
	// 模拟一次被回滚的部署:数据库知道 0002,但这次构建不知道。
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

func TestRunRollsBackFailedMigration(t *testing.T) {
	db, prefix := newFixture(t)
	source := testSource(t, prefix, "alpha", "beta")
	broken := replaceSQL(source, 2, "CREATE TABLE `"+prefix+"beta` (id INTEGER); INSERT INTO absent VALUES (1);")
	_, err := newRunner(db, prefix, broken).Run(testCtx(t))
	if err == nil || !strings.Contains(err.Error(), "0002_beta.up.sql") {
		t.Fatalf("failure: %v", err)
	}
	mustNotExist(t, db, prefix+DefaultTableName, prefix+"alpha", prefix+"beta")
	if _, err := newRunner(db, prefix, source).Run(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	mustExist(t, db, prefix+"alpha", prefix+"beta")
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
	// Check 不能真的把它执行掉。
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
