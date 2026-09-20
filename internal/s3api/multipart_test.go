package s3api

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// mustInitiateMultipartUpload 是本文件所有测试共用的第一步:发起一次会话,
// 返回解析出来的 UploadId。
func mustInitiateMultipartUpload(t *testing.T, env objectTestEnv, accessKeyID, secret, bucket, key string) string {
	t.Helper()
	r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "POST",
		"http://s3.example.internal/"+bucket+"/"+key+"?uploads", nil)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("InitiateMultipartUpload status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp initiateMultipartUploadResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal InitiateMultipartUpload response: %v; body=%s", err, rec.Body.String())
	}
	if resp.UploadID == "" {
		t.Fatal("InitiateMultipartUpload: empty UploadId")
	}
	return resp.UploadID
}

// mustUploadPart 上传一个分段,返回响应头里的 ETag(带引号,和真实 S3 一致)。
func mustUploadPart(t *testing.T, env objectTestEnv, accessKeyID, secret, bucket, key, uploadID string, partNumber int, content []byte) string {
	t.Helper()
	target := fmt.Sprintf("http://s3.example.internal/%s/%s?partNumber=%d&uploadId=%s", bucket, key, partNumber, uploadID)
	r := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT", target, content)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("UploadPart(%d) status = %d, body = %s", partNumber, rec.Code, rec.Body.String())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("UploadPart(%d): empty ETag", partNumber)
	}
	return etag
}

func completeMultipartUploadBody(parts ...completeMultipartUploadPart) []byte {
	req := completeMultipartUploadRequest{Parts: parts}
	body, _ := xml.Marshal(req)
	return body
}

func TestMultipartUploadFullRoundTrip(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	uploadID := mustInitiateMultipartUpload(t, env, accessKeyID, secret, "backup-nas", "big/file.bin")

	part1 := []byte("hello ")
	part2 := []byte("multipart world")
	etag1 := mustUploadPart(t, env, accessKeyID, secret, "backup-nas", "big/file.bin", uploadID, 1, part1)
	etag2 := mustUploadPart(t, env, accessKeyID, secret, "backup-nas", "big/file.bin", uploadID, 2, part2)

	body := completeMultipartUploadBody(
		completeMultipartUploadPart{PartNumber: 1, ETag: etag1},
		completeMultipartUploadPart{PartNumber: 2, ETag: etag2},
	)
	completeReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "POST",
		"http://s3.example.internal/backup-nas/big/file.bin?uploadId="+uploadID, body)
	completeRec := httptest.NewRecorder()
	env.handler.ServeHTTP(completeRec, completeReq)
	if completeRec.Code != http.StatusOK {
		t.Fatalf("CompleteMultipartUpload status = %d, body = %s", completeRec.Code, completeRec.Body.String())
	}
	var completeResp completeMultipartUploadResult
	if err := xml.Unmarshal(completeRec.Body.Bytes(), &completeResp); err != nil {
		t.Fatalf("unmarshal CompleteMultipartUpload response: %v; body=%s", err, completeRec.Body.String())
	}
	if completeResp.Bucket != "backup-nas" || completeResp.Key != "big/file.bin" || completeResp.ETag == "" {
		t.Fatalf("CompleteMultipartUpload resp = %+v", completeResp)
	}

	env.drainQueue(t)

	getReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/big/file.bin", nil)
	getRec := httptest.NewRecorder()
	env.handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body = %s", getRec.Code, getRec.Body.String())
	}
	want := string(part1) + string(part2)
	if getRec.Body.String() != want {
		t.Errorf("GET body = %q, want %q (parts concatenated in order)", getRec.Body.String(), want)
	}
	// docs/slices/39-s3-multipart-upload.md §1.4 决策 2:ETag 是拼接后内容的
	// 真实 MD5,不是 S3 标准的复合 "md5-N" 格式,和 GET 返回的一致。
	if getRec.Header().Get("ETag") != completeResp.ETag {
		t.Errorf("GET ETag = %q, want same as Complete response %q", getRec.Header().Get("ETag"), completeResp.ETag)
	}

	// 会话应该已经清理:重新 Abort 同一个 uploadId 应该报 NoSuchUpload。
	abortReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "DELETE",
		"http://s3.example.internal/backup-nas/big/file.bin?uploadId="+uploadID, nil)
	abortRec := httptest.NewRecorder()
	env.handler.ServeHTTP(abortRec, abortReq)
	if abortRec.Code != http.StatusNotFound {
		t.Errorf("Abort after Complete status = %d, want 404 NoSuchUpload (session must be cleaned up)", abortRec.Code)
	}

	// 分段暂存目录应该已经清理干净。
	if _, err := os.Stat(filepath.Join(env.uploadCache.Dir, "multipart", uploadID)); !os.IsNotExist(err) {
		t.Errorf("multipart staging dir still exists after Complete: err=%v", err)
	}
}

// TestUploadPartOverwriteUsesLatestContentOnComplete 覆盖 §3.1:重新上传
// 同一个分段号,Complete 用的是最后一次上传的内容。
func TestUploadPartOverwriteUsesLatestContentOnComplete(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	uploadID := mustInitiateMultipartUpload(t, env, accessKeyID, secret, "backup-nas", "key.bin")
	mustUploadPart(t, env, accessKeyID, secret, "backup-nas", "key.bin", uploadID, 1, []byte("first attempt"))
	etag := mustUploadPart(t, env, accessKeyID, secret, "backup-nas", "key.bin", uploadID, 1, []byte("second attempt"))

	body := completeMultipartUploadBody(completeMultipartUploadPart{PartNumber: 1, ETag: etag})
	completeReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "POST",
		"http://s3.example.internal/backup-nas/key.bin?uploadId="+uploadID, body)
	completeRec := httptest.NewRecorder()
	env.handler.ServeHTTP(completeRec, completeReq)
	if completeRec.Code != http.StatusOK {
		t.Fatalf("CompleteMultipartUpload status = %d, body = %s", completeRec.Code, completeRec.Body.String())
	}

	env.drainQueue(t)

	getReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/key.bin", nil)
	getRec := httptest.NewRecorder()
	env.handler.ServeHTTP(getRec, getReq)
	if getRec.Body.String() != "second attempt" {
		t.Errorf("GET body = %q, want the 2nd (overwriting) upload's content", getRec.Body.String())
	}
}

func TestAbortMultipartUploadCleansUpPartsAndSession(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	uploadID := mustInitiateMultipartUpload(t, env, accessKeyID, secret, "backup-nas", "key.bin")
	mustUploadPart(t, env, accessKeyID, secret, "backup-nas", "key.bin", uploadID, 1, []byte("won't be finished"))

	abortReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "DELETE",
		"http://s3.example.internal/backup-nas/key.bin?uploadId="+uploadID, nil)
	abortRec := httptest.NewRecorder()
	env.handler.ServeHTTP(abortRec, abortReq)
	if abortRec.Code != http.StatusNoContent {
		t.Fatalf("AbortMultipartUpload status = %d, body = %s", abortRec.Code, abortRec.Body.String())
	}

	if _, err := os.Stat(filepath.Join(env.uploadCache.Dir, "multipart", uploadID)); !os.IsNotExist(err) {
		t.Errorf("multipart staging dir still exists after Abort: err=%v", err)
	}

	// 再次 Abort 应该报 NoSuchUpload,不是幂等的 204(和真实 S3 一致,
	// docs/slices/39-s3-multipart-upload.md §4.4)。
	rec2 := httptest.NewRecorder()
	env.handler.ServeHTTP(rec2, env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "DELETE",
		"http://s3.example.internal/backup-nas/key.bin?uploadId="+uploadID, nil))
	if rec2.Code != http.StatusNotFound {
		t.Errorf("2nd Abort status = %d, want 404 NoSuchUpload", rec2.Code)
	}
}

func TestCompleteMultipartUploadRejectsMismatchedETag(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	uploadID := mustInitiateMultipartUpload(t, env, accessKeyID, secret, "backup-nas", "key.bin")
	mustUploadPart(t, env, accessKeyID, secret, "backup-nas", "key.bin", uploadID, 1, []byte("content"))

	body := completeMultipartUploadBody(completeMultipartUploadPart{PartNumber: 1, ETag: `"00000000000000000000000000000000"`})
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "POST",
		"http://s3.example.internal/backup-nas/key.bin?uploadId="+uploadID, body))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	xml.Unmarshal(rec.Body.Bytes(), &xerr)
	if xerr.Code != "InvalidPart" {
		t.Errorf("Code = %q, want InvalidPart", xerr.Code)
	}
}

func TestCompleteMultipartUploadRejectsMissingPart(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	uploadID := mustInitiateMultipartUpload(t, env, accessKeyID, secret, "backup-nas", "key.bin")
	etag1 := mustUploadPart(t, env, accessKeyID, secret, "backup-nas", "key.bin", uploadID, 1, []byte("content"))

	// 声明了分段 2,但从未上传过。
	body := completeMultipartUploadBody(
		completeMultipartUploadPart{PartNumber: 1, ETag: etag1},
		completeMultipartUploadPart{PartNumber: 2, ETag: `"00000000000000000000000000000000"`},
	)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "POST",
		"http://s3.example.internal/backup-nas/key.bin?uploadId="+uploadID, body))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	xml.Unmarshal(rec.Body.Bytes(), &xerr)
	if xerr.Code != "InvalidPart" {
		t.Errorf("Code = %q, want InvalidPart", xerr.Code)
	}
}

func TestCompleteMultipartUploadRejectsOutOfOrderParts(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	uploadID := mustInitiateMultipartUpload(t, env, accessKeyID, secret, "backup-nas", "key.bin")
	etag1 := mustUploadPart(t, env, accessKeyID, secret, "backup-nas", "key.bin", uploadID, 1, []byte("a"))
	etag2 := mustUploadPart(t, env, accessKeyID, secret, "backup-nas", "key.bin", uploadID, 2, []byte("b"))

	body := completeMultipartUploadBody(
		completeMultipartUploadPart{PartNumber: 2, ETag: etag2},
		completeMultipartUploadPart{PartNumber: 1, ETag: etag1},
	)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "POST",
		"http://s3.example.internal/backup-nas/key.bin?uploadId="+uploadID, body))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	xml.Unmarshal(rec.Body.Bytes(), &xerr)
	if xerr.Code != "InvalidPartOrder" {
		t.Errorf("Code = %q, want InvalidPartOrder", xerr.Code)
	}
}

func TestUploadPartUnknownUploadIDReturnsNoSuchUpload(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT",
		"http://s3.example.internal/backup-nas/key.bin?partNumber=1&uploadId="+uuid.New().String(), []byte("x")))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s, want 404", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	xml.Unmarshal(rec.Body.Bytes(), &xerr)
	if xerr.Code != "NoSuchUpload" {
		t.Errorf("Code = %q, want NoSuchUpload", xerr.Code)
	}
}

// TestUploadPartMismatchedKeyReturnsNoSuchUpload 覆盖 §4.2:一个 uploadId
// 只对发起它时的那个桶+key 有效,换一个 key 用同一个 uploadId 应该报
// NoSuchUpload,不是把它当成合法请求处理。
func TestUploadPartMismatchedKeyReturnsNoSuchUpload(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	uploadID := mustInitiateMultipartUpload(t, env, accessKeyID, secret, "backup-nas", "key-a.bin")

	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT",
		"http://s3.example.internal/backup-nas/key-b.bin?partNumber=1&uploadId="+uploadID, []byte("x")))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s, want 404", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	xml.Unmarshal(rec.Body.Bytes(), &xerr)
	if xerr.Code != "NoSuchUpload" {
		t.Errorf("Code = %q, want NoSuchUpload", xerr.Code)
	}
}

func TestUploadPartRejectsOversizedPart(t *testing.T) {
	env := newObjectTestEnvWithMaxBytes(t, handlerTestEpoch, 8)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	uploadID := mustInitiateMultipartUpload(t, env, accessKeyID, secret, "backup-nas", "key.bin")

	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT",
		"http://s3.example.internal/backup-nas/key.bin?partNumber=1&uploadId="+uploadID, []byte("this is way more than 8 bytes")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400", rec.Code, rec.Body.String())
	}
	var xerr xmlError
	xml.Unmarshal(rec.Body.Bytes(), &xerr)
	if xerr.Code != "EntityTooLarge" {
		t.Errorf("Code = %q, want EntityTooLarge", xerr.Code)
	}
}

func TestUploadPartRejectsInvalidPartNumber(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	uploadID := mustInitiateMultipartUpload(t, env, accessKeyID, secret, "backup-nas", "key.bin")

	for _, partNumber := range []string{"0", "10001", "abc"} {
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "PUT",
			"http://s3.example.internal/backup-nas/key.bin?partNumber="+partNumber+"&uploadId="+uploadID, []byte("x")))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("partNumber=%s: status = %d, body = %s, want 400", partNumber, rec.Code, rec.Body.String())
			continue
		}
		var xerr xmlError
		xml.Unmarshal(rec.Body.Bytes(), &xerr)
		if xerr.Code != "InvalidArgument" {
			t.Errorf("partNumber=%s: Code = %q, want InvalidArgument", partNumber, xerr.Code)
		}
	}
}

// TestMultipartUploadAcceptsEmptyPart 覆盖分段路径上的 0 字节边界:
// docs/slices/39-s3-multipart-upload.md §1.5 明确"客户端传多小的分段都
// 接受",所以空分段必须收得下,拼出来的对象也就是 0 字节。UploadPart 和
// PutObject 共用 declaredObjectSize,这个用例和
// TestHandlePutObjectAcceptsZeroByteObject 一起守住那次修复
// (2026-09-20,见 docs/slices/26-s3-object-read-write.md §8)。
func TestMultipartUploadAcceptsEmptyPart(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	accessKeyID, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "备份")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	const emptyMD5 = `"d41d8cd98f00b204e9800998ecf8427e"`
	uploadID := mustInitiateMultipartUpload(t, env, accessKeyID, secret, "backup-nas", "empty.bin")
	etag := mustUploadPart(t, env, accessKeyID, secret, "backup-nas", "empty.bin", uploadID, 1, []byte{})
	if etag != emptyMD5 {
		t.Errorf("UploadPart ETag = %q, want %s", etag, emptyMD5)
	}

	body := completeMultipartUploadBody(completeMultipartUploadPart{PartNumber: 1, ETag: etag})
	completeReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "POST",
		"http://s3.example.internal/backup-nas/empty.bin?uploadId="+uploadID, body)
	completeRec := httptest.NewRecorder()
	env.handler.ServeHTTP(completeRec, completeReq)
	if completeRec.Code != http.StatusOK {
		t.Fatalf("CompleteMultipartUpload status = %d, body = %s", completeRec.Code, completeRec.Body.String())
	}

	env.drainQueue(t)

	getReq := env.signedObjectRequest(t, accessKeyID, secret, handlerTestEpoch, "GET", "http://s3.example.internal/backup-nas/empty.bin", nil)
	getRec := httptest.NewRecorder()
	env.handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body = %s", getRec.Code, getRec.Body.String())
	}
	if getRec.Body.Len() != 0 {
		t.Errorf("GET body length = %d, want 0", getRec.Body.Len())
	}
	if getRec.Header().Get("ETag") != emptyMD5 {
		t.Errorf("GET ETag = %q, want %s", getRec.Header().Get("ETag"), emptyMD5)
	}
}
