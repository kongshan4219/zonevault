// 这套 DB fixture 工具是特意从 internal/files/files_test.go 复制过来的
// (AGENTS.md §6:各包 fixture 刻意不共用):只连一次 config.json 里的 MySQL,
// 整包共用一套 zvtest_<pid>_ 前缀的表,建表只做一次,测试之间用 DELETE 清行
// (切片 48)。
package s3

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"database/sql"

	"github.com/google/uuid"

	_ "github.com/go-sql-driver/mysql"

	"zonevault/internal/config"
	"zonevault/internal/files"
	"zonevault/internal/migrate"
)

// backfillBlockPattern 匹配迁移文件里 "-- BEGIN BACKFILL ... -- END BACKFILL"
// 之间的整段(含首尾标记行)。这些 UPDATE 语句是跨表回填,针对的是刚建出来、
// 本来就是空的 fixture 表毫无意义,而且部分回填语句引用的表在这里的窄
// fixture 里根本没建出来;重放这批 UUID 迁移时统一先剥掉这一段,只留纯粹
// 描述表结构变化的 ALTER TABLE 语句。
var backfillBlockPattern = regexp.MustCompile(`(?s)-- BEGIN BACKFILL.*?-- END BACKFILL\n`)

func stripBackfill(sql string) string {
	return backfillBlockPattern.ReplaceAllString(sql, "")
}

var (
	testDBOnce   sync.Once
	testDBHandle *sql.DB
	testDBSkip   string
	testDBErr    error
)

// 切片 48(docs/slices/48-test-fixture-speedup.md):整包共用一套 zvtest_ 表。
// 远程 MySQL 一条 CREATE/ALTER TABLE 要 0.2–1.2s,一条 DELETE 只要 1ms,逐个
// 测试建表再删表曾经占掉本包九成以上的耗时。共用是安全的:本仓库没有任何
// t.Parallel(),包内测试严格串行。
var (
	// sharedPrefix 一个包一套;pid 保证并发跑的其它包不会撞上。
	sharedPrefix = fmt.Sprintf("zvtest_%d_", os.Getpid())
	// sharedTables 存的是带前缀的完整表名,在第一次建表之后从
	// information_schema 回读填上。不手写清单:手写的迟早会和建表流程对不
	// 上,漏登记的表不会被清空,它的行会漏进下一个测试,这种污染极难排查。
	sharedTables []string
	// sharedReady 只在串行的测试之间读写,不需要加锁;建表失败时保持 false,
	// 下一个测试会重试,不会拿到建了一半的表。
	sharedReady bool
	// prefixSeq 只给 newIsolatedTestService 分配独占前缀,共用表不用它。
	prefixSeq atomic.Uint64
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

// applyMigration 找到嵌入迁移里名字为 name 的那一份 SQL,剥掉跨表回填段后
// 把它涉及的表名换成 prefix+table 再原样执行——和 internal/files/files_test.go
// 的 createFilesTable 是同一个思路。s3_credentials/buckets 两张表都没有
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
	ddl := stripBackfill(m.SQL)
	ddl = strings.ReplaceAll(ddl, "`"+table+"`", "`"+prefix+table+"`")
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

	idsToUUID := find("files_ids_to_uuid")
	idsToUUIDDDL := stripBackfill(idsToUUID.SQL)
	idsToUUIDDDL = strings.ReplaceAll(idsToUUIDDDL, "`files`", "`"+prefix+"files`")
	if _, err := db.ExecContext(ctx, idsToUUIDDDL); err != nil {
		t.Fatalf("apply files_ids_to_uuid migration against %sfiles: %v", prefix, err)
	}
	// files 是 0033(drop_legacy_integer_ids)清理的四张表之一,那份迁移把
	// 四张表的 DROP COLUMN 挤在一个文件里,不能整份重放(会指向其它三张没加
	// 前缀的真表)。手写同等效果的单表语句,让 fixture 表结构追上生产环境的
	// 最终形态——不然 id_old 会留着 NOT NULL 且没有默认值,后续 INSERT 会报
	// Error 1364。
	if _, err := db.ExecContext(ctx, "ALTER TABLE `"+prefix+"files` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %sfiles: %v", prefix, err)
	}

	// docs/slices/33-file-share-links.md §5:0035 建 file_shares 表 + 收尾
	// 迁移存量 is_public 数据/删列,同时触达 files/file_shares 两张表。
	shareLinks := find("files_share_links")
	shareLinksDDL := strings.ReplaceAll(shareLinks.SQL, "`files`", "`"+prefix+"files`")
	shareLinksDDL = strings.ReplaceAll(shareLinksDDL, "`file_shares`", "`"+prefix+"file_shares`")
	if _, err := db.ExecContext(ctx, shareLinksDDL); err != nil {
		t.Fatalf("apply files_share_links migration against %sfile_shares: %v", prefix, err)
	}
}

var testEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// 下面几个 helper 负责建表和接线:建表整包只做一次(见 ensureSharedTables),
// 接线每个测试各来一次。
// applyMultipartMigration 应用 0041_s3_multipart_uploads——单个迁移文件里
// 建了两张表,不能复用只替换一个表名的 applyMigration,和 createFilesTable
// 同一个"一次替换多个表名"的处理方式。
func applyMultipartMigration(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == "s3_multipart_uploads" {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", "s3_multipart_uploads")
	}
	ddl := strings.ReplaceAll(m.SQL, "`s3_multipart_uploads`", "`"+prefix+"s3_multipart_uploads`")
	ddl = strings.ReplaceAll(ddl, "`s3_multipart_parts`", "`"+prefix+"s3_multipart_parts`")
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("apply s3_multipart_uploads migration against %s: %v", prefix, err)
	}
}

// TestMain 在整包跑完之后统一删表——建表只发生一次,删表也只发生一次。
func TestMain(m *testing.M) {
	code := m.Run()
	if testDBHandle != nil {
		dropSharedTables(testDBHandle)
		testDBHandle.Close()
	}
	os.Exit(code)
}

// dropSharedTables 不接 *testing.T:TestMain 里没有 T,而且这是尽力而为的
// 收尾,失败不该改变已经跑完的测试结果,只往 stderr 打一行。
func dropSharedTables(db *sql.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, name := range sharedTables {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			fmt.Fprintf(os.Stderr, "drop %s: %v\n", name, err)
		}
	}
}

// ensureSharedTables 第一次调用时建表,之后每次调用只清空行。清行放在 setup
// 而不是 teardown:上一个测试无论怎么失败或 panic,下一个测试拿到的都是空表。
func ensureSharedTables(t *testing.T, db *sql.DB) {
	t.Helper()
	if !sharedReady {
		// 同一个 pid 上一次跑剩下的表(比如上次跑到一半被 Ctrl-C 打断)先
		// 清掉,否则 CREATE TABLE 会撞名。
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

func truncateSharedTables(t *testing.T, db *sql.DB) {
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
func listPrefixed(t *testing.T, db *sql.DB, prefix string) []string {
	t.Helper()
	rows, err := db.QueryContext(testCtx(t),
		"SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")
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

// dropPrefixed 删掉所有以 prefix 开头的表,只在建表之前清理上一次跑的残留时
// 用得到。
func dropPrefixed(t *testing.T, db *sql.DB, prefix string) {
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
func createS3Tables(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	applyMigration(t, db, "s3_credentials", "s3_credentials", prefix)
	applyMigration(t, db, "s3_credentials_ids_to_uuid", "s3_credentials", prefix)
	applyMigration(t, db, "buckets", "buckets", prefix)
	applyMigration(t, db, "buckets_ids_to_uuid", "buckets", prefix)
	applyMigration(t, db, "buckets_add_public_read", "buckets", prefix)
	createFilesTable(t, db, prefix)
	applyMultipartMigration(t, db, prefix)
}

// newServiceOn 只做接线,不建表,供共用表和独占表两条路径复用。
func newServiceOn(db *sql.DB, prefix string, now time.Time) *Service {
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

// newIsolatedTestService 给会改表结构的测试用:独占一套表,测试结束就删,
// 不碰共用表。目前只有 TestPublicReadMigrationDefaultsExistingBuckets 需要
// 它——那个测试先把 buckets.public_read 删掉再重放 0034,共用表要是被改坏
// (比如测试中途失败),整包后面的测试都会跟着挂。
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
