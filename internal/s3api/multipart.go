// multipart.go 实现 docs/slices/39-s3-multipart-upload.md §4 的四个分段上传
// 核心操作:InitiateMultipartUpload/UploadPart/CompleteMultipartUpload/
// AbortMultipartUpload。会话/分段元数据存取在 internal/s3(multipart.go);
// 分段的物理暂存(§3.1)完全由本文件管理,不经过 internal/uploadcache 按
// sha256 内容寻址的那套去重机制——避免分段文件被 zonewrite.cleanupTask 的
// "处理完就删缓存文件"逻辑误删(§1.5 已确认的设计取舍)。
package s3api

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"zonevault/internal/files"
	"zonevault/internal/s3"
	"zonevault/internal/uploadcache"
)

// errPartTooLarge 是 stagePart 专属的"客户端撒谎"信号,和
// uploadcache.ErrSizeExceeded 同一个语义;分段不走 uploadcache.StageFile
// (不做内容寻址去重,见包注释),需要自己的错误值。
var errPartTooLarge = errors.New("s3api: part exceeds declared limit")

// handlePostObject 实现 §4:InitiateMultipartUpload/CompleteMultipartUpload
// 都是 POST,按查询参数分流;不认识的 POST 组合(真实 S3 还有的表单上传等,
// 本项目不支持)落到 handleUnsupported。
func (h *handler) handlePostObject(w http.ResponseWriter, r *http.Request) {
	userID := userIDFromContext(r.Context())
	bucketName := r.PathValue("bucket")
	key := r.PathValue("key")

	b, found, err := h.s3.GetBucketByName(r.Context(), bucketName)
	if err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	if !found || b.OwnerID != userID {
		writeXMLError(w, r, "NoSuchBucket", "The specified bucket does not exist.")
		return
	}

	q := r.URL.Query()
	switch {
	case q.Has("uploads"):
		h.handleInitiateMultipartUpload(w, r, b, key)
	case q.Has("uploadId"):
		h.handleCompleteMultipartUpload(w, r, b, key)
	default:
		h.handleUnsupported(w, r)
	}
}

// resolveMultipartUpload 解析 uploadId 查询参数、查会话行、校验和当前请求的
// 签名用户/桶/key 一致。格式非法/根本不存在/存在但不匹配三种情况统一报
// NoSuchUpload,不区分,避免探测(§4.2)。
func (h *handler) resolveMultipartUpload(w http.ResponseWriter, r *http.Request, b s3.Bucket, key string) (s3.MultipartUpload, bool) {
	userID := userIDFromContext(r.Context())
	uploadID, err := uuid.Parse(r.URL.Query().Get("uploadId"))
	if err != nil {
		writeXMLError(w, r, "NoSuchUpload", "The specified upload does not exist.")
		return s3.MultipartUpload{}, false
	}
	upload, found, uerr := h.s3.GetMultipartUpload(r.Context(), uploadID)
	if uerr != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return s3.MultipartUpload{}, false
	}
	if !found || upload.UserID != userID || upload.BucketID != b.ID || upload.Key != key {
		writeXMLError(w, r, "NoSuchUpload", "The specified upload does not exist.")
		return s3.MultipartUpload{}, false
	}
	return upload, true
}

// multipartUploadDir/multipartPartPath 是 §3.1 确认的固定暂存路径,完全由
// (uploadId, partNumber) 推算,不需要另外记一列路径。
func (h *handler) multipartUploadDir(uploadID uuid.UUID) string {
	return filepath.Join(h.uploadCache.Dir, "multipart", uploadID.String())
}

func (h *handler) multipartPartPath(uploadID uuid.UUID, partNumber int) string {
	return filepath.Join(h.multipartUploadDir(uploadID), strconv.Itoa(partNumber))
}

// handleInitiateMultipartUpload 实现 §4.1:分配一个会话,不做隐式建目录/
// 同名冲突检查——那些留到 Complete 才做。
func (h *handler) handleInitiateMultipartUpload(w http.ResponseWriter, r *http.Request, b s3.Bucket, key string) {
	if _, ok := splitObjectKey(key); !ok {
		writeXMLError(w, r, "InvalidArgument", "The specified key is not valid.")
		return
	}
	userID := userIDFromContext(r.Context())
	upload, err := h.s3.CreateMultipartUpload(r.Context(), userID, b.ID, key)
	if err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	writeXML(w, http.StatusOK, initiateMultipartUploadResult{
		Xmlns: xmlNamespace, Bucket: b.Name, Key: key, UploadID: upload.ID.String(),
	})
}

// handleUploadPart 实现 §4.2。h.handlePutObject 在发现 uploadId 查询参数后
// 分流到这里,不单独注册路由。
func (h *handler) handleUploadPart(w http.ResponseWriter, r *http.Request, b s3.Bucket, key string) {
	unlock := h.lockMultipart(r)
	defer unlock()
	upload, ok := h.resolveMultipartUpload(w, r, b, key)
	if !ok {
		return
	}
	partNumber, perr := strconv.Atoi(r.URL.Query().Get("partNumber"))
	if perr != nil || partNumber < 1 || partNumber > 10000 {
		writeXMLError(w, r, "InvalidArgument", "Part number must be between 1 and 10000.")
		return
	}

	declaredSize, ok := declaredObjectSize(r)
	if !ok {
		writeXMLError(w, r, "InvalidArgument", "Missing Content-Length.")
		return
	}
	if declaredSize > h.maxObjectBytes {
		writeXMLError(w, r, "EntityTooLarge", "Your proposed upload exceeds the maximum part size.")
		return
	}

	release, ok := h.uploadCache.Reserve(declaredSize)
	if !ok {
		writeXMLError(w, r, "ServiceUnavailable", "Please reduce your request rate.")
		return
	}
	var actualSize uint64
	defer func() { release(actualSize) }()

	// 覆盖上传同一个分段号前先记住旧分段的大小,写入成功后再释放它占用的
	// 配额。替换期间需要容纳两份字节，释放必须晚于新分段落盘成功；读取
	// 物理大小也覆盖此前 PutPart 元数据提交失败后留下的已计费文件。
	oldSize := uint64(0)
	if info, err := os.Stat(h.multipartPartPath(upload.ID, partNumber)); err == nil {
		oldSize = uint64(info.Size())
	} else if !os.IsNotExist(err) {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}

	pending := pendingAuthFromContext(r.Context())
	size, md5Hex, serr := stagePart(pending.Reader(r), h.multipartPartPath(upload.ID, partNumber), declaredSize)
	if serr != nil {
		switch {
		case errors.Is(serr, errPartTooLarge):
			writeXMLError(w, r, "EntityTooLarge", "Your proposed upload exceeds the maximum part size.")
		case errors.Is(serr, ErrBodyVerificationFailed):
			writeXMLError(w, r, "SignatureDoesNotMatch", "The request body does not match its declared signature or content hash.")
		default:
			writeXMLError(w, r, "InternalError", "internal error")
		}
		return
	}
	actualSize = size

	h.uploadCache.Release(oldSize)

	if err := h.s3.PutPart(r.Context(), upload.ID, partNumber, md5Hex, size); err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}

	w.Header().Set("ETag", `"`+md5Hex+`"`)
	w.WriteHeader(http.StatusOK)
}

// stagePart 把 r 流式写进 path 指向的最终分段文件:先写 path+".tmp",成功后
// 原地 rename——POSIX rename 是原子操作,重新上传同一个分段号时会直接替换
// 旧文件,不需要调用方先手动删除。limit 是硬顶,超过视为客户端撒谎。
func stagePart(r io.Reader, path string, limit uint64) (size uint64, md5Hex string, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return 0, "", fmt.Errorf("s3api: create part dir: %w", err)
	}
	tmpPath := path + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return 0, "", fmt.Errorf("s3api: create part temp file: %w", err)
	}

	hasher := md5.New()
	n, copyErr := io.Copy(io.MultiWriter(f, hasher), io.LimitReader(r, int64(limit)+1))
	if copyErr == nil && uint64(n) > limit {
		copyErr = errPartTooLarge
	}
	if closeErr := f.Close(); copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		os.Remove(tmpPath)
		return 0, "", copyErr
	}

	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return 0, "", fmt.Errorf("s3api: finalize part: %w", err)
	}
	return uint64(n), hex.EncodeToString(hasher.Sum(nil)), nil
}

// handleCompleteMultipartUpload 实现 §4.3:校验分段列表、按顺序拼接、复用
// 和 PutObject 完全相同的 uploadcache.StageFile→CommitStaged→InsertTask
// 三步交给既有异步管线,最后清理本次会话的暂存文件和元数据行。
func (h *handler) handleCompleteMultipartUpload(w http.ResponseWriter, r *http.Request, b s3.Bucket, key string) {
	unlock := h.lockMultipart(r)
	defer unlock()
	upload, ok := h.resolveMultipartUpload(w, r, b, key)
	if !ok {
		return
	}
	userID := userIDFromContext(r.Context())

	var req completeMultipartUploadRequest
	if err := xml.Unmarshal(bufferedBodyFromContext(r.Context()), &req); err != nil || len(req.Parts) == 0 {
		writeXMLError(w, r, "InvalidArgument", "The XML you provided was not well-formed or did not validate.")
		return
	}

	existingParts, err := h.s3.ListParts(r.Context(), upload.ID)
	if err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	byNumber := make(map[int]s3.MultipartPart, len(existingParts))
	for _, p := range existingParts {
		byNumber[p.PartNumber] = p
	}

	var totalSize uint64
	prev := 0
	for _, part := range req.Parts {
		if part.PartNumber <= prev {
			writeXMLError(w, r, "InvalidPartOrder", "The list of parts was not in ascending order.")
			return
		}
		prev = part.PartNumber
		stored, found := byNumber[part.PartNumber]
		if !found || !strings.EqualFold(stored.MD5, strings.Trim(part.ETag, `"`)) {
			writeXMLError(w, r, "InvalidPart", "One or more of the specified parts could not be found.")
			return
		}
		totalSize += stored.SizeBytes
	}

	segments, ok := splitObjectKey(key)
	if !ok {
		writeXMLError(w, r, "InvalidArgument", "The specified key is not valid.")
		return
	}
	if _, ferr := h.s3.Files.EnsureFolderPath(r.Context(), userID, &b.RootFileID, segments[:len(segments)-1]); ferr != nil {
		if ferr.Code == files.CodeNameIsFile {
			writeXMLError(w, r, "InvalidArgument", "A path component conflicts with an existing object.")
		} else {
			writeXMLError(w, r, "InternalError", "internal error")
		}
		return
	}
	bucketRootPath, ferr := h.s3.Files.FullPath(r.Context(), userID, b.RootFileID)
	if ferr != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	targetPath := strings.TrimSuffix(bucketRootPath, "/") + "/" + key

	release, ok := h.uploadCache.Reserve(totalSize)
	if !ok {
		writeXMLError(w, r, "ServiceUnavailable", "Please reduce your request rate.")
		return
	}
	var actualSize uint64
	defer func() { release(actualSize) }()

	openFiles := make([]*os.File, 0, len(req.Parts))
	defer func() {
		for _, f := range openFiles {
			f.Close()
		}
	}()
	readers := make([]io.Reader, 0, len(req.Parts))
	for _, part := range req.Parts {
		f, err := os.Open(h.multipartPartPath(upload.ID, part.PartNumber))
		if err != nil {
			writeXMLError(w, r, "InvalidPart", "One or more of the specified parts could not be found.")
			return
		}
		openFiles = append(openFiles, f)
		readers = append(readers, f)
	}

	tmpPath, sha256Hex, md5Hex, size, err := h.uploadCache.StageFile(io.MultiReader(readers...), totalSize)
	if err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	defer h.uploadCache.DiscardStaged(tmpPath)
	alreadyExisted, err := h.uploadCache.CommitStaged(tmpPath, sha256Hex, userID)
	if err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	if !alreadyExisted {
		actualSize = size
	}

	// docs/slices/26-s3-object-read-write.md §3.2:S3 路径不调用
	// PathQueued,PutObject 语义本来就是覆盖,分段拼接完成后走同一套逻辑。
	if err := h.uploadCache.InsertTask(r.Context(), uploadcache.Task{
		UserID: userID, SHA256: sha256Hex, Path: targetPath, SizeBytes: size, Overwrite: true,
	}); err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}

	for _, f := range openFiles {
		f.Close()
	}
	openFiles = nil
	if err := h.cleanupMultipartParts(upload.ID); err != nil {
		// 已入队的对象仍然成功；保留会话供 Abort 重试清理，未删字节继续计费。
		log.Printf("s3api: complete multipart cleanup: %v", err)
	} else if err := h.s3.DeleteMultipartUpload(r.Context(), upload.ID); err != nil {
		log.Printf("s3api: complete multipart upload %s: cleanup metadata failed: %v", upload.ID, err)
	}

	writeXML(w, http.StatusOK, completeMultipartUploadResult{
		Xmlns: xmlNamespace, Bucket: b.Name, Key: key, ETag: `"` + md5Hex + `"`,
	})
}

// handleAbortMultipartUpload 实现 §4.4。h.handleDeleteObject 在发现
// uploadId 查询参数后分流到这里,不单独注册路由。
func (h *handler) handleAbortMultipartUpload(w http.ResponseWriter, r *http.Request, b s3.Bucket, key string) {
	unlock := h.lockMultipart(r)
	defer unlock()
	upload, ok := h.resolveMultipartUpload(w, r, b, key)
	if !ok {
		return
	}
	if err := h.cleanupMultipartParts(upload.ID); err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	if err := h.s3.DeleteMultipartUpload(r.Context(), upload.ID); err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// lockMultipart 在会话查询之前加锁，避免完成/终止后旧请求继续写段或重复释放。
// 必须覆盖文件、元数据与配额核销整个生命周期；最后注册的核销 defer 先执行。
func (h *handler) lockMultipart(r *http.Request) func() {
	id, _ := uuid.Parse(r.URL.Query().Get("uploadId"))
	lock := &h.multipartLocks[int(id[15])%len(h.multipartLocks)]
	lock.Lock()
	return lock.Unlock
}

// cleanupMultipartParts 只释放本次实际删除的物理字节，包括完成列表未引用的段。
// 调用方持有会话锁；删除失败保留占用，重复清理不存在的文件不再释放。
func (h *handler) cleanupMultipartParts(id uuid.UUID) error {
	dir := h.multipartUploadDir(id)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("s3api: unexpected multipart entry %q", entry.Name())
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
		h.uploadCache.Release(uint64(info.Size()))
	}
	return os.Remove(dir)
}
