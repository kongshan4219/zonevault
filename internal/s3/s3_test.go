package s3

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/database"
	"zonevault/internal/files"
	"zonevault/internal/testdb"
)

var (
	testDBOnce   sync.Once
	testDBHandle *database.DB

	testDBErr error
)

var (
	// sharedPrefix 标识本包 fixture；每次运行已有独立数据库文件。
	sharedPrefix = fmt.Sprintf("zvtest_%d_", os.Getpid())
	sharedTables []string
	// sharedReady 只在串行的测试之间读写,不需要加锁;建表失败时保持 false,
	// 下一个测试会重试,不会拿到建了一半的表。
	sharedReady bool
	// prefixSeq 只给 newIsolatedTestService 分配独占前缀,共用表不用它。
	prefixSeq atomic.Uint64
)

func testDB(t *testing.T) *database.DB {
	t.Helper()
	testDBOnce.Do(func() { testDBHandle, cleanupDB, testDBErr = testdb.Open() })
	if testDBErr != nil {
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

func createFilesTable(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	testdb.Create(t, db, prefix, "files")
}

var testEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func applyMultipartMigration(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	testdb.Create(t, db, prefix, "s3_multipart_uploads", "s3_multipart_parts")
}

// TestMain 在整包跑完之后关闭并删除本包的独立 SQLite fixture。
func TestMain(m *testing.M) {
	code := m.Run()
	if cleanupDB != nil {
		cleanupDB()
	}
	os.Exit(code)
}

// ensureSharedTables 第一次调用时建表,之后每次调用只清空行。清行放在 setup
// 而不是 teardown:上一个测试无论怎么失败或 panic,下一个测试拿到的都是空表。
func ensureSharedTables(t *testing.T, db *database.DB) {
	t.Helper()
	if !sharedReady {
		// 清掉本次建表失败可能留下的部分结构，再完整建立 fixture。
		dropPrefixed(t, db, sharedPrefix)
		createS3Tables(t, db, sharedPrefix)
		// 建完之后回读一遍,sharedTables 就是"实际建出来的全部表",不依赖
		// 任何人手工维护的清单。
		sharedTables = listPrefixed(t, db, sharedPrefix)
		sharedReady = true
		return // 刚建出来就是空的,不用再清一遍
	}
	truncateSharedTables(t, db)
}

func truncateSharedTables(t *testing.T, db *database.DB) {
	t.Helper()
	ctx := testCtx(t)
	for _, name := range sharedTables {
		if _, err := db.ExecContext(ctx, "DELETE FROM `"+name+"`"); err != nil {
			t.Fatalf("clear %s: %v", name, err)
		}
	}
}

// listPrefixed 列出当前库里所有以 prefix 开头的表。用 Go 过滤而不是 SQL 的
// LIKE:'_' 是 LIKE 的通配符,而这些前缀里全是下划线。
func listPrefixed(t *testing.T, db *database.DB, prefix string) []string {
	t.Helper()
	rows, err := db.QueryContext(testCtx(t),
		"SELECT name FROM sqlite_schema WHERE type = 'table'")
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var found []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("list tables: %v", err)
		}
		if strings.HasPrefix(name, prefix) {
			found = append(found, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	return found
}

// dropPrefixed 清理本次 fixture 的指定前缀，供建表失败后的重新初始化使用。
func dropPrefixed(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	ctx := testCtx(t)
	for _, name := range listPrefixed(t, db, prefix) {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
}

// createS3Tables 建出本包 fixture 要用的全部表,顺序就是这些表在生产环境
// 经历过的迁移顺序。
func createS3Tables(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	testdb.Create(t, db, prefix, "files", "file_shares", "trashed_files", "s3_credentials", "buckets", "s3_multipart_uploads", "s3_multipart_parts")
}

// newServiceOn 只做接线,不建表,供共用表和独占表两条路径复用。
func newServiceOn(db *database.DB, prefix string, now time.Time) *Service {
	filesService := &files.Service{
		DB:          db,
		FilesTable:  prefix + "files",
		TrashTable:  prefix + "trashed_files_unused", // 本包测试不涉及回收站,给个不会被用到的占位表名
		SharesTable: prefix + "file_shares",
		Now:         func() time.Time { return now },
	}

	return &Service{
		DB:                    db,
		Files:                 filesService,
		CredentialsTable:      prefix + "s3_credentials",
		BucketsTable:          prefix + "buckets",
		MultipartUploadsTable: prefix + "s3_multipart_uploads",
		MultipartPartsTable:   prefix + "s3_multipart_parts",
		Now:                   func() time.Time { return now },
	}
}

// newTestService 返回一个指向本包共用表的 Service,表里保证是空的。
func newTestService(t *testing.T, now time.Time) *Service {
	t.Helper()
	db := testDB(t)
	ensureSharedTables(t, db)
	return newServiceOn(db, sharedPrefix, now)
}

func newIsolatedTestService(t *testing.T, now time.Time) *Service {
	t.Helper()
	db := testDB(t)
	// 前缀刻意不落在 sharedPrefix("zvtest_<pid>_")之下——共用表建好之后要
	// 按前缀回读一遍登记表名,独占表要是也以 sharedPrefix 开头就会被算进去。
	prefix := fmt.Sprintf("zvtest_iso%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)
	createS3Tables(t, db, prefix)
	t.Cleanup(func() { dropPrefixed(t, db, prefix) })
	return newServiceOn(db, prefix, now)
}

func mustFolder(t *testing.T, filesSvc *files.Service, ownerID uuid.UUID, parentID *uuid.UUID, name string) files.Node {
	t.Helper()
	n, err := filesSvc.CreateFolder(context.Background(), ownerID, parentID, name)
	if err != nil {
		t.Fatalf("CreateFolder(%q): %v", name, err)
	}
	return n
}

func mustFile(t *testing.T, filesSvc *files.Service, ownerID uuid.UUID, parentID *uuid.UUID, name string, size int64) files.Node {
	t.Helper()
	n, err := filesSvc.CreateFile(context.Background(), ownerID, parentID, name, size, uuid.New())
	if err != nil {
		t.Fatalf("CreateFile(%q): %v", name, err)
	}
	return n
}

var cleanupDB func()
