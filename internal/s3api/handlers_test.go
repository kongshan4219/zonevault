// 这套 DB fixture 工具是特意从 internal/s3/s3_test.go 复制过来的(AGENTS.md
// §6:各包 fixture 刻意不共用):只连一次 config.json 里的 MySQL,整包共用一套
// zvtest_<pid>_ 前缀的表,建表只做一次,测试之间用 DELETE 清行(切片 48)。
package s3api

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"database/sql"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"zonevault/internal/config"
	"zonevault/internal/files"
	"zonevault/internal/migrate"
	"zonevault/internal/s3"
)

var backfillBlockPattern = regexp.MustCompile(`(?s)-- BEGIN BACKFILL.*?-- END BACKFILL\n?`)

func stripBackfill(sql string) string {
	return backfillBlockPattern.ReplaceAllString(sql, "")
}

var (
	handlerTestDBOnce   sync.Once
	handlerTestDBHandle *sql.DB
	handlerTestDBSkip   string
	handlerTestDBErr    error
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
)

func handlerTestDB(t *testing.T) *sql.DB {
	t.Helper()
	handlerTestDBOnce.Do(func() {
		path := os.Getenv("ZONEVAULT_TEST_CONFIG")
		if path == "" {
			path = filepath.Join("..", "..", "config.json")
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			handlerTestDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the s3api tests", path)
			return
		}
		cfg, err := config.Load(path)
		if err != nil {
			handlerTestDBErr = err
			return
		}
		db, err := sql.Open("mysql", cfg.MySQL.DSN(true))
		if err != nil {
			handlerTestDBErr = fmt.Errorf("open mysql: %w", err)
			return
		}
		db.SetMaxOpenConns(8)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			db.Close()
			handlerTestDBErr = fmt.Errorf("connect to %s:%d/%s: %w", cfg.MySQL.Host, cfg.MySQL.Port, cfg.MySQL.Database, err)
			return
		}
		handlerTestDBHandle = db
	})
	switch {
	case handlerTestDBSkip != "":
		t.Skip(handlerTestDBSkip)
	case handlerTestDBErr != nil:
		t.Fatal(handlerTestDBErr)
	}
	return handlerTestDBHandle
}

func handlerTestCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func handlerApplyMigration(t *testing.T, db *sql.DB, name, table, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := handlerTestCtx(t)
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
	ddl := strings.ReplaceAll(stripBackfill(m.SQL), "`"+table+"`", "`"+prefix+table+"`")
	if !strings.Contains(ddl, "`"+prefix+table+"`") {
		t.Fatalf("could not point the %s migration at %s%s", name, prefix, table)
	}
	// CHECK 约束名是整个 schema 级别唯一的,不是表级别的(和
	// internal/zonewrite/zonewrite_test.go 的 checkConstraintNamePattern 同一个
	// 处理方式)。s3_credentials/buckets/upload_tasks 都没有 CHECK 约束,这条
	// 正则替换对它们是无操作,只有 zone_contents/trashed_files 真正需要。
	ddl = checkConstraintNamePattern.ReplaceAllString(ddl, "`"+prefix+"$1`")
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("apply %s migration against %s%s: %v", name, prefix, table, err)
	}
}

var checkConstraintNamePattern = regexp.MustCompile("`(chk_[a-zA-Z0-9_]+)`")

func handlerCreateFilesTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := handlerTestCtx(t)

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
	idsToUUIDDDL := strings.ReplaceAll(stripBackfill(idsToUUID.SQL), "`files`", "`"+prefix+"files`")
	if _, err := db.ExecContext(ctx, idsToUUIDDDL); err != nil {
		t.Fatalf("apply files_ids_to_uuid migration against %sfiles: %v", prefix, err)
	}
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

// handlerApplyMultipartMigration 应用 0041_s3_multipart_uploads——单个迁移
// 文件里建了两张表,不能复用只替换一个表名的 handlerApplyMigration,和
// handlerCreateFilesTable 同一个"一次替换多个表名"的处理方式。
func handlerApplyMultipartMigration(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := handlerTestCtx(t)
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

var handlerTestEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// testHandlerEnv 打包一次测试要用到的全部依赖:s3.Service(建密钥/建对照
// 用的桶)、files.Service(建目录/文件做 fixture)和挂载了 SigV4 鉴权的
// http.Handler。
type testHandlerEnv struct {
	s3      *s3.Service
	files   *files.Service
	handler http.Handler
}

// TestMain 在整包跑完之后统一删表——建表只发生一次,删表也只发生一次。
func TestMain(m *testing.M) {
	code := m.Run()
	if handlerTestDBHandle != nil {
		dropSharedTables(handlerTestDBHandle)
		handlerTestDBHandle.Close()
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
		createS3APITables(t, db, sharedPrefix)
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
	ctx := handlerTestCtx(t)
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
	rows, err := db.QueryContext(handlerTestCtx(t),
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
	ctx := handlerTestCtx(t)
	for _, name := range listPrefixed(t, db, prefix) {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
}

// createS3APITables 建出本包两个 fixture 要用的表的并集,顺序就是这些表在
// 生产环境经历过的迁移顺序。newTestHandlerEnv 只用得到前半部分,但整包共用
// 一套表,建表时一次建全,多出来的几张空表对它没有影响。
func createS3APITables(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	handlerApplyMigration(t, db, "s3_credentials", "s3_credentials", prefix)
	handlerApplyMigration(t, db, "s3_credentials_ids_to_uuid", "s3_credentials", prefix)
	handlerApplyMigration(t, db, "buckets", "buckets", prefix)
	handlerApplyMigration(t, db, "buckets_ids_to_uuid", "buckets", prefix)
	handlerApplyMigration(t, db, "buckets_add_public_read", "buckets", prefix)
	handlerCreateFilesTable(t, db, prefix)
	handlerApplyMultipartMigration(t, db, prefix)
	handlerApplyMigration(t, db, "trashed_files", "trashed_files", prefix)
	handlerApplyMigration(t, db, "trashed_files_ids_to_uuid", "trashed_files", prefix)
	handlerApplyMigration(t, db, "upload_tasks", "upload_tasks", prefix)
	handlerApplyMigration(t, db, "upload_tasks_add_target_file_id", "upload_tasks", prefix)
	handlerApplyMigration(t, db, "upload_tasks_drop_target_file_id", "upload_tasks", prefix)
	handlerApplyMigration(t, db, "upload_tasks_add_overwrite", "upload_tasks", prefix)
	handlerApplyMigration(t, db, "upload_tasks_ids_to_uuid", "upload_tasks", prefix)
	handlerApplyMigration(t, db, "zone_contents", "zone_contents", prefix)
	handlerApplyMigration(t, db, "zone_content_segments", "zone_content_segments", prefix)
	handlerApplyMigration(t, db, "zone_contents_add_md5", "zone_contents", prefix)
	handlerApplyMigration(t, db, "zone_contents_ids_to_uuid", "zone_contents", prefix)
	if _, err := db.ExecContext(handlerTestCtx(t), "ALTER TABLE `"+prefix+"zone_contents` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %szone_contents: %v", prefix, err)
	}
	handlerApplyMigration(t, db, "zone_content_segments_ids_to_uuid", "zone_content_segments", prefix)
	handlerApplyMigration(t, db, "devices", "devices", prefix)
	handlerApplyMigration(t, db, "devices_ids_to_uuid", "devices", prefix)
	if _, err := db.ExecContext(handlerTestCtx(t), "ALTER TABLE `"+prefix+"devices` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %sdevices: %v", prefix, err)
	}
}

// newTestHandlerEnv 返回一套指向本包共用表的依赖,表里保证是空的。
func newTestHandlerEnv(t *testing.T, now time.Time) testHandlerEnv {
	t.Helper()
	db := handlerTestDB(t)
	ensureSharedTables(t, db)
	prefix := sharedPrefix

	filesSvc := &files.Service{
		DB: db, FilesTable: prefix + "files",
		TrashTable:  prefix + "trashed_files_unused",
		SharesTable: prefix + "file_shares",
		Now:         func() time.Time { return now },
	}
	s3Svc := &s3.Service{
		DB: db, Files: filesSvc,
		CredentialsTable: prefix + "s3_credentials", BucketsTable: prefix + "buckets",
		MultipartUploadsTable: prefix + "s3_multipart_uploads", MultipartPartsTable: prefix + "s3_multipart_parts",
		Now: func() time.Time { return now },
	}
	return testHandlerEnv{s3: s3Svc, files: filesSvc, handler: NewHandler(s3Svc, nil, nil, 0)}
}

// signedRequest 建一个签好名的请求,用真实创建出来的凭据(access key +
// 明文 secret,和真实客户端拿到的东西一样)去签,payload 固定用
// UNSIGNED-PAYLOAD(§4.2 表格里的这批端点都没有真正的请求体)。
func (env testHandlerEnv) signedRequest(t *testing.T, accessKeyID, secret string, now time.Time, method, target string) *http.Request {
	t.Helper()
	signer := testSigner{accessKeyID: accessKeyID, secret: secret, region: "us-east-1", now: now}
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set(amzDateHeader, signer.amzDate())
	r.Header.Set(amzContentSHA256Header, unsignedPayload)
	signer.sign(r, []string{"host", amzDateHeaderLower, amzContentSHA256HeaderLower}, unsignedPayload)
	return r
}

func mustCreateCredential(t *testing.T, env testHandlerEnv, userID uuid.UUID) (accessKeyID, secret string) {
	t.Helper()
	cred, secret, err := env.s3.CreateCredential(context.Background(), userID, "")
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	return cred.AccessKeyID, secret
}

func mustHandlerFolder(t *testing.T, filesSvc *files.Service, ownerID uuid.UUID, parentID *uuid.UUID, name string) files.Node {
	t.Helper()
	n, err := filesSvc.CreateFolder(context.Background(), ownerID, parentID, name)
	if err != nil {
		t.Fatalf("CreateFolder(%q): %v", name, err)
	}
	return n
}

func mustHandlerFile(t *testing.T, filesSvc *files.Service, ownerID uuid.UUID, parentID *uuid.UUID, name string, size int64) files.Node {
	t.Helper()
	n, err := filesSvc.CreateFile(context.Background(), ownerID, parentID, name, size, uuid.New())
	if err != nil {
		t.Fatalf("CreateFile(%q): %v", name, err)
	}
	return n
}

var testOwnerID = uuid.New()
var testOwnerID2 = uuid.New()

func TestHandleListBucketsReturnsOnlyOwnBuckets(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)

	folder1 := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", folder1.ID); err != nil {
		t.Fatalf("CreateBucket(1): %v", err)
	}
	folder2 := mustHandlerFolder(t, env.files, testOwnerID2, nil, "别人的目录")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID2, "someone-elses-bucket", folder2.ID); err != nil {
		t.Fatalf("CreateBucket(2): %v", err)
	}

	r := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp listAllMyBucketsResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v; body=%s", err, rec.Body.String())
	}
	if len(resp.Buckets) != 1 || resp.Buckets[0].Name != "backup-nas" {
		t.Fatalf("buckets = %+v, want only backup-nas", resp.Buckets)
	}
}

func TestHandleCreateBucketViaPutAndIdempotentRepeat(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)

	r1 := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/new-bucket")
	rec1 := httptest.NewRecorder()
	env.handler.ServeHTTP(rec1, r1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first PUT status = %d, body = %s", rec1.Code, rec1.Body.String())
	}

	r2 := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/new-bucket")
	rec2 := httptest.NewRecorder()
	env.handler.ServeHTTP(rec2, r2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("idempotent PUT status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
}

func TestHandleCreateBucketRejectsInvalidNameAsXMLError(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)

	r := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/AB")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	if err := xml.Unmarshal(rec.Body.Bytes(), &xerr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if xerr.Code != "InvalidBucketName" {
		t.Errorf("Code = %q, want InvalidBucketName", xerr.Code)
	}
}

func TestHandleCreateBucketRejectsNameOwnedByAnotherUser(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	_, _ = mustCreateCredential(t, env, testOwnerID)
	accessKeyID2, secret2 := mustCreateCredential(t, env, testOwnerID2)

	folder1 := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "shared-name", folder1.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedRequest(t, accessKeyID2, secret2, handlerTestEpoch, "PUT", "http://s3.example.internal/shared-name")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	xml.Unmarshal(rec.Body.Bytes(), &xerr)
	if xerr.Code != "BucketAlreadyExists" {
		t.Errorf("Code = %q, want BucketAlreadyExists", xerr.Code)
	}
}

func TestHandleHeadBucket(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)
	folder := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	ok := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "HEAD", "http://s3.example.internal/backup-nas")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, ok)
	if rec.Code != http.StatusOK {
		t.Fatalf("existing bucket status = %d", rec.Code)
	}

	missing := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "HEAD", "http://s3.example.internal/no-such-bucket")
	rec2 := httptest.NewRecorder()
	env.handler.ServeHTTP(rec2, missing)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("missing bucket status = %d", rec2.Code)
	}
}

func TestHandleDeleteBucketRequiresEmpty(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)
	folder := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	mustHandlerFile(t, env.files, testOwnerID, &folder.ID, "a.txt", 10)
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "DELETE", "http://s3.example.internal/backup-nas")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusConflict {
		t.Fatalf("non-empty delete status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	xml.Unmarshal(rec.Body.Bytes(), &xerr)
	if xerr.Code != "BucketNotEmpty" {
		t.Errorf("Code = %q, want BucketNotEmpty", xerr.Code)
	}
}

func TestHandleDeleteBucketSucceedsWhenEmpty(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)
	folder := mustHandlerFolder(t, env.files, testOwnerID, nil, "归档")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "media-archive", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "DELETE", "http://s3.example.internal/media-archive")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	items, err := env.s3.ListBuckets(context.Background(), testOwnerID)
	if err != nil {
		t.Fatalf("ListBuckets: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("items = %+v, want empty after delete", items)
	}
}

func TestHandleGetBucketListObjectsV2WithPrefixAndDelimiter(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	mustHandlerFile(t, env.files, testOwnerID, &root.ID, "root.txt", 5)
	sub := mustHandlerFolder(t, env.files, testOwnerID, &root.ID, "2026")
	mustHandlerFile(t, env.files, testOwnerID, &sub.ID, "a.txt", 10)
	mustHandlerFile(t, env.files, testOwnerID, &sub.ID, "b.txt", 20)

	r := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas?list-type=2&delimiter=/")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp listBucketResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v; body=%s", err, rec.Body.String())
	}
	if len(resp.Contents) != 1 || resp.Contents[0].Key != "root.txt" {
		t.Errorf("Contents = %+v, want just root.txt", resp.Contents)
	}
	if len(resp.CommonPrefixes) != 1 || resp.CommonPrefixes[0].Prefix != "2026/" {
		t.Errorf("CommonPrefixes = %+v, want just 2026/", resp.CommonPrefixes)
	}

	// 不带 delimiter:递归拿到全部三个对象,没有 CommonPrefixes。
	r2 := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas?list-type=2")
	rec2 := httptest.NewRecorder()
	env.handler.ServeHTTP(rec2, r2)
	var resp2 listBucketResult
	xml.Unmarshal(rec2.Body.Bytes(), &resp2)
	if len(resp2.Contents) != 3 {
		t.Errorf("recursive Contents = %+v, want 3 entries", resp2.Contents)
	}
	if len(resp2.CommonPrefixes) != 0 {
		t.Errorf("recursive CommonPrefixes = %+v, want none", resp2.CommonPrefixes)
	}
}

func TestHandleGetBucketLocation(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)
	folder := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas?location")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp locationConstraint
	xml.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Value != "" {
		t.Errorf("Value = %q, want empty region", resp.Value)
	}
}

func TestHandleGetBucketVersioningReturnsUnsetConfiguration(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)
	folder := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas?versioning")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestHandleGetBucketAclReturnsNotImplemented(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)
	folder := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas?acl")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	xml.Unmarshal(rec.Body.Bytes(), &xerr)
	if xerr.Code != "NotImplemented" {
		t.Errorf("Code = %q, want NotImplemented", xerr.Code)
	}
}

// docs/slices/26-s3-object-read-write.md 实现了对象级 PUT/GET/HEAD/DELETE,
// 切片 25 时期"对象路径统一 NotImplemented"的旧断言不再成立(见 objects_test.go
// 里针对这几个端点的真实行为测试)。分段上传(切片 39,docs/slices/
// 39-s3-multipart-upload.md)起 POST .../{key}?uploads 不再落到
// handleUnsupported——真实行为测试见 multipart_test.go;这里只保留一个
// "确实注册了 POST 路由、不是 501"的最小断言,和 handleGetBucket 等其它
// 桶级端点测试放在同一个文件延续既有分组。
func TestHandleInitiateMultipartUploadReturnsUploadID(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env, testOwnerID)
	folder := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedRequest(t, accessKeyID, secret, handlerTestEpoch, "POST", "http://s3.example.internal/backup-nas/some/object/key.txt?uploads")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp initiateMultipartUploadResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v; body=%s", err, rec.Body.String())
	}
	if resp.Bucket != "backup-nas" || resp.Key != "some/object/key.txt" || resp.UploadID == "" {
		t.Fatalf("resp = %+v, want bucket/key echoed and a non-empty UploadId", resp)
	}
	if _, err := uuid.Parse(resp.UploadID); err != nil {
		t.Errorf("UploadId = %q is not a valid UUID: %v", resp.UploadID, err)
	}
}

func TestHandlerRejectsBadSignatureWithXMLEnvelope(t *testing.T) {
	env := newTestHandlerEnv(t, handlerTestEpoch)
	r := httptest.NewRequest("GET", "http://s3.example.internal/", nil)
	r.Header.Set("Authorization", "invalid")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	if err := xml.Unmarshal(rec.Body.Bytes(), &xerr); err != nil {
		t.Fatalf("unmarshal: %v; body=%s", err, rec.Body.String())
	}
	if xerr.Code != CodeSignatureDoesNotMatch {
		t.Errorf("Code = %q, want %s", xerr.Code, CodeSignatureDoesNotMatch)
	}
}
