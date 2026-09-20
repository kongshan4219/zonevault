// 这套设备/写入流水线 fixture 工具是特意从 internal/zonewrite/zonewrite_test.go
// 复制过来的(AGENTS.md §6:各包 fixture 刻意不共用):合成 HM-SMR 设备 + 真实
// upload_tasks/zone_contents/zone_content_segments 表,让 PutObject/GetObject/
// HeadObject/DeleteObject 能在真实(合成)写入流水线上端到端验证,而不是只
// 打桩到 uploadcache/zonewrite 的边界。
package s3api

import (
	"context"
	"database/sql"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/devices"
	"zonevault/internal/files"
	"zonevault/internal/s3"
	"zonevault/internal/storage"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

type fakeDevice struct {
	name, zoned, size, model, vendor, serial, deviceWWID string
	nrZones, chunkSectors, maxOpenZones, logicalBlock    string
}

func writeFakeDevice(t *testing.T, root string, d fakeDevice) {
	t.Helper()
	dir := filepath.Join(root, d.name)
	deviceDir := filepath.Join(dir, "device")
	queueDir := filepath.Join(dir, "queue")
	for _, p := range []string{deviceDir, queueDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	write := func(path, content string) {
		if content == "" {
			return
		}
		if err := os.WriteFile(path, []byte(content+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	write(filepath.Join(queueDir, "zoned"), d.zoned)
	write(filepath.Join(dir, "size"), d.size)
	write(filepath.Join(deviceDir, "model"), d.model)
	write(filepath.Join(deviceDir, "vendor"), d.vendor)
	write(filepath.Join(deviceDir, "serial"), d.serial)
	write(filepath.Join(deviceDir, "wwid"), d.deviceWWID)
	write(filepath.Join(queueDir, "nr_zones"), d.nrZones)
	write(filepath.Join(queueDir, "chunk_sectors"), d.chunkSectors)
	write(filepath.Join(queueDir, "max_open_zones"), d.maxOpenZones)
	write(filepath.Join(queueDir, "logical_block_size"), d.logicalBlock)
}

func writeMountsFile(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "mounts")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write mounts: %v", err)
	}
	return path
}

const testDeviceZoneSizeBytes = 524288 * 512

var deviceSeq atomic.Uint64

// diskTempDir 建一个真实磁盘上的临时目录,不用默认的 t.TempDir()——写入路径
// 用 O_DIRECT,而 t.TempDir() 默认落在系统 TMPDIR(通常是 tmpfs,不支持
// O_DIRECT)。和 internal/zonewrite/zonewrite_test.go 同一个理由。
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
	n := deviceSeq.Add(1)
	deviceID = fmt.Sprintf("naa.testdevice%04d", n)
	root := t.TempDir()
	writeFakeDevice(t, root, fakeDevice{
		name: "sda", zoned: "host-managed", size: "27344764928",
		model: "TEST-HMSMR", vendor: "ATA", serial: "TESTSERIAL",
		deviceWWID:   deviceID,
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
	return &storage.Scanner{SysBlockRoot: root, ProcMountsPath: mountsPath}, deviceID, "/dev/sda", mountPoint
}

func insertDevice(t *testing.T, db *sql.DB, prefix, deviceID, devicePath string, now time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.ExecContext(handlerTestCtx(t), fmt.Sprintf(
		"INSERT INTO `%sdevices` (id, device_id, device_path, capacity_bytes, zone_size_bytes, nr_zones, max_open_zones, logical_block_size, registered_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)", prefix),
		id[:], deviceID, devicePath, uint64(27344764928), uint64(testDeviceZoneSizeBytes), uint32(4), uint32(128), uint32(4096), now)
	if err != nil {
		t.Fatalf("insert device: %v", err)
	}
	return id
}

// objectTestEnv 打包对象读写测试需要的全部依赖:testHandlerEnv(桶/密钥/
// files)之外,还有绑定合成设备的 uploadCache/zoneWrite,以及推进异步落地
// 流水线用的 drainQueue。
type objectTestEnv struct {
	testHandlerEnv
	uploadCache *uploadcache.Service
	zoneWrite   *zonewrite.Service
}

// drainQueue 反复调用 ConsumeOne 直到队列空了(docs/slices/26-s3-object-read-write.md
// §1.4 决策 1:PutObject 落缓存即返回成功,真正写进 zone 是异步的,测试要
// 显式推进它才能验证 GetObject 读到的是真实 zone 内容)。
func (env objectTestEnv) drainQueue(t *testing.T) {
	t.Helper()
	ctx := handlerTestCtx(t)
	for i := 0; i < 100; i++ {
		processed, err := env.zoneWrite.ConsumeOne(ctx)
		if err != nil {
			t.Fatalf("ConsumeOne: %v", err)
		}
		if !processed {
			return
		}
	}
	t.Fatalf("drainQueue: 队列在 100 轮之后仍未清空,可能死循环")
}

func newObjectTestEnv(t *testing.T, now time.Time) objectTestEnv {
	t.Helper()
	return newObjectTestEnvWithMaxBytes(t, now, 0)
}

// newObjectTestEnvWithMaxBytes 和 newObjectTestEnv 一样,额外允许指定
// maxObjectBytes(0 走 NewHandler 的默认值),供 EntityTooLarge 场景的测试
// 用一个远小于真实对象的上限触发。
func newObjectTestEnvWithMaxBytes(t *testing.T, now time.Time, maxObjectBytes uint64) objectTestEnv {
	t.Helper()
	db := handlerTestDB(t)
	// 建表统一在 handlers_test.go 的 createS3APITables 里做,整包只做一次;
	// 这里拿到的是清空过的共用表。
	ensureSharedTables(t, db)
	prefix := sharedPrefix

	nowFn := func() time.Time { return now }
	filesSvc := &files.Service{DB: db, FilesTable: prefix + "files", TrashTable: prefix + "trashed_files", SharesTable: prefix + "file_shares", Now: nowFn}
	s3Svc := &s3.Service{
		DB: db, Files: filesSvc,
		CredentialsTable: prefix + "s3_credentials", BucketsTable: prefix + "buckets",
		MultipartUploadsTable: prefix + "s3_multipart_uploads", MultipartPartsTable: prefix + "s3_multipart_parts",
		Now: nowFn,
	}
	uploadCache := &uploadcache.Service{
		Dir: t.TempDir(), MaxBytes: 1 << 30, DB: db, TasksTable: prefix + "upload_tasks", Now: nowFn,
	}

	scanner, deviceID, devicePath, _ := newRegisterableDevice(t, 4)
	insertDevice(t, db, prefix, deviceID, devicePath, now)
	devicesSvc := &devices.Service{DB: db, DevicesTable: prefix + "devices", Storage: scanner, Now: nowFn}
	zoneWrite := &zonewrite.Service{
		DB:                       db,
		UploadTasksTable:         prefix + "upload_tasks",
		ZoneContentsTable:        prefix + "zone_contents",
		ZoneContentSegmentsTable: prefix + "zone_content_segments",
		UploadCache:              uploadCache,
		Files:                    filesSvc,
		Devices:                  devicesSvc,
		Now:                      nowFn,
	}

	handler := NewHandler(s3Svc, uploadCache, zoneWrite, maxObjectBytes)
	return objectTestEnv{
		testHandlerEnv: testHandlerEnv{s3: s3Svc, files: filesSvc, handler: handler},
		uploadCache:    uploadCache, zoneWrite: zoneWrite,
	}
}

// signedObjectRequest 和 testHandlerEnv.signedRequest 是同一个思路,额外支持
// 带 body(直接哈希签名,PutObject 需要真实内容)。
func (env objectTestEnv) signedObjectRequest(t *testing.T, accessKeyID, secret string, now time.Time, method, target string, body []byte) *http.Request {
	t.Helper()
	signer := testSigner{accessKeyID: accessKeyID, secret: secret, region: "us-east-1", now: now}
	hashedPayload := testHashHex(body)
	r := httptest.NewRequest(method, target, nil)
	if body != nil {
		r.Body = httpNopCloser{strings.NewReader(string(body))}
		r.ContentLength = int64(len(body))
	}
	r.Header.Set(amzDateHeader, signer.amzDate())
	r.Header.Set(amzContentSHA256Header, hashedPayload)
	signer.sign(r, []string{"host", amzDateHeaderLower, amzContentSHA256HeaderLower}, hashedPayload)
	return r
}

func TestHandlePutObjectThenGetObjectRoundTrip(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	content := []byte("hello from s3 putobject")
	putReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/docs/report.txt", content)
	putRec := httptest.NewRecorder()
	env.handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body = %s", putRec.Code, putRec.Body.String())
	}
	if etag := putRec.Header().Get("ETag"); etag == `""` || etag == "" {
		t.Errorf("PUT ETag = %q, want a non-empty md5", etag)
	}

	env.drainQueue(t)

	getReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/docs/report.txt", nil)
	getRec := httptest.NewRecorder()
	env.handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body = %s", getRec.Code, getRec.Body.String())
	}
	if getRec.Body.String() != string(content) {
		t.Errorf("GET body = %q, want %q", getRec.Body.String(), content)
	}
	if getRec.Header().Get("ETag") != putRec.Header().Get("ETag") {
		t.Errorf("GET ETag = %q, want same as PUT ETag %q", getRec.Header().Get("ETag"), putRec.Header().Get("ETag"))
	}

	headReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "HEAD", "http://s3.example.internal/backup-nas/docs/report.txt", nil)
	headRec := httptest.NewRecorder()
	env.handler.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d", headRec.Code)
	}
	if headRec.Header().Get("Content-Length") != strconv.Itoa(len(content)) {
		t.Errorf("HEAD Content-Length = %q, want %d", headRec.Header().Get("Content-Length"), len(content))
	}
	if headRec.Body.Len() != 0 {
		t.Errorf("HEAD body length = %d, want 0", headRec.Body.Len())
	}

	// 隐式建出的中间目录在 Web 文件树里应该真实存在。
	docsFolder, ok := env.files.FindChild(context.Background(), testOwnerID, &root.ID, "docs")
	if !ok || docsFolder.Type != files.TypeFolder {
		t.Fatalf("FindChild(docs) = %+v, %v, want an existing folder", docsFolder, ok)
	}

	// ListObjectsV2 的 ETag 应该补上切片 25 留下的空缺口(docs/slices/
	// 26-s3-object-read-write.md §1.5),和 PUT/GET/HEAD 返回的是同一个值。
	listReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas?list-type=2", nil)
	listRec := httptest.NewRecorder()
	env.handler.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("ListObjectsV2 status = %d, body = %s", listRec.Code, listRec.Body.String())
	}
	var listResp listBucketResult
	if err := xml.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal ListObjectsV2 response: %v, body = %s", err, listRec.Body.String())
	}
	if len(listResp.Contents) != 1 || listResp.Contents[0].ETag != putRec.Header().Get("ETag") {
		t.Errorf("ListObjectsV2 Contents = %+v, want a single entry with ETag %q", listResp.Contents, putRec.Header().Get("ETag"))
	}
}

func TestHandleGetObjectSupportsRange(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	content := []byte("0123456789abcdefghij")
	putReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/range.txt", content)
	putRec := httptest.NewRecorder()
	env.handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body = %s", putRec.Code, putRec.Body.String())
	}
	env.drainQueue(t)

	getReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/range.txt", nil)
	getReq.Header.Set("Range", "bytes=3-7")
	getRec := httptest.NewRecorder()
	env.handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusPartialContent {
		t.Fatalf("GET Range status = %d, want 206, body = %s", getRec.Code, getRec.Body.String())
	}
	if want := fmt.Sprintf("bytes 3-7/%d", len(content)); getRec.Header().Get("Content-Range") != want {
		t.Errorf("Content-Range = %q, want %q", getRec.Header().Get("Content-Range"), want)
	}
	if getRec.Body.String() != string(content[3:8]) {
		t.Errorf("range body = %q, want %q", getRec.Body.String(), content[3:8])
	}
	if getRec.Header().Get("Accept-Ranges") != "bytes" {
		t.Errorf("Accept-Ranges = %q, want %q", getRec.Header().Get("Accept-Ranges"), "bytes")
	}

	// 越界 Range 返回 416,不是 200/206。
	oobReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/range.txt", nil)
	oobReq.Header.Set("Range", "bytes=999999-")
	oobRec := httptest.NewRecorder()
	env.handler.ServeHTTP(oobRec, oobReq)
	if oobRec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("out-of-range GET status = %d, want 416, body = %s", oobRec.Code, oobRec.Body.String())
	}

	// HEAD 带 Range 头,状态码/Content-Range 和对应的 GET 一致,不写 body
	// (net/http.ServeContent 的既定行为,docs/slices/28-range-reads.md §1.5)。
	headReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "HEAD", "http://s3.example.internal/backup-nas/range.txt", nil)
	headReq.Header.Set("Range", "bytes=3-7")
	headRec := httptest.NewRecorder()
	env.handler.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusPartialContent {
		t.Fatalf("HEAD Range status = %d, want 206", headRec.Code)
	}
	if headRec.Body.Len() != 0 {
		t.Errorf("HEAD body length = %d, want 0", headRec.Body.Len())
	}

	// If-Range 带一个不匹配的 ETag 时退化成完整 200,不是 206(docs/slices/
	// 28-range-reads.md §1.5/§1.6)。
	staleReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/range.txt", nil)
	staleReq.Header.Set("Range", "bytes=3-7")
	staleReq.Header.Set("If-Range", `"not-the-real-etag"`)
	staleRec := httptest.NewRecorder()
	env.handler.ServeHTTP(staleRec, staleReq)
	if staleRec.Code != http.StatusOK {
		t.Fatalf("stale If-Range status = %d, want 200 (full content), body = %s", staleRec.Code, staleRec.Body.String())
	}
	if staleRec.Body.String() != string(content) {
		t.Errorf("stale If-Range body = %q, want full content %q", staleRec.Body.String(), content)
	}
}

// TestHandleGetObjectOutOfRangeReturnsXMLError 覆盖 416 的响应体格式:
// net/http.ServeContent 自己吐的是标准库 http.Error 的纯文本,和本端点其它
// 错误路径的 S3 XML 信封不一致(切片 28 §7 当时如实记录、选择不修的已知
// 问题)。2026-09-20 的 fix 分支用 rangeErrorWriter 换成 XML,同时保留
// 416 必须带的 Content-Range: bytes */<size>(RFC 9110 §14.4)。
func TestHandleGetObjectOutOfRangeReturnsXMLError(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	content := []byte("0123456789abcdefghij")
	putReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/range.txt", content)
	putRec := httptest.NewRecorder()
	env.handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body = %s", putRec.Code, putRec.Body.String())
	}
	env.drainQueue(t)

	getReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/range.txt", nil)
	getReq.Header.Set("Range", "bytes=999999-")
	getRec := httptest.NewRecorder()
	env.handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("status = %d, want 416, body = %s", getRec.Code, getRec.Body.String())
	}
	if ct := getRec.Header().Get("Content-Type"); ct != "application/xml" {
		t.Errorf("Content-Type = %q, want application/xml", ct)
	}
	if want := fmt.Sprintf("bytes */%d", len(content)); getRec.Header().Get("Content-Range") != want {
		t.Errorf("Content-Range = %q, want %q（416 必须保留它）", getRec.Header().Get("Content-Range"), want)
	}
	var xerr xmlError
	if err := xml.Unmarshal(getRec.Body.Bytes(), &xerr); err != nil {
		t.Fatalf("416 响应体不是 S3 XML 错误信封: %v, body = %q", err, getRec.Body.String())
	}
	if xerr.Code != "InvalidRange" {
		t.Errorf("Code = %q, want InvalidRange", xerr.Code)
	}
	if xerr.Resource != "/backup-nas/range.txt" {
		t.Errorf("Resource = %q, want the object path", xerr.Resource)
	}

	// HEAD 越界:状态码和 Content-Range 一致,但和其它 HEAD 错误一样不写 body。
	headReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "HEAD", "http://s3.example.internal/backup-nas/range.txt", nil)
	headReq.Header.Set("Range", "bytes=999999-")
	headRec := httptest.NewRecorder()
	env.handler.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("HEAD status = %d, want 416", headRec.Code)
	}
	if want := fmt.Sprintf("bytes */%d", len(content)); headRec.Header().Get("Content-Range") != want {
		t.Errorf("HEAD Content-Range = %q, want %q", headRec.Header().Get("Content-Range"), want)
	}
	if headRec.Body.Len() != 0 {
		t.Errorf("HEAD body length = %d, want 0", headRec.Body.Len())
	}

	// 未越界的 Range 不受这一层影响:仍然是 206 + 精确字节,响应体不是 XML。
	okReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/range.txt", nil)
	okReq.Header.Set("Range", "bytes=3-7")
	okRec := httptest.NewRecorder()
	env.handler.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusPartialContent || okRec.Body.String() != string(content[3:8]) {
		t.Errorf("正常 Range 被误伤: status = %d, body = %q", okRec.Code, okRec.Body.String())
	}
}

func TestHandlePutObjectOverwritesExistingKey(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	put := func(content string) {
		r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/a.txt", []byte(content))
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT(%q) status = %d, body = %s", content, rec.Code, rec.Body.String())
		}
		env.drainQueue(t)
	}
	put("version one")
	before, ok := env.files.FindChild(context.Background(), testOwnerID, &root.ID, "a.txt")
	if !ok {
		t.Fatalf("a.txt not found after first PUT")
	}
	put("version two, longer than before")

	after, ok := env.files.FindChild(context.Background(), testOwnerID, &root.ID, "a.txt")
	if !ok {
		t.Fatalf("a.txt not found after overwrite")
	}
	if after.ID != before.ID {
		t.Errorf("overwrite changed node id: before=%s after=%s, want same node", before.ID, after.ID)
	}
	if after.SizeBytes != int64(len("version two, longer than before")) {
		t.Errorf("SizeBytes after overwrite = %d, want %d", after.SizeBytes, len("version two, longer than before"))
	}

	getReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/a.txt", nil)
	getRec := httptest.NewRecorder()
	env.handler.ServeHTTP(getRec, getReq)
	if getRec.Body.String() != "version two, longer than before" {
		t.Errorf("GET after overwrite = %q, want %q", getRec.Body.String(), "version two, longer than before")
	}
}

func TestHandlePutObjectRejectsInvalidKey(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/a//b.txt", []byte("x"))
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	if err := xml.Unmarshal(rec.Body.Bytes(), &xerr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if xerr.Code != "InvalidArgument" {
		t.Errorf("Code = %q, want InvalidArgument", xerr.Code)
	}
}

func TestHandlePutObjectRejectsPathThroughExistingFile(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	mustHandlerFile(t, env.files, testOwnerID, &root.ID, "a", 1)

	r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/a/b.txt", []byte("x"))
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	if err := xml.Unmarshal(rec.Body.Bytes(), &xerr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if xerr.Code != "InvalidArgument" {
		t.Errorf("Code = %q, want InvalidArgument", xerr.Code)
	}
}

func TestHandlePutObjectRejectsOversizedObject(t *testing.T) {
	env := newObjectTestEnvWithMaxBytes(t, handlerTestEpoch, 4)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/a.txt", []byte("this is longer than 4 bytes"))
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	if err := xml.Unmarshal(rec.Body.Bytes(), &xerr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if xerr.Code != "EntityTooLarge" {
		t.Errorf("Code = %q, want EntityTooLarge", xerr.Code)
	}
	if _, ok := env.files.FindChild(context.Background(), testOwnerID, &root.ID, "a.txt"); ok {
		t.Errorf("a.txt should not exist after a rejected oversized PUT")
	}
}

// TestHandlePutObjectAcceptsZeroByteObject 覆盖 0 字节对象的完整往返:
// 空文件是 S3 生态里的常规对象(rclone/restic 的占位文件、.nojekyll 一类),
// 真实 S3 照收不误,本端点也必须收得下(2026-09-20 修复记录,见
// docs/slices/26-s3-object-read-write.md §8)。
func TestHandlePutObjectAcceptsZeroByteObject(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	// 空内容的 md5,S3 客户端会拿它和自己算的比对。
	const emptyMD5 = `"d41d8cd98f00b204e9800998ecf8427e"`

	putReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/site/.nojekyll", []byte{})
	putRec := httptest.NewRecorder()
	env.handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body = %s", putRec.Code, putRec.Body.String())
	}
	if etag := putRec.Header().Get("ETag"); etag != emptyMD5 {
		t.Errorf("PUT ETag = %q, want %s", etag, emptyMD5)
	}

	env.drainQueue(t)

	getReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/site/.nojekyll", nil)
	getRec := httptest.NewRecorder()
	env.handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body = %s", getRec.Code, getRec.Body.String())
	}
	if getRec.Body.Len() != 0 {
		t.Errorf("GET body length = %d, want 0", getRec.Body.Len())
	}
	if getRec.Header().Get("Content-Length") != "0" {
		t.Errorf("GET Content-Length = %q, want \"0\"", getRec.Header().Get("Content-Length"))
	}
	if getRec.Header().Get("ETag") != emptyMD5 {
		t.Errorf("GET ETag = %q, want %s", getRec.Header().Get("ETag"), emptyMD5)
	}

	headReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "HEAD", "http://s3.example.internal/backup-nas/site/.nojekyll", nil)
	headRec := httptest.NewRecorder()
	env.handler.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d", headRec.Code)
	}
	if headRec.Header().Get("Content-Length") != "0" {
		t.Errorf("HEAD Content-Length = %q, want \"0\"", headRec.Header().Get("Content-Length"))
	}

	listReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas?list-type=2", nil)
	listRec := httptest.NewRecorder()
	env.handler.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("ListObjectsV2 status = %d, body = %s", listRec.Code, listRec.Body.String())
	}
	var listResp listBucketResult
	if err := xml.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal ListObjectsV2 response: %v, body = %s", err, listRec.Body.String())
	}
	if len(listResp.Contents) != 1 || listResp.Contents[0].Key != "site/.nojekyll" ||
		listResp.Contents[0].Size != 0 || listResp.Contents[0].ETag != emptyMD5 {
		t.Errorf("ListObjectsV2 Contents = %+v, want a single 0 字节条目 site/.nojekyll", listResp.Contents)
	}
}

// TestHandlePutObjectWithoutContentLengthReturnsInvalidArgument 守住 0 字节
// 修复的边界:Go 用 -1 表示"请求真的没给出长度"(例如 Transfer-Encoding:
// chunked 且没有 x-amz-decoded-content-length),这种请求没法做大小上限预检,
// 仍然要按 400 InvalidArgument 拒收,不能跟着 Content-Length: 0 一起放行。
func TestHandlePutObjectWithoutContentLengthReturnsInvalidArgument(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/a.txt", []byte("x"))
	r.ContentLength = -1
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	if err := xml.Unmarshal(rec.Body.Bytes(), &xerr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if xerr.Code != "InvalidArgument" {
		t.Errorf("Code = %q, want InvalidArgument", xerr.Code)
	}
}

func TestHandlePutObjectToUnknownBucketReturnsNoSuchBucket(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)

	r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/no-such-bucket/a.txt", []byte("x"))
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	if err := xml.Unmarshal(rec.Body.Bytes(), &xerr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if xerr.Code != "NoSuchBucket" {
		t.Errorf("Code = %q, want NoSuchBucket", xerr.Code)
	}
}

func TestHandleGetObjectMissingKeyReturnsNoSuchKey(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/nope.txt", nil)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	if err := xml.Unmarshal(rec.Body.Bytes(), &xerr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if xerr.Code != "NoSuchKey" {
		t.Errorf("Code = %q, want NoSuchKey", xerr.Code)
	}
}

// GetObject 对一个恰好撞在"目录前缀"上的 key(只存在 a/b.txt,请求的是 a)
// 应该按对象不存在处理,folder 节点不是真实对象(docs/slices/
// 26-s3-object-read-write.md §1.5)。
func TestHandleGetObjectOnFolderPrefixReturnsNoSuchKey(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	sub := mustHandlerFolder(t, env.files, testOwnerID, &root.ID, "a")
	mustHandlerFile(t, env.files, testOwnerID, &sub.ID, "b.txt", 1)

	r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/a", nil)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDeleteObjectMovesToTrashAndIsIdempotent(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	putReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/a.txt", []byte("bye"))
	putRec := httptest.NewRecorder()
	env.handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body = %s", putRec.Code, putRec.Body.String())
	}
	env.drainQueue(t)

	delReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "DELETE", "http://s3.example.internal/backup-nas/a.txt", nil)
	delRec := httptest.NewRecorder()
	env.handler.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE status = %d, body = %s", delRec.Code, delRec.Body.String())
	}

	if _, ok := env.files.FindChild(context.Background(), testOwnerID, &root.ID, "a.txt"); ok {
		t.Fatalf("a.txt still present in files tree after DeleteObject")
	}
	trashed, _, ferr := env.files.ListTrash(context.Background(), testOwnerID, files.ListTrashParams{})
	if ferr != nil {
		t.Fatalf("ListTrash: %v", ferr)
	}
	if len(trashed) != 1 || trashed[0].Name != "a.txt" {
		t.Fatalf("ListTrash = %+v, want exactly one entry named a.txt", trashed)
	}

	// 删除不存在的 key 按 S3 规范静默 204,不是 404(幂等)。
	delRec2 := httptest.NewRecorder()
	env.handler.ServeHTTP(delRec2, env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "DELETE", "http://s3.example.internal/backup-nas/a.txt", nil))
	if delRec2.Code != http.StatusNoContent {
		t.Fatalf("repeat DELETE status = %d, want 204 (idempotent)", delRec2.Code)
	}
}

func TestHandleDeleteObjectOnUnknownBucketReturnsNoSuchBucket(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)

	r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "DELETE", "http://s3.example.internal/no-such-bucket/a.txt", nil)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}
