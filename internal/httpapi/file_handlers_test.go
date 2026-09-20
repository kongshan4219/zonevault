package httpapi

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/auth"
	"zonevault/internal/devices"
	"zonevault/internal/files"
	"zonevault/internal/messages"
	"zonevault/internal/migrate"
	"zonevault/internal/s3"
	"zonevault/internal/s3sync"
	"zonevault/internal/storage"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// setupUploadTasksTable 和 device_handlers_test.go 的 setupDevicesTable 是
// 同一个思路:用真实的 0006_upload_tasks.up.sql 建出本包共用的
// zvtest_<pid>_upload_tasks 表。
func setupUploadTasksTable(t *testing.T, prefix string) {
	t.Helper()
	db := testDB(t)
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == "upload_tasks" {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", "upload_tasks")
	}
	ddl := strings.ReplaceAll(m.SQL, "`upload_tasks`", "`"+prefix+"upload_tasks`")
	if !strings.Contains(ddl, "`"+prefix+"upload_tasks`") {
		t.Fatalf("could not point the upload_tasks migration at %supload_tasks", prefix)
	}
	if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
		t.Fatalf("apply upload_tasks migration against %supload_tasks: %v", prefix, err)
	}

	// docs/slices/10-zone-write.md §3.4 加了 target_file_id,docs/slices/
	// 16-defer-file-commit.md §5.2 又把它删掉了——依次重放这两条独立 ALTER
	// 迁移,保证这个包的 fixture 表形状和正式表(0006→0010→0012)完全一致。
	for _, migrationName := range []string{"upload_tasks_add_target_file_id", "upload_tasks_drop_target_file_id", "upload_tasks_add_overwrite"} {
		var alter migrate.Migration
		var alterFound bool
		for _, cand := range source {
			if cand.Name == migrationName {
				alter, alterFound = cand, true
				break
			}
		}
		if !alterFound {
			t.Fatalf("embedded migration %q not found", migrationName)
		}
		alterDDL := strings.ReplaceAll(alter.SQL, "`upload_tasks`", "`"+prefix+"upload_tasks`")
		if _, err := db.ExecContext(testCtx(t), alterDDL); err != nil {
			t.Fatalf("apply %s migration against %supload_tasks: %v", migrationName, prefix, err)
		}
	}
	applyPrefixedMigration(t, db, prefix, "upload_tasks_ids_to_uuid", "upload_tasks")
}

// applyPrefixedMigration 是 setupUploadTasksTable/setupDevicesTable 那套
// "找到嵌入迁移、按前缀改写表名、原样执行"手法的通用版本,供本文件后面几个
// 只用一次的表(files/zone_contents/zone_content_segments)复用,不用各写
// 一份一模一样的样板。
func applyPrefixedMigration(t *testing.T, db *sql.DB, prefix, migrationName, tableName string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == migrationName {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", migrationName)
	}
	ddl := strings.ReplaceAll(stripBackfill(m.SQL), "`"+tableName+"`", "`"+prefix+tableName+"`")
	if !strings.Contains(ddl, "`"+prefix+tableName+"`") {
		t.Fatalf("could not point the %s migration at %s%s", migrationName, prefix, tableName)
	}
	// CHECK 约束的名字是整个 schema 级别唯一的,不是表级别的(和
	// auth_handlers_test.go 对 chk_users_state 的处理是同一个原因),这里
	// 用正则统一处理这个表定义/后续 ALTER 里出现的全部 chk_* 约束名,不用
	// 每个调用点各列一遍具体名字——不锚定在 "CONSTRAINT " 关键字之后,因为
	// DROP CHECK 语法(docs/slices/16-defer-file-commit.md 的 0011 迁移)
	// 引用约束名时不带这个关键字。
	ddl = checkConstraintNamePattern.ReplaceAllString(ddl, "`"+prefix+"$1`")
	if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
		t.Fatalf("apply %s migration against %s%s: %v", migrationName, prefix, tableName, err)
	}
}

var checkConstraintNamePattern = regexp.MustCompile("`(chk_[a-zA-Z0-9_]+)`")

// setupFilesTable 依次重放 files 表真实经历过的三次迁移(0009 建表 → 0011
// 删 status 列(docs/slices/16-defer-file-commit.md §5.2)→ 0013 加
// deleted_at/active_name(docs/slices/23-recycle-bin.md §4)),保证这个包的
// fixture 表形状和正式表完全一致。
func setupFilesTable(t *testing.T, prefix string) {
	t.Helper()
	db := testDB(t)
	applyPrefixedMigration(t, db, prefix, "files", "files")
	applyPrefixedMigration(t, db, prefix, "files_drop_status", "files")
	// docs/slices/23-recycle-bin.md §5:0013 加 deleted_at/active_name(第一版
	// 软删除设计),0015 又把这两列撤掉换成回收站第二版设计(独立的
	// trashed_files 表,见 setupTrashedFilesTable)。两条都按前缀重放一遍,
	// 保证 fixture 表经历和正式表完全一样的 DDL 序列。
	applyPrefixedMigration(t, db, prefix, "files_add_deleted_at", "files")
	applyPrefixedMigration(t, db, prefix, "files_drop_soft_delete", "files")
	applyPrefixedMigration(t, db, prefix, "files_add_is_public", "files")
	applyPrefixedMigration(t, db, prefix, "files_ids_to_uuid", "files")
	if _, err := db.ExecContext(testCtx(t), "ALTER TABLE `"+prefix+"files` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %sfiles: %v", prefix, err)
	}
	setupFileSharesTable(t, prefix)
}

// setupFileSharesTable 建好一张专属的 file_shares 表(docs/slices/
// 33-file-share-links.md §5),同时重放 0035 对 files 表的收尾改动(迁移
// 存量 is_public 数据 + 删列)。这条迁移同时触达 files/file_shares 两张表,
// applyPrefixedMigration 只按一个表名做替换不够用,单写一份,和
// setupFilesTable 里其它步骤一样只调用一次(newS3TestServer 复用
// setupFilesTable,连带复用这一步,不用各自重复建)。
func setupFileSharesTable(t *testing.T, prefix string) {
	t.Helper()
	db := testDB(t)
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == "files_share_links" {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", "files_share_links")
	}
	ddl := strings.ReplaceAll(m.SQL, "`files`", "`"+prefix+"files`")
	ddl = strings.ReplaceAll(ddl, "`file_shares`", "`"+prefix+"file_shares`")
	if !strings.Contains(ddl, "`"+prefix+"file_shares`") {
		t.Fatalf("could not point the files_share_links migration at %sfile_shares", prefix)
	}
	if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
		t.Fatalf("apply files_share_links migration against %sfile_shares: %v", prefix, err)
	}
}

// setupTrashedFilesTable 建好一张专属的 trashed_files 表(docs/slices/
// 23-recycle-bin.md §5 第二版设计)。
func setupTrashedFilesTable(t *testing.T, prefix string) {
	t.Helper()
	db := testDB(t)
	applyPrefixedMigration(t, db, prefix, "trashed_files", "trashed_files")
	applyPrefixedMigration(t, db, prefix, "trashed_files_ids_to_uuid", "trashed_files")
}

func setupZoneContentsTables(t *testing.T, prefix string) {
	t.Helper()
	db := testDB(t)
	applyPrefixedMigration(t, db, prefix, "zone_contents", "zone_contents")
	applyPrefixedMigration(t, db, prefix, "zone_content_segments", "zone_content_segments")
	applyPrefixedMigration(t, db, prefix, "zone_contents_add_md5", "zone_contents")
	applyPrefixedMigration(t, db, prefix, "zone_contents_ids_to_uuid", "zone_contents")
	if _, err := db.ExecContext(testCtx(t), "ALTER TABLE `"+prefix+"zone_contents` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %szone_contents: %v", prefix, err)
	}
	applyPrefixedMigration(t, db, prefix, "zone_content_segments_ids_to_uuid", "zone_content_segments")
}

const testDeviceZoneSizeBytes = 524288 * 512 // chunk_sectors(524288) × 512,和 chunkSectors 字段保持一致

// newRegisterableDevice 复用 device_handlers_test.go 已经定义的
// fakeDevice/writeFakeDevice/writeMountsFile(同一个包,不用再抄一份——
// 只有 newRegisterableSDAScanner 那样"恰好一个 zone"的形状不够本文件的
// allocator/去重测试用,所以单写这一个变体,可以指定 zone 数量)。搭一个
// 最小可用的合成 HM-SMR 设备:host-managed、有 wwid、挂载在一个带 seq/
// 目录(内含若干空 zone 文件)的路径上,CheckDeviceStatus 应当判定为 ok。
// diskTempDir 建一个真实磁盘上的临时目录,不用默认的 t.TempDir()——zonewrite
// 包的写入路径用 O_DIRECT(见 internal/zonewrite/alloc.go writeOneSegment 的
// 注释),而 t.TempDir() 默认落在系统 TMPDIR(通常是 /tmp,很多环境下挂载成
// tmpfs),tmpfs 不支持 O_DIRECT。用当前包目录保证落在仓库所在的真实文件
// 系统上。
func diskTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(".", "zvtest-mount-*")
	if err != nil {
		t.Fatalf("mkdir disk-backed temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newRegisterableDevice(t *testing.T, nrSeqZones int) (scanner *storage.Scanner, deviceID, devicePath, mountPoint string) {
	t.Helper()
	root := t.TempDir()
	writeFakeDevice(t, root, fakeDevice{
		name: "sda", zoned: "host-managed", size: "27344764928",
		model: "TEST-HMSMR", vendor: "ATA", serial: "TESTSERIAL",
		deviceWWID:   "naa.testdeviceid0001",
		nrZones:      strconv.Itoa(nrSeqZones),
		chunkSectors: "524288", maxOpenZones: "128", logicalBlock: "4096",
	})
	mountPoint = diskTempDir(t)
	seqDir := filepath.Join(mountPoint, "seq")
	if err := os.MkdirAll(seqDir, 0o755); err != nil {
		t.Fatalf("mkdir seq: %v", err)
	}
	for i := 0; i < nrSeqZones; i++ {
		if err := os.WriteFile(filepath.Join(seqDir, strconv.Itoa(i)), nil, 0o644); err != nil {
			t.Fatalf("write seq/%d: %v", i, err)
		}
	}
	mountsPath := writeMountsFile(t, "/dev/sda "+mountPoint+" zonefs rw 0 0\n")
	return &storage.Scanner{SysBlockRoot: root, ProcMountsPath: mountsPath}, "naa.testdeviceid0001", "/dev/sda", mountPoint
}

func insertRegisteredDevice(t *testing.T, db *sql.DB, prefix, deviceID, devicePath string, now time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%sdevices` (id, device_id, device_path, capacity_bytes, zone_size_bytes, nr_zones, max_open_zones, logical_block_size, registered_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)", prefix),
		id[:], deviceID, devicePath, uint64(27344764928), uint64(testDeviceZoneSizeBytes), uint32(4), uint32(128), uint32(4096), now)
	if err != nil {
		t.Fatalf("insert registered device: %v", err)
	}
	return id
}

// drainQueue 反复调用 ConsumeOne 直到队列空了,供测试在断言 committed 状态/
// 真实下载内容之前把异步消费流程跑完(切片 10 决策 8:消费本来就是异步的,
// 测试需要显式推进它,不像 HTTP 请求那样能立刻看到最终状态)。
func drainQueue(t *testing.T, s *Server) {
	t.Helper()
	ctx := testCtx(t)
	for i := 0; i < 100; i++ {
		processed, err := s.ZoneWrite.ConsumeOne(ctx)
		if err != nil {
			t.Fatalf("ConsumeOne: %v", err)
		}
		if !processed {
			return
		}
	}
	t.Fatalf("drainQueue: 队列在 100 轮之后仍未清空,可能死循环")
}

// newFileTestServer 和 newTestServer 一样起一个只连会话表的 Server,额外挂上
// 一个指向本包共用 files 表的 files.Service(docs/slices/
// 10-zone-write.md §3.1:节点表,不再是纯内存)、一个指向 upload_tasks 表 +
// 独立临时目录的 uploadcache.Service(docs/slices/09-upload-cache.md),以及
// 一个绑定合成 HM-SMR 设备的 zonewrite.Service——这个合成设备预先登记好、
// 判定为 status=ok,满足决策 2"唯一可写设备"的前提,消费流程需要显式调用
// drainQueue 才会真的跑(异步,决策 8)。
func newFileTestServer(t *testing.T, db *sql.DB, prefix string, now time.Time) *Server {
	t.Helper()
	// 表统一在 createHTTPAPITables 里建,整包只建一次;这里只做接线。
	s := newTestServer(db, prefix, now)
	s.Files = &files.Service{DB: db, FilesTable: prefix + "files", TrashTable: prefix + "trashed_files", SharesTable: prefix + "file_shares", Now: func() time.Time { return now }}
	s.UploadCache = &uploadcache.Service{
		Dir:        t.TempDir(),
		MaxBytes:   1 << 30,
		DB:         db,
		TasksTable: prefix + "upload_tasks",
		Now:        func() time.Time { return now },
	}

	scanner, deviceID, devicePath, _ := newRegisterableDevice(t, 4)
	insertRegisteredDevice(t, db, prefix, deviceID, devicePath, now)

	// 这个合成设备只有指向它那棵合成 sysfs/mounts 树的 scanner 才能探测成
	// status=ok,所以 s.Devices 和 ZoneWrite.Devices 必须是同一个实例,不能
	// 有一个留空默认成真实的 /sys/class/block。和 cmd/zonevaultd 的接线一致。
	s.Devices = &devices.Service{DB: db, DevicesTable: prefix + "devices", Storage: scanner, Now: func() time.Time { return now }}
	s.ZoneWrite = &zonewrite.Service{
		DB:                       db,
		UploadTasksTable:         prefix + "upload_tasks",
		ZoneContentsTable:        prefix + "zone_contents",
		ZoneContentSegmentsTable: prefix + "zone_content_segments",
		UploadCache:              s.UploadCache,
		Files:                    s.Files,
		Devices:                  s.Devices,
		Now:                      func() time.Time { return now },
	}
	return s
}

func sha256Hex(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// buildMultipartUpload 组出 §4.2 要求的字段顺序:sha256、parentId 必须排在
// file 之前。declaredSHA256 单独作为参数是为了方便构造校验失败的用例
// (故意传一个和内容对不上的值)。
func buildMultipartUpload(t *testing.T, declaredSHA256, parentID, fileName, fileContent string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.WriteField("sha256", declaredSHA256); err != nil {
		t.Fatalf("write sha256 field: %v", err)
	}
	if parentID != "" {
		if err := w.WriteField("parentId", parentID); err != nil {
			t.Fatalf("write parentId field: %v", err)
		}
	}
	part, err := w.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write([]byte(fileContent)); err != nil {
		t.Fatalf("write file content: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return &buf, w.FormDataContentType()
}

func doMultipartUpload(t *testing.T, s *Server, cookie *http.Cookie, parentID string, fileName, fileContent string) *httptest.ResponseRecorder {
	t.Helper()
	return doMultipartUploadWithSHA256(t, s, cookie, sha256Hex(fileContent), parentID, fileName, fileContent)
}

func doMultipartUploadWithSHA256(t *testing.T, s *Server, cookie *http.Cookie, declaredSHA256, parentID, fileName, fileContent string) *httptest.ResponseRecorder {
	t.Helper()
	buf, contentType := buildMultipartUpload(t, declaredSHA256, parentID, fileName, fileContent)
	req := httptest.NewRequest("POST", "/api/v1/files/upload", buf)
	req.Header.Set("Content-Type", contentType)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	s.handleUploadFile(rec, req)
	return rec
}

func decodeFileNode(t *testing.T, rec *httptest.ResponseRecorder) fileNodeResponse {
	t.Helper()
	var n fileNodeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &n); err != nil {
		t.Fatalf("decode file node: %v, body = %s", err, rec.Body.String())
	}
	return n
}

func decodeListFiles(t *testing.T, rec *httptest.ResponseRecorder) listFilesResponse {
	t.Helper()
	var l listFilesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil {
		t.Fatalf("decode list response: %v, body = %s", err, rec.Body.String())
	}
	return l
}

func decodeGlobalSearch(t *testing.T, rec *httptest.ResponseRecorder) globalSearchResponse {
	t.Helper()
	var g globalSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &g); err != nil {
		t.Fatalf("decode global search response: %v, body = %s", err, rec.Body.String())
	}
	return g
}

func decodeListTrash(t *testing.T, rec *httptest.ResponseRecorder) listTrashResponse {
	t.Helper()
	var l listTrashResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil {
		t.Fatalf("decode trash list response: %v, body = %s", err, rec.Body.String())
	}
	return l
}

// decodeUploadAccepted 解析上传接口 202 成功响应(docs/slices/
// 16-defer-file-commit.md §4):这一刻还没有真正的节点,响应体只是请求参数
// 的回显。
func decodeUploadAccepted(t *testing.T, rec *httptest.ResponseRecorder) uploadAcceptedResponse {
	t.Helper()
	var a uploadAcceptedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatalf("decode upload accepted response: %v, body = %s", err, rec.Body.String())
	}
	return a
}

// mustFindFileByName 在当前用户的根目录列表里按名字找一个节点,供
// drainQueue 之后取回 worker 真正创建出的文件行(上传响应不再带 id,见
// decodeUploadAccepted)。
func mustFindFileByName(t *testing.T, s *Server, cookie *http.Cookie, name string) fileNodeResponse {
	t.Helper()
	rec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	list := decodeListFiles(t, rec)
	for _, it := range list.Items {
		if it.Name == name {
			return it
		}
	}
	t.Fatalf("no item named %q found in list: %+v", name, list.Items)
	return fileNodeResponse{}
}

func uploadTaskCount(t *testing.T, s *Server, prefix string) int {
	t.Helper()
	var n int
	if err := s.UploadCache.DB.QueryRowContext(testCtx(t), fmt.Sprintf("SELECT COUNT(*) FROM `%supload_tasks`", prefix)).Scan(&n); err != nil {
		t.Fatalf("count upload_tasks: %v", err)
	}
	return n
}

func TestFileEndpointsRejectMissingSession(t *testing.T) {
	db, prefix := newFixture(t)
	s := newFileTestServer(t, db, prefix, epoch)

	cases := []struct {
		method, path string
		handler      http.HandlerFunc
	}{
		{"GET", "/api/v1/files", s.handleListFiles},
		{"POST", "/api/v1/files/folders", s.handleCreateFolder},
		{"POST", "/api/v1/files/upload/commit", s.handleUploadCommit},
		{"GET", "/api/v1/files/1/content", s.handleDownloadFile},
		{"POST", "/api/v1/files/1/move", s.handleMoveFile},
		{"DELETE", "/api/v1/files/1", s.handleDeleteFile},
	}
	for _, c := range cases {
		rec := doAdminRequest(t, s, c.handler, c.method, c.path, nil, "", "1")
		if rec.Code != 401 {
			t.Errorf("%s %s: status = %d, want 401", c.method, c.path, rec.Code)
		}
		if env := decodeError(t, rec); env.Error.Code != auth.CodeNotAuthenticated {
			t.Errorf("%s %s: code = %s, want %s", c.method, c.path, env.Error.Code, auth.CodeNotAuthenticated)
		}
	}

	if rec := doMultipartUpload(t, s, nil, "", "a.txt", "hi"); rec.Code != 401 {
		t.Errorf("upload without session: status = %d, want 401", rec.Code)
	}
}

func TestListFilesStartsEmptyAtRoot(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	list := decodeListFiles(t, rec)
	if list.Folder != nil || len(list.Items) != 0 {
		t.Fatalf("list = %+v, want empty root", list)
	}
}

func TestCreateFolderThenListItAtRoot(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie,
		`{"parentId":null,"name":"项目文档"}`, "")
	if rec.Code != 201 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	created := decodeFileNode(t, rec)
	if created.Type != "folder" || created.Name != "项目文档" {
		t.Fatalf("created = %+v", created)
	}

	listRec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	list := decodeListFiles(t, listRec)
	if len(list.Items) != 1 || list.Items[0].ID != created.ID {
		t.Fatalf("items = %+v, want just the created folder", list.Items)
	}
}

// TestListFilesPaginationQueryParams 覆盖 docs/slices/20-file-list-pagination.md
// §4:不传 page/pageSize 时行为和现状完全一致(total 等于 items.length);
// 显式传 pageSize 才会真正分页,page 支持翻页,超出末页返回空切片但
// total 仍然是目录总数。
func TestListFilesPaginationQueryParams(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	for i := 0; i < 5; i++ {
		rec := doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie,
			fmt.Sprintf(`{"name":"文件夹-%02d"}`, i), "")
		if rec.Code != 201 {
			t.Fatalf("create folder %d: status = %d, body = %s", i, rec.Code, rec.Body.String())
		}
	}

	unpaged := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", ""))
	if len(unpaged.Items) != 5 || unpaged.Total != 5 {
		t.Fatalf("unpaged = %+v, want 5 items / total 5", unpaged)
	}

	page1 := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?pageSize=2", cookie, "", ""))
	if len(page1.Items) != 2 || page1.Total != 5 || page1.Items[0].Name != "文件夹-00" || page1.Items[1].Name != "文件夹-01" {
		t.Fatalf("page1 = %+v, want [文件夹-00 文件夹-01] / total 5", page1)
	}

	page3 := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?pageSize=2&page=3", cookie, "", ""))
	if len(page3.Items) != 1 || page3.Total != 5 || page3.Items[0].Name != "文件夹-04" {
		t.Fatalf("page3 = %+v, want [文件夹-04] / total 5", page3)
	}

	page4 := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?pageSize=2&page=4", cookie, "", ""))
	if len(page4.Items) != 0 || page4.Total != 5 {
		t.Fatalf("page4(超出末页) = %+v, want [] / total 5", page4)
	}
}

// TestListFilesSearchTypeSortQueryParams 覆盖 docs/slices/
// 42-file-list-search-sort-filter.md §4:search/type/sortBy/sortDir 四个
// 新增查询参数,以及它们和既有分页参数的组合。
func TestListFilesSearchTypeSortQueryParams(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	ownerID := idOf(t, db, prefix, "member")

	mustCreate := func(name string, size int64) {
		t.Helper()
		if _, ferr := s.Files.CreateFile(context.Background(), ownerID, nil, name, size, uuid.New()); ferr != nil {
			t.Fatalf("CreateFile(%q): %v", name, ferr)
		}
	}
	mustCreate("log-a.txt", 300)
	mustCreate("log-b.txt", 100)
	mustCreate("other.txt", 999)
	if rec := doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"log-folder"}`, ""); rec.Code != 201 {
		t.Fatalf("create folder: status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// search 按名称子串匹配,大小写不敏感,且和 type 组合是"与"关系。
	searched := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?search=LOG&type=file", cookie, "", ""))
	if searched.Total != 2 {
		t.Fatalf("search=LOG&type=file 结果 = %+v, want total 2(log-a.txt/log-b.txt,不含 log-folder/other.txt)", searched)
	}

	// sortBy=size&sortDir=desc:过滤后按大小从大到小。
	sorted := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?search=log&type=file&sortBy=size&sortDir=desc", cookie, "", ""))
	if len(sorted.Items) != 2 || sorted.Items[0].Name != "log-a.txt" || sorted.Items[1].Name != "log-b.txt" {
		t.Fatalf("sorted = %+v, want [log-a.txt log-b.txt](按大小从大到小)", sorted)
	}

	// 不认识的 type 值当作不筛选处理,不报 400。
	unknownType := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?type=不认识的类型", cookie, "", "")
	if unknownType.Code != 200 {
		t.Fatalf("type=非法值: status = %d, body = %s, want 200(不报错、当不筛选处理)", unknownType.Code, unknownType.Body.String())
	}
	if list := decodeListFiles(t, unknownType); list.Total != 4 {
		t.Fatalf("type=非法值 list = %+v, want total 4(不筛选)", list)
	}

	// 没有命中:200 + 空 items + total 0,不是错误。
	noMatch := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?search=不存在的关键字xyz", cookie, "", ""))
	if noMatch.Total != 0 || len(noMatch.Items) != 0 {
		t.Fatalf("noMatch = %+v, want 空结果", noMatch)
	}

	// 和分页组合:分页基于过滤+排序后的结果集。
	page1 := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?search=log&type=file&sortBy=size&sortDir=desc&pageSize=1&page=1", cookie, "", ""))
	if page1.Total != 2 || len(page1.Items) != 1 || page1.Items[0].Name != "log-a.txt" {
		t.Fatalf("page1 = %+v, want [log-a.txt]/2", page1)
	}
	page2 := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?search=log&type=file&sortBy=size&sortDir=desc&pageSize=1&page=2", cookie, "", ""))
	if page2.Total != 2 || len(page2.Items) != 1 || page2.Items[0].Name != "log-b.txt" {
		t.Fatalf("page2 = %+v, want [log-b.txt]/2", page2)
	}
}

// docs/slices/43-global-file-search.md §4:GET /api/v1/files/search。
func TestSearchFilesQueryParam(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	insertUser(t, db, prefix, "other", "correct horse too")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	otherCookie := loginAndGetCookie(t, s, "other", "correct horse too")
	ownerID := idOf(t, db, prefix, "member")
	otherOwnerID := idOf(t, db, prefix, "other")

	proj, ferr := s.Files.CreateFolder(context.Background(), ownerID, nil, "项目文档")
	if ferr != nil {
		t.Fatalf("CreateFolder: %v", ferr)
	}
	if _, ferr := s.Files.CreateFile(context.Background(), ownerID, &proj.ID, "架构图.png", 10, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	if _, ferr := s.Files.CreateFile(context.Background(), ownerID, nil, "站点图标.svg", 1, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	if _, ferr := s.Files.CreateFile(context.Background(), otherOwnerID, nil, "图标备份.svg", 1, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}

	// 跨目录命中、按名称子串大小写不敏感匹配,且不含另一个用户的同名文件。
	result := decodeGlobalSearch(t, doAdminRequest(t, s, s.handleSearchFiles, "GET", "/api/v1/files/search?q=图", cookie, "", ""))
	if result.Total != 2 {
		t.Fatalf("result = %+v, want total 2(架构图.png + 站点图标.svg,不含另一个用户的图标备份.svg)", result)
	}
	byName := map[string]globalSearchResultResponse{}
	for _, it := range result.Items {
		byName[it.Name] = it
	}
	if got := byName["架构图.png"].Path; got != "/项目文档" {
		t.Errorf("架构图.png 的 path = %q, want /项目文档", got)
	}
	if got := byName["站点图标.svg"].Path; got != "/" {
		t.Errorf("站点图标.svg 的 path = %q, want /", got)
	}

	// q 省略/为空:200 + 空结果,不是 400。
	empty := doAdminRequest(t, s, s.handleSearchFiles, "GET", "/api/v1/files/search", cookie, "", "")
	if empty.Code != 200 {
		t.Fatalf("缺省 q: status = %d, body = %s, want 200", empty.Code, empty.Body.String())
	}
	if r := decodeGlobalSearch(t, empty); r.Total != 0 || len(r.Items) != 0 {
		t.Fatalf("缺省 q 结果 = %+v, want 空结果", r)
	}

	// 没有命中:200 + 空结果,不是错误。
	noMatch := decodeGlobalSearch(t, doAdminRequest(t, s, s.handleSearchFiles, "GET", "/api/v1/files/search?q=不存在的关键字xyz", cookie, "", ""))
	if noMatch.Total != 0 || len(noMatch.Items) != 0 {
		t.Fatalf("noMatch = %+v, want 空结果", noMatch)
	}

	// 未登录:401。
	noAuth := doAdminRequest(t, s, s.handleSearchFiles, "GET", "/api/v1/files/search?q=图", nil, "", "")
	if noAuth.Code != http.StatusUnauthorized {
		t.Fatalf("未登录: status = %d, want 401", noAuth.Code)
	}

	// 另一个用户搜同一个关键字,只看到自己的文件。
	otherResult := decodeGlobalSearch(t, doAdminRequest(t, s, s.handleSearchFiles, "GET", "/api/v1/files/search?q=图", otherCookie, "", ""))
	if otherResult.Total != 1 || len(otherResult.Items) != 1 || otherResult.Items[0].Name != "图标备份.svg" {
		t.Fatalf("otherResult = %+v, want 只命中 图标备份.svg", otherResult)
	}
}

// docs/slices/44-storage-stats-and-trash-retention.md §4:GET /api/v1/files/stats。
func TestUserStatsQueryParam(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	insertUser(t, db, prefix, "other", "correct horse too")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	ownerID := idOf(t, db, prefix, "member")
	otherOwnerID := idOf(t, db, prefix, "other")

	if _, ferr := s.Files.CreateFolder(context.Background(), ownerID, nil, "文件夹"); ferr != nil {
		t.Fatalf("CreateFolder: %v", ferr)
	}
	if _, ferr := s.Files.CreateFile(context.Background(), ownerID, nil, "文件一.pdf", 100, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	if _, ferr := s.Files.CreateFile(context.Background(), ownerID, nil, "文件二.pdf", 40, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	if _, ferr := s.Files.CreateFile(context.Background(), otherOwnerID, nil, "别人的文件.pdf", 999, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	trashed, ferr := s.Files.CreateFile(context.Background(), ownerID, nil, "待删除.txt", 500, uuid.New())
	if ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	if ferr := s.Files.Delete(context.Background(), ownerID, trashed.ID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	rec := decodeUserStats(t, doAdminRequest(t, s, s.handleUserStats, "GET", "/api/v1/files/stats", cookie, "", ""))
	if rec.UsedBytes != 140 {
		t.Fatalf("usedBytes = %d, want 140 (100+40,不含文件夹/回收站/别人的文件)", rec.UsedBytes)
	}

	noAuth := doAdminRequest(t, s, s.handleUserStats, "GET", "/api/v1/files/stats", nil, "", "")
	if noAuth.Code != http.StatusUnauthorized {
		t.Fatalf("未登录: status = %d, want 401", noAuth.Code)
	}
}

func decodeUserStats(t *testing.T, rec *httptest.ResponseRecorder) userStatsResponse {
	t.Helper()
	var u userStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &u); err != nil {
		t.Fatalf("decode user stats response: %v, body = %s", err, rec.Body.String())
	}
	return u
}

func TestCreateFolderRejectsDuplicateName(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"备份"}`, "")
	rec := doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"备份"}`, "")
	if rec.Code != 409 {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != files.CodeDuplicateName {
		t.Errorf("code = %s, want %s", env.Error.Code, files.CodeDuplicateName)
	}
}

// TestUploadFileRecordsRealByteCount 覆盖 docs/slices/16-defer-file-commit.md
// §4:上传响应立刻返回(202,只回显请求参数),文件节点在 worker 真正写完
// zone 之前完全不可见——drainQueue 之前列表是空的,drain 之后才能按名字找到
// 正确的节点。
func TestUploadFileRecordsRealByteCount(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := strings.Repeat("x", 1234)
	rec := doMultipartUpload(t, s, cookie, "", "部署手册.pdf", content)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	accepted := decodeUploadAccepted(t, rec)
	if accepted.Name != "部署手册.pdf" || accepted.SizeBytes != int64(len(content)) || accepted.ParentID != nil {
		t.Fatalf("accepted = %+v, want name=部署手册.pdf sizeBytes=%d parentId=nil", accepted, len(content))
	}
	if got := uploadTaskCount(t, s, prefix); got != 1 {
		t.Errorf("upload_tasks rows = %d, want 1", got)
	}

	listRec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	if list := decodeListFiles(t, listRec); len(list.Items) != 0 {
		t.Errorf("items = %+v, want empty before the worker drains the queue", list.Items)
	}

	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "部署手册.pdf")
	if node.Type != "file" || node.SizeBytes != int64(len(content)) {
		t.Fatalf("node = %+v, want sizeBytes = %d", node, len(content))
	}
}

func TestUploadFileRejectsMissingFileField(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("sha256", sha256Hex(""))
	_ = w.WriteField("parentId", "")
	_ = w.Close()
	req := httptest.NewRequest("POST", "/api/v1/files/upload", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	s.handleUploadFile(rec, req)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
}

func TestUploadFileRejectsChecksumMismatch(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	wrongSHA := strings.Repeat("0", 64)
	rec := doMultipartUploadWithSHA256(t, s, cookie, wrongSHA, "", "假货.bin", "real content")
	if rec.Code != 422 {
		t.Fatalf("status = %d, want 422, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != uploadcache.CodeChecksumMismatch {
		t.Errorf("code = %s, want %s", env.Error.Code, uploadcache.CodeChecksumMismatch)
	}
	if got := uploadTaskCount(t, s, prefix); got != 0 {
		t.Errorf("upload_tasks rows = %d, want 0 after checksum mismatch", got)
	}
	listRec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	if list := decodeListFiles(t, listRec); len(list.Items) != 0 {
		t.Errorf("items = %+v, want no node created after checksum mismatch", list.Items)
	}
	entries, _ := readCacheDir(t, s)
	if len(entries) != 0 {
		t.Errorf("cache dir has %d leftover entries after checksum mismatch, want 0", len(entries))
	}
}

func TestUploadFileRejectsWhenCacheBusy(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	s.UploadCache.MaxBytes = 1 // 任何一次正常大小的 multipart 请求都会超出这个预算
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doMultipartUpload(t, s, cookie, "", "大文件.bin", "more than one byte")
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != uploadcache.CodeCacheBusy {
		t.Errorf("code = %s, want %s", env.Error.Code, uploadcache.CodeCacheBusy)
	}
}

func TestDownloadFileReturnsRealContent(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "这是真实的文件内容，不是占位文字。"
	doMultipartUpload(t, s, cookie, "", "架构图.png", content)
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "架构图.png")

	rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", cookie, "", node.ID.String())
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	disposition := rec.Header().Get("Content-Disposition")
	if !strings.Contains(disposition, "filename*=UTF-8''") {
		t.Errorf("Content-Disposition = %q, want a filename* segment", disposition)
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(content)) {
		t.Errorf("Content-Length = %q, want %d", got, len(content))
	}
	if rec.Body.String() != content {
		t.Errorf("download body = %q, want the real uploaded content %q", rec.Body.String(), content)
	}

	listRec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	list := decodeListFiles(t, listRec)
	if len(list.Items) != 1 || list.Items[0].Name != "架构图.png" {
		t.Fatalf("items = %+v, want the single file after draining the queue", list.Items)
	}
}

// TestDownloadFileInlinePreview 覆盖 docs/slices/35-file-preview.md §4.1：
// disposition=inline 只对命中预览白名单的扩展名生效，图片类用真实
// Content-Type，文本类统一 text/plain；不带这个参数时行为和现状完全一致。
func TestDownloadFileInlinePreview(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	doMultipartUpload(t, s, cookie, "", "架构图.png", "fake-png-bytes")
	doMultipartUpload(t, s, cookie, "", "readme.txt", "hello preview")
	drainQueue(t, s)
	png := mustFindFileByName(t, s, cookie, "架构图.png")
	txt := mustFindFileByName(t, s, cookie, "readme.txt")

	rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content?disposition=inline", cookie, "", png.ID.String())
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "image/png" {
		t.Errorf("Content-Type = %q, want image/png", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "inline;") {
		t.Errorf("Content-Disposition = %q, want inline for a previewable image", got)
	}

	rec = doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content?disposition=inline", cookie, "", txt.ID.String())
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/plain; charset=utf-8", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "inline;") {
		t.Errorf("Content-Disposition = %q, want inline for a previewable text file", got)
	}

	// 不带 disposition 参数，行为和现状完全一致（向后兼容）。
	rec = doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", cookie, "", png.ID.String())
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Errorf("Content-Type without disposition = %q, want application/octet-stream", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
		t.Errorf("Content-Disposition without disposition = %q, want attachment", got)
	}
}

// TestDownloadFileInlinePreviewRejectsUnwhitelistedTypes 是 §1.3/§4.1 的
// 关键安全断言：html/svg 和任何不在白名单里的扩展名，即使显式请求
// disposition=inline，后端也必须忽略这个请求、落回现状的
// attachment+octet-stream，不能把它们当成可执行内容 inline 返回——不依赖
// 前端白名单作为唯一防线。
func TestDownloadFileInlinePreviewRejectsUnwhitelistedTypes(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	names := []string{"page.html", "icon.svg", "archive.zip"}
	for _, name := range names {
		doMultipartUpload(t, s, cookie, "", name, "<script>alert(1)</script>")
	}
	drainQueue(t, s)

	for _, name := range names {
		node := mustFindFileByName(t, s, cookie, name)
		rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content?disposition=inline", cookie, "", node.ID.String())
		if rec.Code != 200 {
			t.Fatalf("%s: status = %d, body = %s", name, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Errorf("%s: Content-Type = %q, want application/octet-stream (inline request must be ignored)", name, got)
		}
		if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
			t.Errorf("%s: Content-Disposition = %q, want attachment (inline request must be ignored)", name, got)
		}
	}
}

// doRangeDownloadRequest 和 doAdminRequest 类似,但支持带任意请求头(Range/
// If-Range 等)——docs/slices/28-range-reads.md 的测试需要这个能力,
// doAdminRequest 本身不支持自定义头,不改动它的签名(避免影响其它调用方)。
func doRangeDownloadRequest(t *testing.T, s *Server, cookie *http.Cookie, fileID uuid.UUID, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/files/{id}/content", nil)
	req.AddCookie(cookie)
	req.SetPathValue("id", fileID.String())
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.handleDownloadFile(rec, req)
	return rec
}

func TestDownloadFileSupportsRange(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "0123456789abcdefghij"
	doMultipartUpload(t, s, cookie, "", "range.txt", content)
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "range.txt")

	rec := doRangeDownloadRequest(t, s, cookie, node.ID, map[string]string{"Range": "bytes=3-7"})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206, body = %s", rec.Code, rec.Body.String())
	}
	if want := fmt.Sprintf("bytes 3-7/%d", len(content)); rec.Header().Get("Content-Range") != want {
		t.Errorf("Content-Range = %q, want %q", rec.Header().Get("Content-Range"), want)
	}
	if rec.Body.String() != content[3:8] {
		t.Errorf("range body = %q, want %q", rec.Body.String(), content[3:8])
	}
	if rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Errorf("Accept-Ranges = %q, want %q", rec.Header().Get("Accept-Ranges"), "bytes")
	}
}

func TestDownloadFileRangeOutOfBoundsReturns416(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "short content"
	doMultipartUpload(t, s, cookie, "", "range.txt", content)
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "range.txt")

	rec := doRangeDownloadRequest(t, s, cookie, node.ID, map[string]string{"Range": "bytes=999999-"})
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("status = %d, want 416, body = %s", rec.Code, rec.Body.String())
	}
	if want := fmt.Sprintf("bytes */%d", len(content)); rec.Header().Get("Content-Range") != want {
		t.Errorf("Content-Range = %q, want %q", rec.Header().Get("Content-Range"), want)
	}
}

func TestDownloadFileSupportsMultiRange(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "0123456789abcdefghij"
	doMultipartUpload(t, s, cookie, "", "multirange.txt", content)
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "multirange.txt")

	rec := doRangeDownloadRequest(t, s, cookie, node.ID, map[string]string{"Range": "bytes=0-2,10-12"})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206, body = %s", rec.Code, rec.Body.String())
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.HasPrefix(ct, "multipart/byteranges; boundary=") {
		t.Fatalf("Content-Type = %q, want a multipart/byteranges boundary", ct)
	}
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "multipart/byteranges" {
		t.Fatalf("ParseMediaType(%q) = %q, %v", ct, mediaType, err)
	}
	mr := multipart.NewReader(rec.Body, params["boundary"])
	var parts []string
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("NextPart: %v", err)
		}
		data, err := io.ReadAll(part)
		if err != nil {
			t.Fatalf("read part: %v", err)
		}
		parts = append(parts, string(data))
	}
	if want := []string{content[0:3], content[10:13]}; !reflect.DeepEqual(parts, want) {
		t.Fatalf("multipart/byteranges parts = %q, want %q", parts, want)
	}
}

func TestDownloadFileWithoutRangeHeaderReturnsFullContent(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "no range header here"
	doMultipartUpload(t, s, cookie, "", "full.txt", content)
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "full.txt")

	rec := doRangeDownloadRequest(t, s, cookie, node.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (no Range header), body = %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != content {
		t.Errorf("body = %q, want full content %q", rec.Body.String(), content)
	}
}

// TestDownloadFileSendsETagMatchingContentMD5 覆盖 docs/slices/
// 52-web-download-etag.md §4.1：认证下载和 ?disposition=inline 预览都下发
// ETag,值是内容真实 md5 的强校验器(双引号包裹、不带 W/ 前缀),两个变体
// 共用同一个值(同文档 §1 决策 2)——和 S3 端点 serveObjectContent 取自
// 同一个 zone_contents.md5 列。
func TestDownloadFileSendsETagMatchingContentMD5(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "这是真实的文件内容，不是占位文字。"
	doMultipartUpload(t, s, cookie, "", "架构图.png", content)
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "架构图.png")

	sum := md5.Sum([]byte(content))
	want := `"` + hex.EncodeToString(sum[:]) + `"`

	rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", cookie, "", node.ID.String())
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("ETag"); got != want {
		t.Errorf("download ETag = %q, want %q (内容 md5 的强校验器)", got, want)
	}

	inlineRec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content?disposition=inline", cookie, "", node.ID.String())
	if inlineRec.Code != 200 {
		t.Fatalf("inline status = %d, body = %s", inlineRec.Code, inlineRec.Body.String())
	}
	if got := inlineRec.Header().Get("ETag"); got != want {
		t.Errorf("preview ETag = %q, want %q (预览和下载共用同一个值)", got, want)
	}
}

// TestDownloadFileConditionalRequestsUseETag 覆盖 §4.2/§4.3：补上 ETag 之后
// 实体标签条件头不再退化——切片 28 §9 实测过的"If-None-Match 永远拿不到
// 304、If-Match 恒 412"这两条必须反过来。
func TestDownloadFileConditionalRequestsUseETag(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "0123456789abcdefghij"
	doMultipartUpload(t, s, cookie, "", "etag.txt", content)
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "etag.txt")

	etag := doRangeDownloadRequest(t, s, cookie, node.ID, nil).Header().Get("ETag")
	if etag == "" {
		t.Fatalf("ETag 为空,后面的条件请求断言没有意义")
	}
	const other = `"00000000000000000000000000000000"`

	rec := doRangeDownloadRequest(t, s, cookie, node.ID, map[string]string{"If-None-Match": etag})
	if rec.Code != http.StatusNotModified {
		t.Errorf("If-None-Match 命中: status = %d, want 304", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("If-None-Match 命中: body = %q, want 空(304 不带响应体)", rec.Body.String())
	}

	rec = doRangeDownloadRequest(t, s, cookie, node.ID, map[string]string{"If-None-Match": other})
	if rec.Code != 200 || rec.Body.String() != content {
		t.Errorf("If-None-Match 未命中: status = %d, body = %q, want 200 + 完整内容", rec.Code, rec.Body.String())
	}

	rec = doRangeDownloadRequest(t, s, cookie, node.ID, map[string]string{"If-Match": etag})
	if rec.Code != 200 || rec.Body.String() != content {
		t.Errorf("If-Match 命中: status = %d, body = %q, want 200 + 完整内容", rec.Code, rec.Body.String())
	}

	rec = doRangeDownloadRequest(t, s, cookie, node.ID, map[string]string{"If-Match": other})
	if rec.Code != http.StatusPreconditionFailed {
		t.Errorf("If-Match 未命中: status = %d, want 412", rec.Code)
	}

	rec = doRangeDownloadRequest(t, s, cookie, node.ID, map[string]string{"If-Range": etag, "Range": "bytes=3-7"})
	if rec.Code != http.StatusPartialContent {
		t.Errorf("If-Range 命中: status = %d, want 206", rec.Code)
	}
	if rec.Body.String() != content[3:8] {
		t.Errorf("If-Range 命中: body = %q, want %q", rec.Body.String(), content[3:8])
	}

	rec = doRangeDownloadRequest(t, s, cookie, node.ID, map[string]string{"If-Range": other, "Range": "bytes=3-7"})
	if rec.Code != 200 || rec.Body.String() != content {
		t.Errorf("If-Range 未命中: status = %d, body = %q, want 退化成 200 + 完整内容", rec.Code, rec.Body.String())
	}
}

func TestDownloadRejectsFolder(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	folderRec := doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"备份"}`, "")
	folder := decodeFileNode(t, folderRec)

	rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", cookie, "", folder.ID.String())
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestUploadCommitSkipsBytesOnCacheHit(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "员工手册的真实内容"
	firstRec := doMultipartUpload(t, s, cookie, "", "员工手册-初次.pdf", content)
	if firstRec.Code != http.StatusAccepted {
		t.Fatalf("initial upload: status = %d, body = %s", firstRec.Code, firstRec.Body.String())
	}

	commitRec := doAdminRequest(t, s, s.handleUploadCommit, "POST", "/api/v1/files/upload/commit", cookie,
		fmt.Sprintf(`{"sha256":%q,"name":"员工手册-副本.pdf"}`, sha256Hex(content)), "")
	if commitRec.Code != http.StatusAccepted {
		t.Fatalf("commit: status = %d, body = %s", commitRec.Code, commitRec.Body.String())
	}
	accepted := decodeUploadAccepted(t, commitRec)
	if accepted.Name != "员工手册-副本.pdf" || accepted.SizeBytes != int64(len(content)) {
		t.Fatalf("accepted = %+v", accepted)
	}

	if got := uploadTaskCount(t, s, prefix); got != 2 {
		t.Errorf("upload_tasks rows = %d, want 2 (one per upload attempt, even on a cache hit)", got)
	}
	entries, _ := readCacheDir(t, s)
	if len(entries) != 1 {
		t.Errorf("cache dir has %d physical files, want 1 (deduped within the same user)", len(entries))
	}
}

func TestUploadCommitReturnsCacheMissForUnknownContent(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doAdminRequest(t, s, s.handleUploadCommit, "POST", "/api/v1/files/upload/commit", cookie,
		fmt.Sprintf(`{"sha256":%q,"name":"从未传过.pdf"}`, sha256Hex("从未上传过的内容")), "")
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != uploadcache.CodeCacheMiss {
		t.Errorf("code = %s, want %s", env.Error.Code, uploadcache.CodeCacheMiss)
	}
}

func TestUploadCommitDoesNotLeakOtherUsersContent(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "alice", "correct horse")
	insertUser(t, db, prefix, "bob", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	aliceCookie := loginAndGetCookie(t, s, "alice", "correct horse")
	bobCookie := loginAndGetCookie(t, s, "bob", "correct horse")

	content := "alice 的私人内容"
	if rec := doMultipartUpload(t, s, aliceCookie, "", "隐私文件.pdf", content); rec.Code != http.StatusAccepted {
		t.Fatalf("alice upload: status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// bob 知道这份内容的 sha256(比如凑巧算出了一样的哈希),但从未真正传过
	// 这份字节——immediate 免传必须按 (user_id, sha256) 判定,不能命中。
	rec := doAdminRequest(t, s, s.handleUploadCommit, "POST", "/api/v1/files/upload/commit", bobCookie,
		fmt.Sprintf(`{"sha256":%q,"name":"偷来的.pdf"}`, sha256Hex(content)), "")
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404 (must not leak alice's content to bob), body = %s", rec.Code, rec.Body.String())
	}
}

func TestUploadFilePhysicallyIsolatesSameContentAcrossUsers(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "alice", "correct horse")
	insertUser(t, db, prefix, "bob", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	aliceCookie := loginAndGetCookie(t, s, "alice", "correct horse")
	bobCookie := loginAndGetCookie(t, s, "bob", "correct horse")

	content := "两个人碰巧传了同一份内容"
	doMultipartUpload(t, s, aliceCookie, "", "a.txt", content)
	doMultipartUpload(t, s, bobCookie, "", "b.txt", content)

	entries, _ := readCacheDir(t, s)
	if len(entries) != 2 {
		t.Errorf("cache dir has %d physical files, want 2 (one per user, decision 6)", len(entries))
	}
}

// TestQueueDedupsSameContentAcrossUsersIntoOneZoneContentRow 覆盖决策 5
// (2026-08-30 用户明确要求的修订):消费阶段按 (sha256, size) 跨用户去重,
// 第二个用户的内容不应该再触发一次真实 zone 写入,而是复用第一个用户已经
// 写好的 zone_contents 行——两个用户各自能看到 committed 状态和各自的
// (不同)文件名,但底层只有一行内容账本。
func TestQueueDedupsSameContentAcrossUsersIntoOneZoneContentRow(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "alice", "correct horse")
	insertUser(t, db, prefix, "bob", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	aliceCookie := loginAndGetCookie(t, s, "alice", "correct horse")
	bobCookie := loginAndGetCookie(t, s, "bob", "correct horse")

	content := "两个用户都上传了这份完全相同的内容"
	doMultipartUpload(t, s, aliceCookie, "", "alice的文件.bin", content)
	doMultipartUpload(t, s, bobCookie, "", "bob的文件.bin", content)
	drainQueue(t, s)

	aliceList := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", aliceCookie, "", ""))
	bobList := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", bobCookie, "", ""))
	if len(aliceList.Items) != 1 || aliceList.Items[0].Name != "alice的文件.bin" {
		t.Fatalf("alice's items = %+v, want one file", aliceList.Items)
	}
	if len(bobList.Items) != 1 || bobList.Items[0].Name != "bob的文件.bin" {
		t.Fatalf("bob's items = %+v, want one file", bobList.Items)
	}
	aliceNode := aliceList.Items[0]
	bobNode := bobList.Items[0]

	var contentRows int
	if err := db.QueryRowContext(testCtx(t), fmt.Sprintf(
		"SELECT COUNT(*) FROM `%szone_contents` WHERE status = 'committed'", prefix)).Scan(&contentRows); err != nil {
		t.Fatalf("count zone_contents: %v", err)
	}
	if contentRows != 1 {
		t.Errorf("committed zone_contents rows = %d, want 1 (cross-user dedup should not write the same content twice)", contentRows)
	}

	// 双方下载各自应该拿到真实、完全一致的内容,即使物理内容只存了一份。
	for _, tc := range []struct {
		cookie *http.Cookie
		id     uuid.UUID
	}{{aliceCookie, aliceNode.ID}, {bobCookie, bobNode.ID}} {
		rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", tc.cookie, "", tc.id.String())
		if rec.Code != 200 || rec.Body.String() != content {
			t.Errorf("download for node %s: status = %d, body = %q, want 200 and %q", tc.id, rec.Code, rec.Body.String(), content)
		}
	}
}

func TestMoveRenamesAndReturnsUpdatedNode(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	created := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"旧名字"}`, ""))

	rec := doAdminRequest(t, s, s.handleMoveFile, "POST", "/api/v1/files/{id}/move", cookie,
		`{"name":"新名字","parentId":null}`, created.ID.String())
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	updated := decodeFileNode(t, rec)
	if updated.Name != "新名字" {
		t.Fatalf("name = %q, want 新名字", updated.Name)
	}
}

// ---- 公开链接(docs/slices/29-public-file-links.md) ----

// doPublicSharedRequest 直接调用 handlePublicShared,不经过真实
// mux/NewPublicMux——道理和 doAdminRequest 一样,这条路由本身也不需要认证,
// 不用带 cookie。path 是 token 之后的剩余路径段(不带前导 "/"),空字符串
// 对应裸 token 请求(docs/slices/34-folder-share-links.md §4.1)。
func doPublicSharedRequest(t *testing.T, s *Server, token, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	url := "/public/s/" + token
	if path != "" {
		url += "/" + path
	}
	req := httptest.NewRequest("GET", url, nil)
	req.SetPathValue("token", token)
	req.SetPathValue("path", path)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.handlePublicShared(rec, req)
	return rec
}

func TestSetShareThenPublicContentReturnsRealContentWithoutAuth(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "这是真实的文件内容，不是占位文字。"
	doMultipartUpload(t, s, cookie, "", "架构图.png", content)
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "架构图.png")

	setRec := doAdminRequest(t, s, s.handleSetShare, "POST", "/api/v1/files/{id}/share", cookie, "", node.ID.String())
	if setRec.Code != 200 {
		t.Fatalf("handleSetShare status = %d, body = %s", setRec.Code, setRec.Body.String())
	}
	updated := decodeFileNode(t, setRec)
	if updated.Share == nil {
		t.Fatalf("share = nil after handleSetShare")
	}
	if !strings.Contains(updated.Share.URL, "/public/s/") {
		t.Fatalf("share.url = %v, want it to contain /public/s/", updated.Share.URL)
	}
	if updated.Share.ExpiresAt != nil {
		t.Fatalf("share.expiresAt = %v, want nil(永久有效,请求体为空)", updated.Share.ExpiresAt)
	}
	token := updated.Share.URL[strings.LastIndex(updated.Share.URL, "/")+1:]

	// 无 cookie、不带任何认证信息,应该也能拿到真实内容。
	contentRec := doPublicSharedRequest(t, s, token, "", nil)
	if contentRec.Code != 200 {
		t.Fatalf("public content status = %d, body = %s", contentRec.Code, contentRec.Body.String())
	}
	if contentRec.Body.String() != content {
		t.Errorf("public content body = %q, want %q", contentRec.Body.String(), content)
	}
	if got := contentRec.Header().Get("Content-Type"); got != "image/png" {
		t.Errorf("Content-Type = %q, want image/png (图床场景要求真实 MIME 类型)", got)
	}
	disposition := contentRec.Header().Get("Content-Disposition")
	if !strings.HasPrefix(disposition, "inline;") {
		t.Errorf("Content-Disposition = %q, want an inline (not attachment) disposition", disposition)
	}
}

// TestPublicSharedContentSendsETag 覆盖 §4.1/§4.2 的分享链接一侧:图床/外链
// 场景重复访问最多,补上 ETag 之后浏览器再访问能拿到 304、不用重传整份内容。
func TestPublicSharedContentSendsETag(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "这是分享出去的图片字节。"
	doMultipartUpload(t, s, cookie, "", "分享图.png", content)
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "分享图.png")

	setRec := doAdminRequest(t, s, s.handleSetShare, "POST", "/api/v1/files/{id}/share", cookie, "", node.ID.String())
	if setRec.Code != 200 {
		t.Fatalf("handleSetShare status = %d, body = %s", setRec.Code, setRec.Body.String())
	}
	shareURL := decodeFileNode(t, setRec).Share.URL
	token := shareURL[strings.LastIndex(shareURL, "/")+1:]

	sum := md5.Sum([]byte(content))
	want := `"` + hex.EncodeToString(sum[:]) + `"`

	rec := doPublicSharedRequest(t, s, token, "", nil)
	if rec.Code != 200 {
		t.Fatalf("public content status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("ETag"); got != want {
		t.Fatalf("public content ETag = %q, want %q", got, want)
	}

	rec = doPublicSharedRequest(t, s, token, "", map[string]string{"If-None-Match": want})
	if rec.Code != http.StatusNotModified {
		t.Errorf("If-None-Match 命中: status = %d, want 304", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("If-None-Match 命中: body = %q, want 空", rec.Body.String())
	}
}

// TestSetShareThenPublicContentRejectsExecutableTypes 是 fix/
// shared-content-inline-mime-whitelist 补的关键安全断言：分享链接是无认证
// 路由,如果对 html/svg 也无差别按真实 MIME inline 返回,访问者(包括点开
// 链接的登录用户)的浏览器会把它们当成可执行文档解析,在 ZoneVault 自己的
// Origin 下执行分享者上传的任意脚本。修复后未命中预览白名单的一律落回
// application/octet-stream + attachment,和切片 35 认证态预览的白名单
// (previewContentType)保持同一套规则。
func TestSetShareThenPublicContentRejectsExecutableTypes(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	names := []string{"page.html", "icon.svg"}
	for _, name := range names {
		doMultipartUpload(t, s, cookie, "", name, "<script>alert(1)</script>")
	}
	drainQueue(t, s)

	for _, name := range names {
		node := mustFindFileByName(t, s, cookie, name)
		setRec := doAdminRequest(t, s, s.handleSetShare, "POST", "/api/v1/files/{id}/share", cookie, "", node.ID.String())
		if setRec.Code != 200 {
			t.Fatalf("%s: handleSetShare status = %d, body = %s", name, setRec.Code, setRec.Body.String())
		}
		updated := decodeFileNode(t, setRec)
		if updated.Share == nil {
			t.Fatalf("%s: share = nil after handleSetShare", name)
		}
		token := updated.Share.URL[strings.LastIndex(updated.Share.URL, "/")+1:]

		contentRec := doPublicSharedRequest(t, s, token, "", nil)
		if contentRec.Code != 200 {
			t.Fatalf("%s: public content status = %d, body = %s", name, contentRec.Code, contentRec.Body.String())
		}
		if got := contentRec.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Errorf("%s: Content-Type = %q, want application/octet-stream (must not inline executable content)", name, got)
		}
		if got := contentRec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
			t.Errorf("%s: Content-Disposition = %q, want attachment", name, got)
		}
	}
}

func TestPublicFileContentRejectsPrivateFile(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	doMultipartUpload(t, s, cookie, "", "私有文件.txt", "内容")
	drainQueue(t, s)

	rec := doPublicSharedRequest(t, s, "no-such-token", "", nil)
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404 for a never-shared file", rec.Code)
	}
}

func TestPublicFileContentRejectsMissingOrInvalidToken(t *testing.T) {
	db, prefix := newFixture(t)
	s := newFileTestServer(t, db, prefix, epoch)

	for _, token := range []string{"", "not-a-real-token"} {
		rec := doPublicSharedRequest(t, s, token, "", nil)
		if rec.Code != 404 {
			t.Errorf("token=%q status = %d, want 404", token, rec.Code)
		}
	}
}

func TestRevokeShareRemovesPublicAccess(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	doMultipartUpload(t, s, cookie, "", "架构图.png", "内容")
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "架构图.png")

	setRec := doAdminRequest(t, s, s.handleSetShare, "POST", "/api/v1/files/{id}/share", cookie, "", node.ID.String())
	token := decodeFileNode(t, setRec).Share.URL
	token = token[strings.LastIndex(token, "/")+1:]
	if rec := doPublicSharedRequest(t, s, token, "", nil); rec.Code != 200 {
		t.Fatalf("status before revoke = %d, want 200", rec.Code)
	}

	revokeRec := doAdminRequest(t, s, s.handleRevokeShare, "DELETE", "/api/v1/files/{id}/share", cookie, "", node.ID.String())
	if revokeRec.Code != 204 {
		t.Fatalf("handleRevokeShare status = %d, body = %s", revokeRec.Code, revokeRec.Body.String())
	}

	if rec := doPublicSharedRequest(t, s, token, "", nil); rec.Code != 404 {
		t.Fatalf("status after revoke = %d, want 404", rec.Code)
	}
}

// TestSetShareAllowsFolderThenBrowseRecursively 覆盖 docs/slices/
// 34-folder-share-links.md §1.5/§4.1:文件夹现在也能分享,分享链接可以
// 递归浏览子文件夹、下载子树里的真实文件,导航全程只按名字走,不暴露内部
// id。
func TestSetShareAllowsFolderThenBrowseRecursively(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	folder := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"项目文档"}`, ""))
	doMultipartUpload(t, s, cookie, folder.ID.String(), "笔记.txt", "笔记内容")
	sub := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders",
		cookie, `{"name":"2026-Q3","parentId":"`+folder.ID.String()+`"}`, ""))
	doMultipartUpload(t, s, cookie, sub.ID.String(), "预算.txt", "预算内容")
	drainQueue(t, s)

	setRec := doAdminRequest(t, s, s.handleSetShare, "POST", "/api/v1/files/{id}/share", cookie, "", folder.ID.String())
	if setRec.Code != 200 {
		t.Fatalf("handleSetShare status = %d, body = %s", setRec.Code, setRec.Body.String())
	}
	updated := decodeFileNode(t, setRec)
	if updated.Share == nil {
		t.Fatalf("share = nil after handleSetShare on a folder")
	}
	token := updated.Share.URL[strings.LastIndex(updated.Share.URL, "/")+1:]

	// 裸 token:根目录清单,应该包含子文件夹和文件。
	rootRec := doPublicSharedRequest(t, s, token, "", nil)
	if rootRec.Code != 200 {
		t.Fatalf("root listing status = %d, body = %s", rootRec.Code, rootRec.Body.String())
	}
	var rootListing sharedFolderResponse
	if err := json.Unmarshal(rootRec.Body.Bytes(), &rootListing); err != nil {
		t.Fatalf("decode root listing: %v", err)
	}
	if rootListing.RootName != "项目文档" || rootListing.Name != "项目文档" {
		t.Fatalf("root listing = %+v, want rootName=name=项目文档", rootListing)
	}
	if len(rootListing.Items) != 2 {
		t.Fatalf("root listing items = %+v, want 2 (笔记.txt + 2026-Q3)", rootListing.Items)
	}

	// 按名字下钻一层:子文件夹清单,rootName 仍然是分享根目录的名字。
	subRec := doPublicSharedRequest(t, s, token, "2026-Q3", nil)
	if subRec.Code != 200 {
		t.Fatalf("subfolder listing status = %d, body = %s", subRec.Code, subRec.Body.String())
	}
	var subListing sharedFolderResponse
	if err := json.Unmarshal(subRec.Body.Bytes(), &subListing); err != nil {
		t.Fatalf("decode subfolder listing: %v", err)
	}
	if subListing.RootName != "项目文档" || subListing.Name != "2026-Q3" {
		t.Fatalf("subfolder listing = %+v, want rootName=项目文档 name=2026-Q3", subListing)
	}
	if len(subListing.Items) != 1 || subListing.Items[0].Name != "预算.txt" {
		t.Fatalf("subfolder listing items = %+v, want [预算.txt]", subListing.Items)
	}

	// 子树里的真实文件可以直接下载,和单文件分享的字节流行为一致。
	fileRec := doPublicSharedRequest(t, s, token, "2026-Q3/预算.txt", nil)
	if fileRec.Code != 200 || fileRec.Body.String() != "预算内容" {
		t.Fatalf("nested file content status = %d, body = %q, want 200/预算内容", fileRec.Code, fileRec.Body.String())
	}

	// 分享子树以外的路径不存在。
	if rec := doPublicSharedRequest(t, s, token, "不存在的名字", nil); rec.Code != 404 {
		t.Fatalf("status for unknown path = %d, want 404", rec.Code)
	}
}

// TestSetShareRejectsBucketRootFolder 覆盖 docs/slices/
// 34-folder-share-links.md §1.6/§3.1/§4.2:桶根目录不支持单独分享,报
// FOLDER_BOUND_AS_BUCKET(和改名/移动/删除桶根目录同一个错误码),这里顺带
// verify 了 mapFilesError 对这个错误码的映射(此前没有任何 HTTP 层测试覆盖
// 过这个错误码,曾经会错误地落到 500)。
func TestSetShareRejectsBucketRootFolder(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	folder := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"图库"}`, ""))
	s.Files.BucketRootFileIDs = func(context.Context) (map[uuid.UUID]struct{}, error) {
		return map[uuid.UUID]struct{}{folder.ID: {}}, nil
	}

	rec := doAdminRequest(t, s, s.handleSetShare, "POST", "/api/v1/files/{id}/share", cookie, "", folder.ID.String())
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400 for a bucket root folder", rec.Code)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v, body = %s", err, rec.Body.String())
	}
	if body.Error.Code != files.CodeFolderBoundAsBucket {
		t.Fatalf("error.code = %q, want %q", body.Error.Code, files.CodeFolderBoundAsBucket)
	}
}

// TestSetShareOverHTTPRegeneratesToken 覆盖 §4.1 的接口结论:重复调用
// POST .../share 不是幂等 no-op,而是每次都换发一个新 token。
func TestSetShareOverHTTPRegeneratesToken(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	doMultipartUpload(t, s, cookie, "", "架构图.png", "内容")
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "架构图.png")

	var urls []string
	for i := 0; i < 2; i++ {
		rec := doAdminRequest(t, s, s.handleSetShare, "POST", "/api/v1/files/{id}/share", cookie, "", node.ID.String())
		if rec.Code != 200 {
			t.Fatalf("call %d: status = %d, want 200", i, rec.Code)
		}
		urls = append(urls, decodeFileNode(t, rec).Share.URL)
	}
	if urls[0] == urls[1] {
		t.Fatalf("share url unchanged across two POST .../share calls, want a fresh token each time")
	}
	for i := 0; i < 2; i++ {
		rec := doAdminRequest(t, s, s.handleRevokeShare, "DELETE", "/api/v1/files/{id}/share", cookie, "", node.ID.String())
		if rec.Code != 204 {
			t.Fatalf("call %d: status = %d, want 204", i, rec.Code)
		}
	}
}

func TestListFilesReflectsShareState(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	doMultipartUpload(t, s, cookie, "", "架构图.png", "内容")
	drainQueue(t, s)
	node := mustFindFileByName(t, s, cookie, "架构图.png")
	if node.Share != nil {
		t.Fatalf("newly uploaded file = %+v, want share=nil", node)
	}

	doAdminRequest(t, s, s.handleSetShare, "POST", "/api/v1/files/{id}/share", cookie, "", node.ID.String())
	updated := mustFindFileByName(t, s, cookie, "架构图.png")
	if updated.Share == nil {
		t.Fatalf("after sharing = %+v, want a non-nil share", updated)
	}
}

// TestDeleteRemovesNodeButNotUnrelatedQueuedTask 延续切片 09 决策 10"删除不
// 联动 upload_tasks/缓存文件"的精神,但覆盖点已经变了(docs/slices/
// 16-defer-file-commit.md):一个还没被 worker 处理的上传现在根本没有 files
// 行可删,所以这里改成验证"删除一个已经落地的文件,不影响另一个还在排队、
// 不相关的上传任务"。
func TestDeleteRemovesNodeButNotUnrelatedQueuedTask(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	doMultipartUpload(t, s, cookie, "", "待删除.txt", "内容")
	drainQueue(t, s)
	created := mustFindFileByName(t, s, cookie, "待删除.txt")

	doMultipartUpload(t, s, cookie, "", "还在排队.txt", "另一份内容")

	rec := doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", created.ID.String())
	if rec.Code != 204 {
		t.Fatalf("status = %d, want 204", rec.Code)
	}

	listRec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	list := decodeListFiles(t, listRec)
	if len(list.Items) != 0 {
		t.Fatalf("items = %+v, want empty after delete", list.Items)
	}

	// 删除已落地的文件不应该影响另一个还没被 worker 处理的、不相关的任务。
	if got := uploadTaskCount(t, s, prefix); got != 1 {
		t.Errorf("upload_tasks rows = %d, want 1 (the unrelated queued task must survive)", got)
	}
	entries, _ := readCacheDir(t, s)
	if len(entries) != 1 {
		t.Errorf("cache dir has %d entries, want 1 (the unrelated queued task's cached file must survive)", len(entries))
	}
}

func TestBatchMoveFilesMovesAllIntoTarget(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	dest := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"备份"}`, ""))
	a := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"子目录A"}`, ""))
	b := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"子目录B"}`, ""))

	rec := doAdminRequest(t, s, s.handleBatchMoveFiles, "POST", "/api/v1/files/batch/move", cookie,
		fmt.Sprintf(`{"ids":["%s","%s"],"parentId":"%s"}`, a.ID, b.ID, dest.ID), "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var nodes []fileNodeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("decode: %v, body = %s", err, rec.Body.String())
	}
	if len(nodes) != 2 {
		t.Fatalf("nodes = %+v, want 2", nodes)
	}

	destList := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?parentId="+dest.ID.String(), cookie, "", ""))
	if len(destList.Items) != 2 {
		t.Fatalf("items under dest = %+v, want 2", destList.Items)
	}
}

// TestBatchMoveFilesReportsConflictingName 验证 §4.1 的批量专属行为:
// DUPLICATE_NAME 的错误文案要点名具体冲突的文件名,不是 mapFilesError 的
// 通用文案(和单条目 Move 的既有行为区分开)。
func TestBatchMoveFilesReportsConflictingName(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	dest := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"备份"}`, ""))
	doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, fmt.Sprintf(`{"name":"冲突名","parentId":"%s"}`, dest.ID), "")
	moving := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"冲突名"}`, ""))

	rec := doAdminRequest(t, s, s.handleBatchMoveFiles, "POST", "/api/v1/files/batch/move", cookie,
		fmt.Sprintf(`{"ids":["%s"],"parentId":"%s"}`, moving.ID, dest.ID), "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "冲突名") {
		t.Fatalf("body = %s, want it to name the conflicting file", rec.Body.String())
	}
}

func TestBatchMoveFilesRejectsEmptyIDs(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doAdminRequest(t, s, s.handleBatchMoveFiles, "POST", "/api/v1/files/batch/move", cookie, `{"ids":[]}`, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestBatchDeleteFilesRemovesEachTarget(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	a := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"文件夹A"}`, ""))
	b := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"文件夹B"}`, ""))

	rec := doAdminRequest(t, s, s.handleBatchDeleteFiles, "POST", "/api/v1/files/batch/delete", cookie,
		fmt.Sprintf(`{"ids":["%s","%s"]}`, a.ID, b.ID), "")
	if rec.Code != 204 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	list := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", ""))
	if len(list.Items) != 0 {
		t.Fatalf("items = %+v, want empty after batch delete", list.Items)
	}
}

// TestBatchDeleteFilesIgnoresForeignAndMissingIDs 验证批量删除的幂等承诺
// 在 HTTP 层同样成立:混入不存在/不属于当前用户的 id 不报错,仍然 204。
func TestBatchDeleteFilesIgnoresForeignAndMissingIDs(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "alice", "correct horse")
	insertUser(t, db, prefix, "bob", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	aliceCookie := loginAndGetCookie(t, s, "alice", "correct horse")
	bobCookie := loginAndGetCookie(t, s, "bob", "correct horse")

	bobFolder := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", bobCookie, `{"name":"Bob的文件夹"}`, ""))

	rec := doAdminRequest(t, s, s.handleBatchDeleteFiles, "POST", "/api/v1/files/batch/delete", aliceCookie,
		fmt.Sprintf(`{"ids":["%s","%s"]}`, bobFolder.ID, uuid.New()), "")
	if rec.Code != 204 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	bobList := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", bobCookie, "", ""))
	if len(bobList.Items) != 1 {
		t.Fatalf("bob's items = %+v, want untouched (owner isolation)", bobList.Items)
	}
}

func TestBatchEndpointsRejectMissingSession(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)

	moveRec := doAdminRequest(t, s, s.handleBatchMoveFiles, "POST", "/api/v1/files/batch/move", nil, `{"ids":[1]}`, "")
	if moveRec.Code != http.StatusUnauthorized {
		t.Fatalf("batch move status = %d, want 401", moveRec.Code)
	}
	deleteRec := doAdminRequest(t, s, s.handleBatchDeleteFiles, "POST", "/api/v1/files/batch/delete", nil, `{"ids":[1]}`, "")
	if deleteRec.Code != http.StatusUnauthorized {
		t.Fatalf("batch delete status = %d, want 401", deleteRec.Code)
	}
}

func TestFilesAreIsolatedPerOwner(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "alice", "correct horse")
	insertUser(t, db, prefix, "bob", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	aliceCookie := loginAndGetCookie(t, s, "alice", "correct horse")
	bobCookie := loginAndGetCookie(t, s, "bob", "correct horse")

	doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", aliceCookie, `{"name":"Alice 的文件夹"}`, "")

	bobList := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", bobCookie, "", ""))
	if len(bobList.Items) != 0 {
		t.Fatalf("bob's items = %+v, want empty (owner isolation)", bobList.Items)
	}
}

func readCacheDir(t *testing.T, s *Server) ([]os.DirEntry, error) {
	t.Helper()
	entries, err := os.ReadDir(s.UploadCache.Dir)
	if err != nil {
		t.Fatalf("read cache dir: %v", err)
	}
	return entries, nil
}

// TestFileRoutesAreRegisteredOnTheRealMux 和
// TestDeviceRoutesAreRegisteredOnTheRealMuxWithoutWildcardCollision 是同一个
// 思路:确认 "folders"/"upload"/"upload/commit" 这几个字面量路径不会被
// "GET/POST/DELETE .../files/{id}..." 的通配符抢先匹配。
func TestFileRoutesAreRegisteredOnTheRealMux(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	// 表在 createHTTPAPITables 里已经建好了(整包共用),这里只手工接线——
	// 这个测试要的是真实的 NewMux,不是 newFileTestServer 那套装配好的 Server。
	authSvc := &auth.Service{DB: db, UsersTable: prefix + "users", SessionsTable: prefix + "sessions", Now: func() time.Time { return epoch }}
	uploadCacheSvc := &uploadcache.Service{Dir: t.TempDir(), MaxBytes: 1 << 30, DB: db, TasksTable: prefix + "upload_tasks", Now: func() time.Time { return epoch }}
	filesSvc := &files.Service{DB: db, FilesTable: prefix + "files", TrashTable: prefix + "trashed_files", SharesTable: prefix + "file_shares", Now: func() time.Time { return epoch }}
	scanner, deviceID, devicePath, _ := newRegisterableDevice(t, 4)
	insertRegisteredDevice(t, db, prefix, deviceID, devicePath, epoch)
	devicesSvc := &devices.Service{DB: db, DevicesTable: prefix + "devices", Storage: scanner}
	zoneWriteSvc := &zonewrite.Service{
		DB:               db,
		UploadTasksTable: prefix + "upload_tasks", ZoneContentsTable: prefix + "zone_contents",
		ZoneContentSegmentsTable: prefix + "zone_content_segments",
		UploadCache:              uploadCacheSvc, Files: filesSvc, Devices: devicesSvc, Now: func() time.Time { return epoch },
	}
	mux := NewMux(authSvc, devicesSvc, filesSvc, uploadCacheSvc, zoneWriteSvc, &messages.Service{}, &s3.Service{}, &s3sync.Service{}, false)

	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"member","password":"correct horse"}`))
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("login: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	createReq := httptest.NewRequest("POST", "/api/v1/files/folders", strings.NewReader(`{"name":"项目文档"}`))
	createReq.AddCookie(cookie)
	createRec := httptest.NewRecorder()
	mux.ServeHTTP(createRec, createReq)
	if createRec.Code != 201 {
		t.Fatalf("create via real mux: status = %d, body = %s", createRec.Code, createRec.Body.String())
	}

	buf, contentType := buildMultipartUpload(t, sha256Hex("hello"), "", "笔记.txt", "hello")
	uploadReq := httptest.NewRequest("POST", "/api/v1/files/upload", buf)
	uploadReq.Header.Set("Content-Type", contentType)
	uploadReq.AddCookie(cookie)
	uploadRec := httptest.NewRecorder()
	mux.ServeHTTP(uploadRec, uploadReq)
	if uploadRec.Code != http.StatusAccepted {
		t.Fatalf("upload via real mux: status = %d, body = %s", uploadRec.Code, uploadRec.Body.String())
	}

	commitReq := httptest.NewRequest("POST", "/api/v1/files/upload/commit", strings.NewReader(
		fmt.Sprintf(`{"sha256":%q,"name":"笔记-副本.txt"}`, sha256Hex("hello"))))
	commitReq.AddCookie(cookie)
	commitRec := httptest.NewRecorder()
	mux.ServeHTTP(commitRec, commitReq)
	if commitRec.Code != http.StatusAccepted {
		t.Fatalf("commit via real mux: status = %d, body = %s", commitRec.Code, commitRec.Body.String())
	}

	// docs/slices/16-defer-file-commit.md:上传/免传都只是入队,真正的节点要
	// 等 worker 消费完队列才会出现,这里手动推进两轮(每个任务各一次)。
	for i := 0; i < 2; i++ {
		if processed, err := zoneWriteSvc.ConsumeOne(testCtx(t)); err != nil || !processed {
			t.Fatalf("ConsumeOne #%d: processed=%v err=%v", i, processed, err)
		}
	}

	listReq := httptest.NewRequest("GET", "/api/v1/files", nil)
	listReq.AddCookie(cookie)
	listRec := httptest.NewRecorder()
	mux.ServeHTTP(listRec, listReq)
	if listRec.Code != 200 {
		t.Fatalf("list via real mux: status = %d, body = %s", listRec.Code, listRec.Body.String())
	}
	list := decodeListFiles(t, listRec)
	if len(list.Items) != 3 {
		t.Fatalf("items = %+v, want the folder and the two uploaded files", list.Items)
	}

	// docs/slices/22-batch-file-operations.md §4:确认 "batch/move"/"batch/delete"
	// 这两个字面量路径同样不会被 "POST .../files/{id}/move" 通配符抢先匹配。
	var folderID uuid.UUID
	var fileIDs []uuid.UUID
	for _, it := range list.Items {
		if it.Type == "folder" {
			folderID = it.ID
		} else {
			fileIDs = append(fileIDs, it.ID)
		}
	}
	if folderID == uuid.Nil || len(fileIDs) != 2 {
		t.Fatalf("unexpected list = %+v", list.Items)
	}

	batchMoveReq := httptest.NewRequest("POST", "/api/v1/files/batch/move", strings.NewReader(
		fmt.Sprintf(`{"ids":["%s","%s"],"parentId":"%s"}`, fileIDs[0], fileIDs[1], folderID)))
	batchMoveReq.AddCookie(cookie)
	batchMoveRec := httptest.NewRecorder()
	mux.ServeHTTP(batchMoveRec, batchMoveReq)
	if batchMoveRec.Code != 200 {
		t.Fatalf("batch move via real mux: status = %d, body = %s", batchMoveRec.Code, batchMoveRec.Body.String())
	}

	batchDeleteReq := httptest.NewRequest("POST", "/api/v1/files/batch/delete", strings.NewReader(
		fmt.Sprintf(`{"ids":["%s"]}`, folderID)))
	batchDeleteReq.AddCookie(cookie)
	batchDeleteRec := httptest.NewRecorder()
	mux.ServeHTTP(batchDeleteRec, batchDeleteReq)
	if batchDeleteRec.Code != 204 {
		t.Fatalf("batch delete via real mux: status = %d, body = %s", batchDeleteRec.Code, batchDeleteRec.Body.String())
	}
}

// ---- docs/slices/23-recycle-bin.md §4 ----

func TestListTrashReturnsTopLevelSoftDeletedItems(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	folder := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"待删除文件夹"}`, ""))
	// 回收站第二版设计(docs/slices/23-recycle-bin.md §4):完全空的文件夹删除后
	// 不产生任何回收站行,这里放一个文件进去,保证删除这个文件夹能在回收站
	// 里留下一条合并显示的条目。
	if _, ferr := s.Files.CreateFile(context.Background(), idOf(t, db, prefix, "member"), &folder.ID, "内部.txt", 5, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", folder.ID.String())

	rec := doAdminRequest(t, s, s.handleListTrash, "GET", "/api/v1/files/trash", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	list := decodeListTrash(t, rec)
	if list.Total != 1 || len(list.Items) != 1 {
		t.Fatalf("list = %+v, want 1 item", list)
	}
	item := list.Items[0]
	if item.ID != folder.ID || item.Name != "待删除文件夹" || item.ParentPath != "/" || item.DeletedAt == "" {
		t.Fatalf("item = %+v, unexpected shape", item)
	}

	// 已删除的节点不再出现在正常的文件列表里。
	normalList := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", ""))
	if len(normalList.Items) != 0 {
		t.Fatalf("normal list = %+v, want empty after delete", normalList.Items)
	}
}

func TestRestoreFilesBringsBackNode(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	folder := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"待恢复"}`, ""))
	if _, ferr := s.Files.CreateFile(context.Background(), idOf(t, db, prefix, "member"), &folder.ID, "内部.txt", 5, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", folder.ID.String())

	rec := doAdminRequest(t, s, s.handleRestoreFiles, "POST", "/api/v1/files/trash/restore", cookie,
		fmt.Sprintf(`{"ids":["%s"]}`, folder.ID), "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var nodes []fileNodeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("decode: %v, body = %s", err, rec.Body.String())
	}
	// 回收站第二版设计(docs/slices/23-recycle-bin.md §4):还原是按路径重建
	// 目录结构,不是复用原来的行,恢复出来的必然是新 id。
	if len(nodes) != 1 || nodes[0].Name != "待恢复" || nodes[0].Type != string(files.TypeFolder) {
		t.Fatalf("nodes = %+v, want a recreated 待恢复 folder", nodes)
	}

	list := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", ""))
	if len(list.Items) != 1 {
		t.Fatalf("items = %+v, want the restored folder back", list.Items)
	}
	trash := decodeListTrash(t, doAdminRequest(t, s, s.handleListTrash, "GET", "/api/v1/files/trash", cookie, "", ""))
	if len(trash.Items) != 0 {
		t.Fatalf("trash = %+v, want empty after restore", trash.Items)
	}
}

// TestRestoreFilesReportsConflictingName 验证还原接口复用批量移动那套携带
// 具体文件名的冲突文案(handleBatchMoveFiles 同款)。docs/slices/
// 23-recycle-bin.md §4 第二版设计:还原按路径逐级重建目录,中间的目录段如果
// 已经有同名的存活文件夹会直接复用,不算冲突(这样才能支持"祖先目录已经被
// 重新创建"的正常还原场景);真正的冲突只发生在最终落地的叶子(文件本身)
// 已经被占用的时候。
func TestRestoreFilesReportsConflictingName(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	original := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"冲突名"}`, ""))
	if _, ferr := s.Files.CreateFile(context.Background(), idOf(t, db, prefix, "member"), &original.ID, "内部.txt", 5, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", original.ID.String())
	// 删除之后名字立刻可以重新使用(docs/slices/23-recycle-bin.md §4),这里连
	// 叶子文件名也重新占用,制造一个真正的还原冲突。
	recreated := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"冲突名"}`, ""))
	if _, ferr := s.Files.CreateFile(context.Background(), idOf(t, db, prefix, "member"), &recreated.ID, "内部.txt", 99, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}

	rec := doAdminRequest(t, s, s.handleRestoreFiles, "POST", "/api/v1/files/trash/restore", cookie,
		fmt.Sprintf(`{"ids":["%s"]}`, original.ID), "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "内部.txt") {
		t.Fatalf("body = %s, want it to name the conflicting file", rec.Body.String())
	}
}

func TestRestoreFilesRejectsEmptyIDs(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doAdminRequest(t, s, s.handleRestoreFiles, "POST", "/api/v1/files/trash/restore", cookie, `{"ids":[]}`, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestPurgeFilesRemovesPermanently(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	folder := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"彻底删除"}`, ""))
	if _, ferr := s.Files.CreateFile(context.Background(), idOf(t, db, prefix, "member"), &folder.ID, "内部.txt", 5, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", folder.ID.String())
	trashBeforePurge := decodeListTrash(t, doAdminRequest(t, s, s.handleListTrash, "GET", "/api/v1/files/trash", cookie, "", ""))
	if len(trashBeforePurge.Items) != 1 {
		t.Fatalf("trash before purge = %+v, want 1 item", trashBeforePurge.Items)
	}

	rec := doAdminRequest(t, s, s.handlePurgeFiles, "POST", "/api/v1/files/trash/purge", cookie,
		fmt.Sprintf(`{"ids":["%s"]}`, folder.ID), "")
	if rec.Code != 204 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	trash := decodeListTrash(t, doAdminRequest(t, s, s.handleListTrash, "GET", "/api/v1/files/trash", cookie, "", ""))
	if len(trash.Items) != 0 {
		t.Fatalf("trash = %+v, want empty after purge", trash.Items)
	}

	// 再次还原应该找不到——物理行已经没了。
	restoreRec := doAdminRequest(t, s, s.handleRestoreFiles, "POST", "/api/v1/files/trash/restore", cookie,
		fmt.Sprintf(`{"ids":["%s"]}`, folder.ID), "")
	if restoreRec.Code != http.StatusNotFound {
		t.Fatalf("restore after purge: status = %d, want 404", restoreRec.Code)
	}
}

func TestEmptyTrashClearsAllForOwner(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	a := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"甲"}`, ""))
	b := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"乙"}`, ""))
	if _, ferr := s.Files.CreateFile(context.Background(), idOf(t, db, prefix, "member"), &a.ID, "甲内部.txt", 5, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	if _, ferr := s.Files.CreateFile(context.Background(), idOf(t, db, prefix, "member"), &b.ID, "乙内部.txt", 5, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	doAdminRequest(t, s, s.handleBatchDeleteFiles, "POST", "/api/v1/files/batch/delete", cookie,
		fmt.Sprintf(`{"ids":["%s","%s"]}`, a.ID, b.ID), "")
	trashBeforeEmpty := decodeListTrash(t, doAdminRequest(t, s, s.handleListTrash, "GET", "/api/v1/files/trash", cookie, "", ""))
	if len(trashBeforeEmpty.Items) != 2 {
		t.Fatalf("trash before empty = %+v, want 2 items", trashBeforeEmpty.Items)
	}

	rec := doAdminRequest(t, s, s.handleEmptyTrash, "POST", "/api/v1/files/trash/empty", cookie, "", "")
	if rec.Code != 204 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	trash := decodeListTrash(t, doAdminRequest(t, s, s.handleListTrash, "GET", "/api/v1/files/trash", cookie, "", ""))
	if len(trash.Items) != 0 {
		t.Fatalf("trash = %+v, want empty after emptying", trash.Items)
	}

	// 回收站本来就是空的时候再清空一次也应该成功(幂等)。
	rec2 := doAdminRequest(t, s, s.handleEmptyTrash, "POST", "/api/v1/files/trash/empty", cookie, "", "")
	if rec2.Code != 204 {
		t.Fatalf("empty again: status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
}

func TestTrashEndpointsRejectMissingSession(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)

	listRec := doAdminRequest(t, s, s.handleListTrash, "GET", "/api/v1/files/trash", nil, "", "")
	if listRec.Code != http.StatusUnauthorized {
		t.Fatalf("list trash status = %d, want 401", listRec.Code)
	}
	restoreRec := doAdminRequest(t, s, s.handleRestoreFiles, "POST", "/api/v1/files/trash/restore", nil, `{"ids":[1]}`, "")
	if restoreRec.Code != http.StatusUnauthorized {
		t.Fatalf("restore status = %d, want 401", restoreRec.Code)
	}
	purgeRec := doAdminRequest(t, s, s.handlePurgeFiles, "POST", "/api/v1/files/trash/purge", nil, `{"ids":[1]}`, "")
	if purgeRec.Code != http.StatusUnauthorized {
		t.Fatalf("purge status = %d, want 401", purgeRec.Code)
	}
	emptyRec := doAdminRequest(t, s, s.handleEmptyTrash, "POST", "/api/v1/files/trash/empty", nil, "", "")
	if emptyRec.Code != http.StatusUnauthorized {
		t.Fatalf("empty status = %d, want 401", emptyRec.Code)
	}
}

// TestTrashRoutesAreRegisteredOnTheRealMuxWithoutWildcardCollision 和
// TestFileRoutesAreRegisteredOnTheRealMux 是同一个思路:确认 "trash"、
// "trash/restore"、"trash/purge"、"trash/empty" 这几个字面量路径不会被
// "GET/POST .../files/{id}..." 的通配符抢先匹配。
func TestTrashRoutesAreRegisteredOnTheRealMuxWithoutWildcardCollision(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	mux := NewMux(s.Auth, s.Devices, s.Files, s.UploadCache, s.ZoneWrite, s.Messages, s.S3, s.S3Sync, false)

	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"member","password":"correct horse"}`))
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("login: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	createReq := httptest.NewRequest("POST", "/api/v1/files/folders", strings.NewReader(`{"name":"待删除"}`))
	createReq.AddCookie(cookie)
	createRec := httptest.NewRecorder()
	mux.ServeHTTP(createRec, createReq)
	if createRec.Code != 201 {
		t.Fatalf("create via real mux: status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	created := decodeFileNode(t, createRec)
	if _, ferr := s.Files.CreateFile(context.Background(), idOf(t, db, prefix, "member"), &created.ID, "内部.txt", 5, uuid.New()); ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}

	deleteReq := httptest.NewRequest("DELETE", "/api/v1/files/"+created.ID.String(), nil)
	deleteReq.AddCookie(cookie)
	deleteRec := httptest.NewRecorder()
	mux.ServeHTTP(deleteRec, deleteReq)
	if deleteRec.Code != 204 {
		t.Fatalf("delete via real mux: status = %d, body = %s", deleteRec.Code, deleteRec.Body.String())
	}

	trashReq := httptest.NewRequest("GET", "/api/v1/files/trash", nil)
	trashReq.AddCookie(cookie)
	trashRec := httptest.NewRecorder()
	mux.ServeHTTP(trashRec, trashReq)
	if trashRec.Code != 200 {
		t.Fatalf("list trash via real mux: status = %d, body = %s", trashRec.Code, trashRec.Body.String())
	}
	trash := decodeListTrash(t, trashRec)
	if len(trash.Items) != 1 || trash.Items[0].ID != created.ID {
		t.Fatalf("trash = %+v, want the deleted folder", trash.Items)
	}

	restoreReq := httptest.NewRequest("POST", "/api/v1/files/trash/restore", strings.NewReader(fmt.Sprintf(`{"ids":["%s"]}`, created.ID)))
	restoreReq.AddCookie(cookie)
	restoreRec := httptest.NewRecorder()
	mux.ServeHTTP(restoreRec, restoreReq)
	if restoreRec.Code != 200 {
		t.Fatalf("restore via real mux: status = %d, body = %s", restoreRec.Code, restoreRec.Body.String())
	}
	// 回收站第二版设计(docs/slices/23-recycle-bin.md §4):还原按路径重建目录
	// 结构,不是复用原来的行,恢复出来的是新 id,后续操作要认这个新 id。
	var restoredNodes []fileNodeResponse
	if err := json.Unmarshal(restoreRec.Body.Bytes(), &restoredNodes); err != nil || len(restoredNodes) != 1 {
		t.Fatalf("decode restore response: %v, body = %s", err, restoreRec.Body.String())
	}
	restoredID := restoredNodes[0].ID

	deleteReq2 := httptest.NewRequest("DELETE", "/api/v1/files/"+restoredID.String(), nil)
	deleteReq2.AddCookie(cookie)
	deleteRec2 := httptest.NewRecorder()
	mux.ServeHTTP(deleteRec2, deleteReq2)
	if deleteRec2.Code != 204 {
		t.Fatalf("re-delete via real mux: status = %d, body = %s", deleteRec2.Code, deleteRec2.Body.String())
	}

	purgeReq := httptest.NewRequest("POST", "/api/v1/files/trash/purge", strings.NewReader(fmt.Sprintf(`{"ids":["%s"]}`, restoredID)))
	purgeReq.AddCookie(cookie)
	purgeRec := httptest.NewRecorder()
	mux.ServeHTTP(purgeRec, purgeReq)
	if purgeRec.Code != 204 {
		t.Fatalf("purge via real mux: status = %d, body = %s", purgeRec.Code, purgeRec.Body.String())
	}

	emptyReq := httptest.NewRequest("POST", "/api/v1/files/trash/empty", nil)
	emptyReq.AddCookie(cookie)
	emptyRec := httptest.NewRecorder()
	mux.ServeHTTP(emptyRec, emptyReq)
	if emptyRec.Code != 204 {
		t.Fatalf("empty via real mux: status = %d, body = %s", emptyRec.Code, emptyRec.Body.String())
	}
}
