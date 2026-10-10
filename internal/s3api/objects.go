// objects.go 实现 docs/slices/26-s3-object-read-write.md §4.2-§4.5 的对象级
// 端点:PutObject/GetObject/HeadObject/DeleteObject。桶内对象就是绑定目录下
// 的 files 节点(继承自切片 25 §2 的架构),listing.go 已经实现了只读遍历,
// 本文件补上真正的定位+读写路径。
package s3api

import (
	"context"
	"encoding/xml"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"zonevault/internal/files"
	"zonevault/internal/s3"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// defaultMaxObjectBytes 是 config.json 未配置 s3.max_object_bytes 时的默认
// 单次写入上限(docs/slices/26-s3-object-read-write.md §1.4 决策 2):对齐
// 真实 S3 单次 PutObject 的官方上限。超过这个大小走分段上传(切片
// 39-s3-multipart-upload.md)——这个值同时也是分段上传里单个分段的大小
// 上限(§1.5 非分歧事项),分段上传对象的总大小不受这个值限制。
const defaultMaxObjectBytes = 5 << 30 // 5 GiB

// maxKeyLength/maxKeySegmentLength 是 §1.5 的 key 语法边界:总长度对齐真实
// S3 的 1024 字节上限;单段长度对齐 files.Service 目录/文件名的 255 字符
// 上限(两个包各自独立定义,S3 协议层不该反过来依赖 files 包的私有常量)。
const maxKeyLength = 1024
const maxKeySegmentLength = 255

// splitObjectKey 校验并切分一个 S3 key(§1.5/切片 25 §1.3 落差清单第 1 条):
// 不能为空、不能以 "/" 开头或结尾、不能出现连续 "//"(即任何空段都不合法,
// 三种情况用同一次按 "/" 切分 + 逐段判空即可一并挡住),单段不超过 255 个
// rune,总长度(字节)不超过 1024。
func splitObjectKey(key string) ([]string, bool) {
	if key == "" || len(key) > maxKeyLength {
		return nil, false
	}
	segments := strings.Split(key, "/")
	for _, seg := range segments {
		if seg == "" || len([]rune(seg)) > maxKeySegmentLength {
			return nil, false
		}
	}
	return segments, true
}

// declaredObjectSize 从请求头取出客户端声明的真实负载大小(docs/slices/
// 26-s3-object-read-write.md §4.2):aws-chunked 编码时 Content-Length 是
// 编码后(含分块框架开销)的长度,真实大小在 X-Amz-Decoded-Content-Length
// 里;其它两种 payload 形态 Content-Length 就是真实大小。ok=false 表示请求
// 根本没给出长度,调用方按客户端请求格式错误处理。
//
// 判缺失用 r.ContentLength < 0 而不是 == 0:net/http 用 -1 表示"这个请求没
// 有声明长度"(例如 Transfer-Encoding: chunked),用 0 表示客户端确实声明了
// Content-Length: 0。把 0 也当成缺失会让所有空对象被拒收(2026-09-20 修复
// 记录,见 docs/slices/26-s3-object-read-write.md §8)。
func declaredObjectSize(r *http.Request) (uint64, bool) {
	if v := r.Header.Get("X-Amz-Decoded-Content-Length"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			return n, true
		}
	}
	if r.ContentLength >= 0 {
		return uint64(r.ContentLength), true
	}
	return 0, false
}

// resolveObject 沿桶根目录按 key 的各段逐级下钻,只有最后一段落在一个文件
// 节点上才算命中——folder 节点(目录本身,或者 key 恰好撞在某个"目录前缀"
// 上,比如只存在 a/b 这个文件、请求的是 a)一律按"对象不存在"处理,S3 语义
// 里目录只是 key 前缀的产物,不是真实对象(§1.5)。key 语法不合法也归入
// "不存在",GetObject/HeadObject/DeleteObject 三个入口对这两种情况的响应
// 恰好一致(404/404/204),不需要在这一层区分。
func (h *handler) resolveObject(ctx context.Context, userID uuid.UUID, b s3.Bucket, key string) (files.Node, bool) {
	segments, ok := splitObjectKey(key)
	if !ok {
		return files.Node{}, false
	}
	parentID := &b.RootFileID
	for _, seg := range segments[:len(segments)-1] {
		child, ok := h.s3.Files.FindChild(ctx, userID, parentID, seg)
		if !ok || child.Type != files.TypeFolder {
			return files.Node{}, false
		}
		parentID = &child.ID
	}
	leaf, ok := h.s3.Files.FindChild(ctx, userID, parentID, segments[len(segments)-1])
	if !ok || leaf.Type != files.TypeFile {
		return files.Node{}, false
	}
	return leaf, true
}

// handlePutObject 实现 §4.2 PUT /{bucket}/{key}:流式暂存请求体到本地缓存、
// 隐式建好中间目录、入队交给既有 upload_tasks/zonewrite 流水线,落缓存即
// 视为成功(docs/slices/26-s3-object-read-write.md §1.4 决策 1,用户确认的
// 方案 C)——不等后台 worker 真正写完 zone 才返回。
func (h *handler) handlePutObject(w http.ResponseWriter, r *http.Request) {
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

	// docs/slices/39-s3-multipart-upload.md §4:UploadPart 复用这条 PUT 路由,
	// 按有没有 uploadId 查询参数分流,不单独注册路由。
	if r.URL.Query().Has("uploadId") {
		h.handleUploadPart(w, r, b, key)
		return
	}

	segments, ok := splitObjectKey(key)
	if !ok {
		writeXMLError(w, r, "InvalidArgument", "The specified key is not valid.")
		return
	}

	declaredSize, ok := declaredObjectSize(r)
	if !ok {
		writeXMLError(w, r, "InvalidArgument", "Missing Content-Length.")
		return
	}
	if declaredSize > h.maxObjectBytes {
		writeXMLError(w, r, "EntityTooLarge", "Your proposed upload exceeds the maximum object size.")
		return
	}

	dirSegments := segments[:len(segments)-1]
	if _, ferr := h.s3.Files.EnsureFolderPath(r.Context(), userID, &b.RootFileID, dirSegments); ferr != nil {
		if ferr.Code == files.CodeNameIsFile {
			writeXMLError(w, r, "InvalidArgument", "A path component conflicts with an existing object.")
		} else {
			writeXMLError(w, r, "InternalError", "internal error")
		}
		return
	}

	// 目标虚拟路径是 upload_tasks.path 消费时的权威字段(docs/slices/
	// 16-defer-file-commit.md §3.2),和 Web 端上传 TargetAvailable 产出的
	// 格式一致——桶根目录当前路径 + key,EnsureFolderPath 已经确保这条路径
	// 上的目录都已存在。
	bucketRootPath, ferr := h.s3.Files.FullPath(r.Context(), userID, b.RootFileID)
	if ferr != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	targetPath := strings.TrimSuffix(bucketRootPath, "/") + "/" + key

	release, ok := h.uploadCache.Reserve(declaredSize)
	if !ok {
		writeXMLError(w, r, "ServiceUnavailable", "Please reduce your request rate.")
		return
	}
	var actualSize uint64
	defer func() { release(actualSize) }()

	pending := pendingAuthFromContext(r.Context())
	tmpPath, sha256Hex, md5Hex, size, err := h.uploadCache.StageFile(pending.Reader(r), h.maxObjectBytes)
	if err != nil {
		switch {
		case errors.Is(err, uploadcache.ErrSizeExceeded):
			writeXMLError(w, r, "EntityTooLarge", "Your proposed upload exceeds the maximum object size.")
		case errors.Is(err, ErrBodyVerificationFailed):
			writeXMLError(w, r, "SignatureDoesNotMatch", "The request body does not match its declared signature or content hash.")
		default:
			writeXMLError(w, r, "InternalError", "internal error")
		}
		return
	}

	alreadyExisted, err := h.uploadCache.CommitStaged(tmpPath, sha256Hex, userID)
	if err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	if !alreadyExisted {
		actualSize = size
	}

	// docs/slices/26-s3-object-read-write.md §3.2:S3 路径不调用
	// PathQueued——PutObject 本来就是覆盖语义,两个并发 PUT 打到同一个 key
	// 不需要在入队前拦一次,谁后落地谁生效。
	if err := h.uploadCache.InsertTask(r.Context(), uploadcache.Task{
		UserID: userID, SHA256: sha256Hex, Path: targetPath, SizeBytes: size, Overwrite: true,
	}); err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}

	w.Header().Set("ETag", `"`+md5Hex+`"`)
	w.WriteHeader(http.StatusOK)
}

// handleGetObject 实现 §4.3 GET /{bucket}/{key}。支持 Range 和 If-Range 等
// 条件请求头(docs/slices/28-range-reads.md §1.4a):把内容包成
// zonewrite.SegmentReader 交给标准库 net/http.ServeContent,206/416/
// multipart/byteranges/304/412 全部由标准库处理,不用自己解析 Range 头。
func (h *handler) handleGetObject(w http.ResponseWriter, r *http.Request) {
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

	node, ok := h.resolveObject(r.Context(), userID, b, key)
	if !ok {
		writeXMLError(w, r, "NoSuchKey", "The specified key does not exist.")
		return
	}
	if node.ContentID == nil {
		// 理论上不会发生:files 包是这张表唯一的写者,文件行创建时
		// ContentID 必然已知(docs/slices/16-defer-file-commit.md §3.1)。
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}

	release, guardErr := h.zoneWrite.AcquireContentRead(r.Context())
	if guardErr != nil {
		return
	}
	defer release()
	loc, contentFound, avail, rerr := h.zoneWrite.ResolveContent(r.Context(), *node.ContentID)
	if rerr != nil || !contentFound {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	if !avail {
		writeXMLError(w, r, "ServiceUnavailable", "The content's storage device is currently unavailable, please retry later.")
		return
	}

	serveObjectContent(w, r, node, loc, bucketName, key)
}

// handleHeadObject 实现 §4.4 HEAD /{bucket}/{key}:和 GetObject 走同一套
// key 解析和 Range/条件请求处理(net/http.ServeContent 自己按
// r.Method == "HEAD" 跳过写 body),失败只回状态码(不写 XML,和切片 25
// HeadBucket 同一个约定)。
func (h *handler) handleHeadObject(w http.ResponseWriter, r *http.Request) {
	userID := userIDFromContext(r.Context())
	bucketName := r.PathValue("bucket")
	key := r.PathValue("key")

	b, found, err := h.s3.GetBucketByName(r.Context(), bucketName)
	if err != nil || !found || b.OwnerID != userID {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	node, ok := h.resolveObject(r.Context(), userID, b, key)
	if !ok || node.ContentID == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	release, guardErr := h.zoneWrite.AcquireContentRead(r.Context())
	if guardErr != nil {
		return
	}
	defer release()
	loc, contentFound, avail, rerr := h.zoneWrite.ResolveContent(r.Context(), *node.ContentID)
	if rerr != nil || !contentFound {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if !avail {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	serveObjectContent(w, r, node, loc, bucketName, key)
}

// rangeErrorWriter 把 net/http.ServeContent 自己吐的 416 纯文本响应体换成
// S3 标准 XML 错误信封(2026-09-20 修复记录,见 docs/slices/28-range-reads.md
// §8)。ServeContent 内部走的是标准库 http.Error,不认识本端点的 XML 约定;
// 而 Range 解析按切片 28 决策全部交给标准库,不在调用前自己再解析一遍,
// 所以只能在这一层拦住 416 这一个状态码,其余状态码和响应体原样透传。
type rangeErrorWriter struct {
	http.ResponseWriter
	req *http.Request
	// replaced 为 true 之后,ServeContent 紧接着用 http.Error 写的那行纯文本
	// 要丢掉——XML 信封已经由 WriteHeader 写完了。
	replaced bool
}

func (w *rangeErrorWriter) WriteHeader(status int) {
	if status != http.StatusRequestedRangeNotSatisfiable {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.replaced = true
	// ServeContent 在调用 http.Error 之前已经设好 Content-Range: bytes */<size>,
	// 416 必须带着它(RFC 9110 §14.4),这里只换掉描述响应体的头和响应体本身。
	// 不设 Content-Length,和 writeXML 写其它错误信封时的行为一致。
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Del("Content-Length")
	w.ResponseWriter.WriteHeader(status)
	if w.req.Method == http.MethodHead {
		// 和 writeXMLError 同一个约定:HEAD 只回状态码和响应头,不写 body。
		return
	}
	w.ResponseWriter.Write([]byte(xmlHeader))
	xml.NewEncoder(w.ResponseWriter).Encode(xmlError{
		Code:     "InvalidRange",
		Message:  "The requested range is not satisfiable.",
		Resource: w.req.URL.Path,
	})
}

func (w *rangeErrorWriter) Write(p []byte) (int, error) {
	if w.replaced {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// serveObjectContent 是 GetObject/HeadObject 共用的成功路径尾巴(docs/slices/
// 28-range-reads.md §3.2):签名读取的 Content-Type 为 application/octet-stream；
// 切片 31 的匿名读取会预设按文件名识别的类型。ETag 只有 md5 非空
// 才带(历史内容没有 md5)。Content-Length/Last-Modified/Accept-Ranges/
// Content-Range/状态码(200/206/304/412/416)全部交给 ServeContent 决定,
// 只有 416 的响应体由 rangeErrorWriter 换成 XML 信封。
func serveObjectContent(w http.ResponseWriter, r *http.Request, node files.Node, loc zonewrite.ContentLocation, bucketName, key string) {
	// 只在请求真的带了 Range 时才包一层:没有 Range 就不可能出现 416,普通
	// 下载路径保持原样,不因为多一层包装丢掉底层 ResponseWriter 的可选接口。
	if r.Header.Get("Range") != "" {
		w = &rangeErrorWriter{ResponseWriter: w, req: r}
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	if loc.MD5Hex != "" {
		w.Header().Set("ETag", `"`+loc.MD5Hex+`"`)
	}
	segReader := zonewrite.NewSegmentReaderContext(r.Context(), loc.MountPoint, loc.Segments, loc.TotalLength)
	defer func() {
		if cerr := segReader.Close(); cerr != nil {
			log.Printf("s3api: close segment reader for object %s/%s: %v", bucketName, key, cerr)
		}
	}()
	http.ServeContent(w, r, "", node.ModifiedAt, segReader)
}

// handleDeleteObject 实现 §4.5 DELETE /{bucket}/{key}:复用现有回收站
// (docs/slices/26-s3-object-read-write.md §1.4 决策 4)。桶必须存在
// (404 NoSuchBucket),key 不存在按 S3 规范静默 204(幂等)。
func (h *handler) handleDeleteObject(w http.ResponseWriter, r *http.Request) {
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

	// docs/slices/39-s3-multipart-upload.md §4:AbortMultipartUpload 复用这条
	// DELETE 路由,按有没有 uploadId 查询参数分流,不单独注册路由。
	if r.URL.Query().Has("uploadId") {
		h.handleAbortMultipartUpload(w, r, b, key)
		return
	}

	node, ok := h.resolveObject(r.Context(), userID, b, key)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if ferr := h.s3.Files.Delete(r.Context(), userID, node.ID); ferr != nil && ferr.Code != files.CodeNotFound {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
