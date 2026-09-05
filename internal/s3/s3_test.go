// 这套 DB fixture 工具是特意从 internal/files/files_test.go 复制过来的
// (AGENTS.md §6:各包 fixture 刻意不共用):只连一次 config.json 里的 MySQL,
// 每个 fixture 用自己专属的 zvtest_<pid>_<n>_ 表名前缀隔离,用前用后都删掉。
package s3

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"database/sql"

	_ "github.com/go-sql-driver/mysql"

	"zonevault/internal/config"
	"zonevault/internal/files"
	"zonevault/internal/migrate"
)

var (
	testDBOnce   sync.Once
	testDBHandle *sql.DB
	testDBSkip   string
	testDBErr    error
	prefixSeq    atomic.Uint64
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	testDBOnce.Do(func() {
		path := os.Getenv("ZONEVAULT_TEST_CONFIG")
		if path == "" {
			path = filepath.Join("..", "..", "config.json")
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the s3 tests", path)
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

// applyMigration 找到嵌入迁移里名字为 name 的那一份 SQL,把它涉及的表名
// 换成 prefix+table 后原样执行——和 internal/files/files_test.go 的
// createFilesTable 是同一个思路。s3_credentials/buckets 两张表都没有
// CHECK 约束,不需要额外重命名 schema 级别的约束名。
func applyMigration(t *testing.T, db *sql.DB, name, table, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == name {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", name)
	}
	ddl := strings.ReplaceAll(m.SQL, "`"+table+"`", "`"+prefix+table+"`")
	if !strings.Contains(ddl, "`"+prefix+table+"`") {
		t.Fatalf("could not point the %s migration at %s%s", name, prefix, table)
	}
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("apply %s migration against %s%s: %v", name, prefix, table, err)
	}
}

// createFilesTable 建好一张专属的 files 表,重放 0009/0011/0013/0015 四条
// 迁移(和 internal/files/files_test.go 的 createFilesTable 同一套序列),
// 让本包测试用的 files.Service 依赖一张形状和正式表完全一致的表。
func createFilesTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)

	find := func(name string) migrate.Migration {
		for _, cand := range source {
			if cand.Name == name {
				return cand
			}
		}
		t.Fatalf("embedded migration %q not found", name)
		return migrate.Migration{}
	}

	m := find("files")
	ddl := strings.ReplaceAll(m.SQL, "`files`", "`"+prefix+"files`")
	ddl = strings.ReplaceAll(ddl, "`chk_files_type`", "`"+prefix+"chk_files_type`")
	ddl = strings.ReplaceAll(ddl, "`chk_files_status`", "`"+prefix+"chk_files_status`")
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("apply files migration against %sfiles: %v", prefix, err)
	}

	drop := find("files_drop_status")
	dropDDL := strings.ReplaceAll(drop.SQL, "`files`", "`"+prefix+"files`")
	dropDDL = strings.ReplaceAll(dropDDL, "`chk_files_status`", "`"+prefix+"chk_files_status`")
	if _, err := db.ExecContext(ctx, dropDDL); err != nil {
		t.Fatalf("apply files_drop_status migration against %sfiles: %v", prefix, err)
	}

	addDeletedAt := find("files_add_deleted_at")
	addDeletedAtDDL := strings.ReplaceAll(addDeletedAt.SQL, "`files`", "`"+prefix+"files`")
	if _, err := db.ExecContext(ctx, addDeletedAtDDL); err != nil {
		t.Fatalf("apply files_add_deleted_at migration against %sfiles: %v", prefix, err)
	}

	dropSoftDelete := find("files_drop_soft_delete")
	dropSoftDeleteDDL := strings.ReplaceAll(dropSoftDelete.SQL, "`files`", "`"+prefix+"files`")
	if _, err := db.ExecContext(ctx, dropSoftDeleteDDL); err != nil {
		t.Fatalf("apply files_drop_soft_delete migration against %sfiles: %v", prefix, err)
	}

	addIsPublic := find("files_add_is_public")
	addIsPublicDDL := strings.ReplaceAll(addIsPublic.SQL, "`files`", "`"+prefix+"files`")
	if _, err := db.ExecContext(ctx, addIsPublicDDL); err != nil {
		t.Fatalf("apply files_add_is_public migration against %sfiles: %v", prefix, err)
	}
}

var testEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// newTestService 建好专属的 s3_credentials/buckets/files 三张表,返回一个
// 可直接使用、已经接上真实 files.Service 的 Service。
func newTestService(t *testing.T, now time.Time) *Service {
	t.Helper()
	db := testDB(t)
	prefix := fmt.Sprintf("zvtest_%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)
	applyMigration(t, db, "s3_credentials", "s3_credentials", prefix)
	applyMigration(t, db, "buckets", "buckets", prefix)
	createFilesTable(t, db, prefix)
	t.Cleanup(func() { dropPrefixed(t, db, prefix) })

	filesService := &files.Service{
		DB:         db,
		FilesTable: prefix + "files",
		TrashTable: prefix + "trashed_files_unused", // 本包测试不涉及回收站,给个不会被用到的占位表名
		Now:        func() time.Time { return now },
	}

	return &Service{
		DB:               db,
		Files:            filesService,
		CredentialsTable: prefix + "s3_credentials",
		BucketsTable:     prefix + "buckets",
		Now:              func() time.Time { return now },
	}
}

func mustFolder(t *testing.T, filesSvc *files.Service, ownerID uint64, parentID *uint64, name string) files.Node {
	t.Helper()
	n, err := filesSvc.CreateFolder(context.Background(), ownerID, parentID, name)
	if err != nil {
		t.Fatalf("CreateFolder(%q): %v", name, err)
	}
	return n
}

func mustFile(t *testing.T, filesSvc *files.Service, ownerID uint64, parentID *uint64, name string, size int64) files.Node {
	t.Helper()
	n, err := filesSvc.CreateFile(context.Background(), ownerID, parentID, name, size, 1)
	if err != nil {
		t.Fatalf("CreateFile(%q): %v", name, err)
	}
	return n
}
