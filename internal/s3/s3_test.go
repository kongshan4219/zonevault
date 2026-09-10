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

// newTestService 建好专属的 s3_credentials/buckets/files 三张表,返回一个
// 可直接使用、已经接上真实 files.Service 的 Service。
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

func newTestService(t *testing.T, now time.Time) *Service {
	t.Helper()
	db := testDB(t)
	prefix := fmt.Sprintf("zvtest_%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)
	applyMigration(t, db, "s3_credentials", "s3_credentials", prefix)
	applyMigration(t, db, "s3_credentials_ids_to_uuid", "s3_credentials", prefix)
	applyMigration(t, db, "buckets", "buckets", prefix)
	applyMigration(t, db, "buckets_ids_to_uuid", "buckets", prefix)
	applyMigration(t, db, "buckets_add_public_read", "buckets", prefix)
	createFilesTable(t, db, prefix)
	applyMultipartMigration(t, db, prefix)
	t.Cleanup(func() { dropPrefixed(t, db, prefix) })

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
