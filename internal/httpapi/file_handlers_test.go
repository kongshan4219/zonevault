package httpapi

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"zonevault/internal/auth"
	"zonevault/internal/devices"
	"zonevault/internal/files"
	"zonevault/internal/migrate"
	"zonevault/internal/storage"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// setupUploadTasksTable 和 device_handlers_test.go 的 setupDevicesTable 是
// 同一个思路:用真实的 0006_upload_tasks.up.sql 建出这个 fixture 专属的
// zvtest_<pid>_<n>_upload_tasks 表。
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

	// docs/slices/10-zone-write.md §3.4:target_file_id 是紧接着的一条独立
	// ALTER 迁移,同样按前缀改写表名后原样跑一遍。
	var alter migrate.Migration
	var alterFound bool
	for _, cand := range source {
		if cand.Name == "upload_tasks_add_target_file_id" {
			alter, alterFound = cand, true
			break
		}
	}
	if !alterFound {
		t.Fatalf("embedded migration %q not found", "upload_tasks_add_target_file_id")
	}
	alterDDL := strings.ReplaceAll(alter.SQL, "`upload_tasks`", "`"+prefix+"upload_tasks`")
	if _, err := db.ExecContext(testCtx(t), alterDDL); err != nil {
		t.Fatalf("apply target_file_id migration against %supload_tasks: %v", prefix, err)
	}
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
	ddl := strings.ReplaceAll(m.SQL, "`"+tableName+"`", "`"+prefix+tableName+"`")
	if !strings.Contains(ddl, "`"+prefix+tableName+"`") {
		t.Fatalf("could not point the %s migration at %s%s", migrationName, prefix, tableName)
	}
	// CHECK 约束的名字是整个 schema 级别唯一的,不是表级别的(和
	// auth_handlers_test.go 对 chk_users_state 的处理是同一个原因),这里
	// 用正则统一处理这个表定义里出现的全部 chk_* 约束名,不用每个调用点各
	// 列一遍具体名字。
	ddl = checkConstraintNamePattern.ReplaceAllString(ddl, "CONSTRAINT `"+prefix+"$1`")
	if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
		t.Fatalf("apply %s migration against %s%s: %v", migrationName, prefix, tableName, err)
	}
}

var checkConstraintNamePattern = regexp.MustCompile("CONSTRAINT `(chk_[a-zA-Z0-9_]+)`")

func setupFilesTable(t *testing.T, prefix string) {
	t.Helper()
	applyPrefixedMigration(t, testDB(t), prefix, "files", "files")
}

func setupZoneContentsTables(t *testing.T, prefix string) {
	t.Helper()
	db := testDB(t)
	applyPrefixedMigration(t, db, prefix, "zone_contents", "zone_contents")
	applyPrefixedMigration(t, db, prefix, "zone_content_segments", "zone_content_segments")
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

func insertRegisteredDevice(t *testing.T, db *sql.DB, prefix, deviceID, devicePath string, now time.Time) uint64 {
	t.Helper()
	res, err := db.ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%sdevices` (device_id, device_path, capacity_bytes, zone_size_bytes, nr_zones, max_open_zones, logical_block_size, registered_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?)", prefix),
		deviceID, devicePath, uint64(27344764928), uint64(testDeviceZoneSizeBytes), uint32(4), uint32(128), uint32(4096), now)
	if err != nil {
		t.Fatalf("insert registered device: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("last insert id: %v", err)
	}
	return uint64(id)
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
// 一个指向这个 fixture 专属 files 表的 files.Service(docs/slices/
// 10-zone-write.md §3.1:节点表,不再是纯内存)、一个指向 upload_tasks 表 +
// 独立临时目录的 uploadcache.Service(docs/slices/09-upload-cache.md),以及
// 一个绑定合成 HM-SMR 设备的 zonewrite.Service——这个合成设备预先登记好、
// 判定为 status=ok,满足决策 2"唯一可写设备"的前提,消费流程需要显式调用
// drainQueue 才会真的跑(异步,决策 8)。
func newFileTestServer(t *testing.T, db *sql.DB, prefix string, now time.Time) *Server {
	t.Helper()
	setupUploadTasksTable(t, prefix)
	setupFilesTable(t, prefix)
	setupZoneContentsTables(t, prefix)
	setupDevicesTable(t, prefix)

	s := newTestServer(db, prefix, now)
	s.Files = &files.Service{DB: db, FilesTable: prefix + "files", Now: func() time.Time { return now }}
	s.UploadCache = &uploadcache.Service{
		Dir:        t.TempDir(),
		MaxBytes:   1 << 30,
		DB:         db,
		TasksTable: prefix + "upload_tasks",
		Now:        func() time.Time { return now },
	}

	scanner, deviceID, devicePath, _ := newRegisterableDevice(t, 4)
	insertRegisteredDevice(t, db, prefix, deviceID, devicePath, now)

	s.ZoneWrite = &zonewrite.Service{
		DB:                       db,
		DevicesTable:             prefix + "devices",
		FilesTable:               prefix + "files",
		UploadTasksTable:         prefix + "upload_tasks",
		ZoneContentsTable:        prefix + "zone_contents",
		ZoneContentSegmentsTable: prefix + "zone_content_segments",
		Storage:                  scanner,
		UploadCache:              s.UploadCache,
		Files:                    s.Files,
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

func TestUploadFileRecordsRealByteCount(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := strings.Repeat("x", 1234)
	rec := doMultipartUpload(t, s, cookie, "", "部署手册.pdf", content)
	if rec.Code != 201 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	node := decodeFileNode(t, rec)
	if node.Type != "file" || node.Name != "部署手册.pdf" || node.SizeBytes != int64(len(content)) {
		t.Fatalf("node = %+v, want sizeBytes = %d", node, len(content))
	}
	if node.Status == nil || *node.Status != "pending" {
		t.Errorf("status = %v, want pending immediately after upload (docs/slices/10-zone-write.md §3.5)", node.Status)
	}
	if got := uploadTaskCount(t, s, prefix); got != 1 {
		t.Errorf("upload_tasks rows = %d, want 1", got)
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

// TestDownloadPendingFileReturnsContentNotReady 覆盖 docs/slices/
// 10-zone-write.md §4.2 的新失败码:队列还没消费到这一行之前,下载应该报
// 409 CONTENT_NOT_READY,不是把还没写进 zone 的内容当成缺失(404)或内部
// 错误(500)。
func TestDownloadPendingFileReturnsContentNotReady(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	uploadRec := doMultipartUpload(t, s, cookie, "", "还没处理完.bin", "任意内容")
	node := decodeFileNode(t, uploadRec)

	rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", cookie, "", strconv.FormatUint(node.ID, 10))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != codeContentNotReady {
		t.Errorf("code = %s, want %s", env.Error.Code, codeContentNotReady)
	}
}

func TestDownloadFileReturnsRealContent(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := "这是真实的文件内容，不是占位文字。"
	uploadRec := doMultipartUpload(t, s, cookie, "", "架构图.png", content)
	node := decodeFileNode(t, uploadRec)
	drainQueue(t, s)

	rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", cookie, "", strconv.FormatUint(node.ID, 10))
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
	if len(list.Items) != 1 || list.Items[0].Status == nil || *list.Items[0].Status != "committed" {
		t.Fatalf("items = %+v, want the single file to show status=committed after draining the queue", list.Items)
	}
}

func TestDownloadRejectsFolder(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	folderRec := doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"备份"}`, "")
	folder := decodeFileNode(t, folderRec)

	rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", cookie, "", strconv.FormatUint(folder.ID, 10))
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
	if firstRec.Code != 201 {
		t.Fatalf("initial upload: status = %d, body = %s", firstRec.Code, firstRec.Body.String())
	}

	commitRec := doAdminRequest(t, s, s.handleUploadCommit, "POST", "/api/v1/files/upload/commit", cookie,
		fmt.Sprintf(`{"sha256":%q,"name":"员工手册-副本.pdf"}`, sha256Hex(content)), "")
	if commitRec.Code != 201 {
		t.Fatalf("commit: status = %d, body = %s", commitRec.Code, commitRec.Body.String())
	}
	node := decodeFileNode(t, commitRec)
	if node.Name != "员工手册-副本.pdf" || node.SizeBytes != int64(len(content)) {
		t.Fatalf("committed node = %+v", node)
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
	if rec := doMultipartUpload(t, s, aliceCookie, "", "隐私文件.pdf", content); rec.Code != 201 {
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
	aliceNode := decodeFileNode(t, doMultipartUpload(t, s, aliceCookie, "", "alice的文件.bin", content))
	bobNode := decodeFileNode(t, doMultipartUpload(t, s, bobCookie, "", "bob的文件.bin", content))
	drainQueue(t, s)

	aliceList := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", aliceCookie, "", ""))
	bobList := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", bobCookie, "", ""))
	if len(aliceList.Items) != 1 || aliceList.Items[0].Status == nil || *aliceList.Items[0].Status != "committed" {
		t.Fatalf("alice's items = %+v, want one committed file", aliceList.Items)
	}
	if len(bobList.Items) != 1 || bobList.Items[0].Status == nil || *bobList.Items[0].Status != "committed" {
		t.Fatalf("bob's items = %+v, want one committed file", bobList.Items)
	}
	if aliceList.Items[0].ID != aliceNode.ID || bobList.Items[0].ID != bobNode.ID {
		t.Fatalf("node identities changed across drain: alice %+v -> %+v, bob %+v -> %+v",
			aliceNode, aliceList.Items[0], bobNode, bobList.Items[0])
	}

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
		id     uint64
	}{{aliceCookie, aliceNode.ID}, {bobCookie, bobNode.ID}} {
		rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", tc.cookie, "", strconv.FormatUint(tc.id, 10))
		if rec.Code != 200 || rec.Body.String() != content {
			t.Errorf("download for node %d: status = %d, body = %q, want 200 and %q", tc.id, rec.Code, rec.Body.String(), content)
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
		`{"name":"新名字","parentId":null}`, strconv.FormatUint(created.ID, 10))
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	updated := decodeFileNode(t, rec)
	if updated.Name != "新名字" {
		t.Fatalf("name = %q, want 新名字", updated.Name)
	}
}

func TestDeleteRemovesNodeButNotCacheOrTask(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	created := decodeFileNode(t, doMultipartUpload(t, s, cookie, "", "待删除.txt", "内容"))

	rec := doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", strconv.FormatUint(created.ID, 10))
	if rec.Code != 204 {
		t.Fatalf("status = %d, want 204", rec.Code)
	}

	listRec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	list := decodeListFiles(t, listRec)
	if len(list.Items) != 0 {
		t.Fatalf("items = %+v, want empty after delete", list.Items)
	}

	// 决策 10:删除只操作内存树节点,不联动 upload_tasks/缓存文件。
	if got := uploadTaskCount(t, s, prefix); got != 1 {
		t.Errorf("upload_tasks rows = %d, want 1 (delete must not remove the task row)", got)
	}
	entries, _ := readCacheDir(t, s)
	if len(entries) != 1 {
		t.Errorf("cache dir has %d entries, want 1 (delete must not remove the cached file)", len(entries))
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
	setupUploadTasksTable(t, prefix)
	setupFilesTable(t, prefix)
	setupZoneContentsTables(t, prefix)
	setupDevicesTable(t, prefix)
	authSvc := &auth.Service{DB: db, UsersTable: prefix + "users", SessionsTable: prefix + "sessions", Now: func() time.Time { return epoch }}
	uploadCacheSvc := &uploadcache.Service{Dir: t.TempDir(), MaxBytes: 1 << 30, DB: db, TasksTable: prefix + "upload_tasks", Now: func() time.Time { return epoch }}
	filesSvc := &files.Service{DB: db, FilesTable: prefix + "files", Now: func() time.Time { return epoch }}
	scanner, deviceID, devicePath, _ := newRegisterableDevice(t, 4)
	insertRegisteredDevice(t, db, prefix, deviceID, devicePath, epoch)
	zoneWriteSvc := &zonewrite.Service{
		DB: db, DevicesTable: prefix + "devices", FilesTable: prefix + "files",
		UploadTasksTable: prefix + "upload_tasks", ZoneContentsTable: prefix + "zone_contents",
		ZoneContentSegmentsTable: prefix + "zone_content_segments",
		Storage:                  scanner, UploadCache: uploadCacheSvc, Files: filesSvc, Now: func() time.Time { return epoch },
	}
	mux := NewMux(authSvc, &devices.Service{DB: db, DevicesTable: prefix + "devices"}, filesSvc, uploadCacheSvc, zoneWriteSvc)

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
	if uploadRec.Code != 201 {
		t.Fatalf("upload via real mux: status = %d, body = %s", uploadRec.Code, uploadRec.Body.String())
	}

	commitReq := httptest.NewRequest("POST", "/api/v1/files/upload/commit", strings.NewReader(
		fmt.Sprintf(`{"sha256":%q,"name":"笔记-副本.txt"}`, sha256Hex("hello"))))
	commitReq.AddCookie(cookie)
	commitRec := httptest.NewRecorder()
	mux.ServeHTTP(commitRec, commitReq)
	if commitRec.Code != 201 {
		t.Fatalf("commit via real mux: status = %d, body = %s", commitRec.Code, commitRec.Body.String())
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
}
