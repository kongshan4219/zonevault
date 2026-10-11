// handlers.go 实现 docs/slices/25-s3-endpoint-and-buckets.md §4.2 表格里的
// 桶级原生 S3 协议端点。对象读写(PutObject/GetObject/HeadObject/
// DeleteObject)是切片 26(docs/slices/26-s3-object-read-write.md)补上的,
// 实现在 objects.go;分段上传(切片 39,docs/slices/39-s3-multipart-upload.md)
// 实现在 multipart.go。handleUnsupported 现在只兜底其它真正未实现的操作。
package s3api

import (
	"context"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/s3"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// NewHandler 组装独立监听器用的顶层 http.Handler:SigV4 鉴权中间件包一层
// 路由。s3Service 同时提供业务逻辑(桶操作)和凭据反查(Verifier 依赖);
// uploadCache/zoneWrite 是切片 26(docs/slices/26-s3-object-read-write.md)
// 对象读写需要的两个额外依赖(暂存请求体、定位/读取真实 zone 内容),桶
// 操作不需要它们。maxObjectBytes<=0 时取 defaultMaxObjectBytes。
func NewHandler(s3Service *s3.Service, uploadCache *uploadcache.Service, zoneWrite *zonewrite.Service, maxObjectBytes uint64) http.Handler {
	return newHandler(s3Service, uploadCache, zoneWrite, maxObjectBytes, nil)
}

// newHandler 允许包内集成测试独立控制验签时钟，不复用元数据的业务时间。
func newHandler(s3Service *s3.Service, uploadCache *uploadcache.Service, zoneWrite *zonewrite.Service, maxObjectBytes uint64, now func() time.Time) http.Handler {
	if maxObjectBytes == 0 {
		maxObjectBytes = defaultMaxObjectBytes
	}
	h := &handler{s3: s3Service, uploadCache: uploadCache, zoneWrite: zoneWrite, maxObjectBytes: maxObjectBytes}
	v := &Verifier{
		Now: now,
		LookupCredential: func(ctx context.Context, accessKeyID string) (id, userID uuid.UUID, secret string, found bool, err error) {
			return s3Service.LookupForAuth(ctx, accessKeyID)
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", h.handleListBuckets)
	mux.HandleFunc("PUT /{bucket}", h.handleCreateBucket)
	mux.HandleFunc("HEAD /{bucket}", h.handleHeadBucket)
	mux.HandleFunc("DELETE /{bucket}", h.handleDeleteBucket)
	mux.HandleFunc("GET /{bucket}", h.handleGetBucket)
	// 对象级路由(docs/slices/26-s3-object-read-write.md §4.1),实现见
	// objects.go。http.ServeMux 按"更具体的模式优先"匹配,和上面的桶级路由
	// 共存不冲突。
	mux.HandleFunc("PUT /{bucket}/{key...}", h.handlePutObject)
	mux.HandleFunc("GET /{bucket}/{key...}", h.handleGetObject)
	mux.HandleFunc("HEAD /{bucket}/{key...}", h.handleHeadObject)
	mux.HandleFunc("DELETE /{bucket}/{key...}", h.handleDeleteObject)
	// 分段上传(docs/slices/39-s3-multipart-upload.md §4)的
	// InitiateMultipartUpload/CompleteMultipartUpload 都是 POST,内部按
	// ?uploads/?uploadId= 分流;UploadPart/AbortMultipartUpload 复用上面
	// 已经注册的 PUT/DELETE 路由,在 handlePutObject/handleDeleteObject 内部
	// 按查询参数分流,不需要单独注册路由。
	mux.HandleFunc("POST /{bucket}/{key...}", h.handlePostObject)
	// 兜底:真正未识别的方法/路径组合,统一报标准 NotImplemented,而不是
	// 标准库 ServeMux 默认的纯文本 404——那不是一个合法的 S3 错误信封,会让
	// 客户端把"这个操作还没做"误判成"传输层错误"。
	mux.HandleFunc("/", h.handleUnsupported)

	signed := withSigV4Auth(v, s3Service, mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasQueryAuthentication(r) {
			writeXMLError(w, r, CodeSignatureDoesNotMatch, "Query authentication is not supported.")
			return
		}
		if hasAuthorizationHeader(r) {
			signed.ServeHTTP(w, r)
			return
		}
		h.handlePublicObject(w, r)
	})
}

type handler struct {
	// 同一分段会话的读写与清理串行；固定分片避免锁表随会话增长。
	multipartLocks [64]sync.Mutex
	s3             *s3.Service
	uploadCache    *uploadcache.Service
	zoneWrite      *zonewrite.Service
	maxObjectBytes uint64
}

type userIDContextKey struct{}
type pendingAuthContextKey struct{}
type bufferedBodyContextKey struct{}

func userIDFromContext(ctx context.Context) uuid.UUID {
	v, _ := ctx.Value(userIDContextKey{}).(uuid.UUID)
	return v
}

func pendingAuthFromContext(ctx context.Context) *PendingAuth {
	v, _ := ctx.Value(pendingAuthContextKey{}).(*PendingAuth)
	return v
}

// bufferedBodyFromContext 取出 withSigV4Auth 已经整包读完并校验过的请求体
// (docs/slices/39-s3-multipart-upload.md §4:CompleteMultipartUpload 是第
// 一个"非 PutObject 但需要读请求体"的端点)。之前这批字节读完就丢弃,因为
// 桶操作类接口都不需要请求体;不存在时返回 nil,和空请求体(len==0)在
// 调用方看来没有区别。
func bufferedBodyFromContext(ctx context.Context) []byte {
	v, _ := ctx.Value(bufferedBodyContextKey{}).([]byte)
	return v
}

// isPutObjectRequest 区分 PUT /{bucket}(CreateBucket)和
// PUT /{bucket}/{key...}(PutObject):鉴权中间件在 mux 分发之前运行,这时
// 请求还没被路由匹配,r.PathValue 还取不到值,只能直接看路径本身有没有
// 第二段。
func isPutObjectRequest(r *http.Request) bool {
	if r.Method != http.MethodPut {
		return false
	}
	return strings.Contains(strings.Trim(r.URL.Path, "/"), "/")
}

// withSigV4Auth 是整个独立监听器唯一的鉴权入口:验签失败统一返回
// 403 SignatureDoesNotMatch(§4.2),成功则把 user_id 放进 context 供下游
// handler 使用,并按最佳努力更新这个密钥的最后使用时间(credentials.go
// TouchLastUsed 的调用约定:失败不阻断请求)。docs/slices/
// 26-s3-object-read-write.md §3.4:只有 PutObject 的请求体交给 handler 自己
// 流式消费(大对象不能整包读进内存);其它端点继续在这里整包读完校验,和
// 切片 25 的行为完全一样。
func withSigV4Auth(v *Verifier, s3Service *s3.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 标准库 http.ServeMux 对不"干净"的路径(含 "//"、"/./"、"/../"等)会
		// 在匹配任何注册的路由之前先发一个 30x 重定向——这对 S3 协议是错的:
		// 真实客户端按自己签名的原始路径发请求,不会跟着重定向走(会话
		// 签名对不上新路径),而 §1.5 的 key 语法规则本来就要拒绝这批路径
		// (400 InvalidArgument),不该让它们在到达业务逻辑之前先被 net/http
		// 静默改写成别的路径。在这里提前拦截,统一按 InvalidArgument 处理。
		if cleaned := path.Clean(r.URL.Path); cleaned != r.URL.Path {
			writeXMLError(w, r, "InvalidArgument", "The specified key is not valid.")
			return
		}

		pending, authErr := v.AuthenticateHeaders(r)
		if authErr != nil {
			writeXMLError(w, r, authErr.Code, authErr.Message)
			return
		}
		var body []byte
		if !isPutObjectRequest(r) {
			b, bodyErr := pending.ReadBuffered(r)
			if bodyErr != nil {
				writeXMLError(w, r, bodyErr.Code, bodyErr.Message)
				return
			}
			body = b
		}
		_ = s3Service.TouchLastUsed(r.Context(), pending.CredentialID)
		ctx := context.WithValue(r.Context(), userIDContextKey{}, pending.UserID)
		ctx = context.WithValue(ctx, pendingAuthContextKey{}, pending)
		ctx = context.WithValue(ctx, bufferedBodyContextKey{}, body)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// handleListBuckets 实现 GET /(ListBuckets):仅列当前签名用户自己的桶。
func (h *handler) handleListBuckets(w http.ResponseWriter, r *http.Request) {
	userID := userIDFromContext(r.Context())
	items, serr := h.s3.ListBuckets(r.Context(), userID)
	if serr != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	resp := listAllMyBucketsResult{Xmlns: xmlNamespace, Owner: ownerFor(userID)}
	for _, b := range items {
		resp.Buckets = append(resp.Buckets, listBucketsBucket{Name: b.Name, CreationDate: iso8601(b.CreatedAt)})
	}
	writeXML(w, http.StatusOK, resp)
}

// handleCreateBucket 实现 PUT /{bucket}(CreateBucket):在当前用户根目录下
// 新建一个同名文件夹并绑定(§2.2)。已存在且属于自己视为幂等成功。
func (h *handler) handleCreateBucket(w http.ResponseWriter, r *http.Request) {
	userID := userIDFromContext(r.Context())
	name := r.PathValue("bucket")
	_, _, serr := h.s3.CreateBucketForProtocol(r.Context(), userID, name)
	if serr != nil {
		switch serr.Code {
		case s3.CodeInvalidBucketName:
			writeXMLError(w, r, "InvalidBucketName", "The specified bucket is not valid.")
		case s3.CodeBucketNameTaken:
			writeXMLError(w, r, "BucketAlreadyExists", "The requested bucket name is not available.")
		default:
			writeXMLError(w, r, "InternalError", "internal error")
		}
		return
	}
	w.Header().Set("Location", "/"+name)
	w.WriteHeader(http.StatusOK)
}

// handleHeadBucket 实现 HEAD /{bucket}(HeadBucket):存在性探测,仅限当前
// 用户自己的桶。HEAD 响应不带 body,失败也只是状态码,不写 XML。
func (h *handler) handleHeadBucket(w http.ResponseWriter, r *http.Request) {
	userID := userIDFromContext(r.Context())
	name := r.PathValue("bucket")
	b, found, err := h.s3.GetBucketByName(r.Context(), name)
	if err != nil || !found || b.OwnerID != userID {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// handleDeleteBucket 实现 DELETE /{bucket}(DeleteBucket):遵守 S3 规范,
// 绑定目录必须为空(DeleteBucketRequireEmpty),和 §4.1 Web 解绑接口是两条
// 独立入口。
func (h *handler) handleDeleteBucket(w http.ResponseWriter, r *http.Request) {
	userID := userIDFromContext(r.Context())
	name := r.PathValue("bucket")
	b, found, err := h.s3.GetBucketByName(r.Context(), name)
	if err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	if !found || b.OwnerID != userID {
		writeXMLError(w, r, "NoSuchBucket", "The specified bucket does not exist.")
		return
	}
	if serr := h.s3.DeleteBucketRequireEmpty(r.Context(), userID, b.ID); serr != nil {
		switch serr.Code {
		case s3.CodeBucketNotEmpty:
			writeXMLError(w, r, "BucketNotEmpty", "The bucket you tried to delete is not empty.")
		case s3.CodeNotFound:
			writeXMLError(w, r, "NoSuchBucket", "The specified bucket does not exist.")
		default:
			writeXMLError(w, r, "InternalError", "internal error")
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// bucketSubresourceNotImplemented 是 §4.2 最后一行提到的、客户端顺手会
// 探测但本切片不实现的一批桶子资源:统一报标准 NotImplemented,不静默
// 返回 200 空文档。
var bucketSubresourceNotImplemented = []string{
	"acl", "cors", "lifecycle", "policy", "tagging", "notification",
	"replication", "encryption", "website", "logging", "requestPayment",
	"accelerate", "uploads", "versions", "object-lock", "intelligent-tiering",
}

// handleGetBucket 实现 GET /{bucket} 的全部分支:?location、?versioning、
// 一批"未启用/未实现"的子资源探测,默认落到 ListObjectsV2(§4.2)。
func (h *handler) handleGetBucket(w http.ResponseWriter, r *http.Request) {
	userID := userIDFromContext(r.Context())
	name := r.PathValue("bucket")
	q := r.URL.Query()

	b, found, err := h.s3.GetBucketByName(r.Context(), name)
	if err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	if !found || b.OwnerID != userID {
		writeXMLError(w, r, "NoSuchBucket", "The specified bucket does not exist.")
		return
	}

	switch {
	case q.Has("location"):
		writeXML(w, http.StatusOK, locationConstraint{Xmlns: xmlNamespace})
		return
	case q.Has("versioning"):
		writeXML(w, http.StatusOK, versioningConfiguration{Xmlns: xmlNamespace})
		return
	}
	for _, sub := range bucketSubresourceNotImplemented {
		if q.Has(sub) {
			writeXMLError(w, r, "NotImplemented", "This bucket sub-resource is not implemented.")
			return
		}
	}

	maxKeys := 0
	if v := q.Get("max-keys"); v != "" {
		if n, perr := strconv.Atoi(v); perr == nil {
			maxKeys = n
		}
	}
	params := ListObjectsV2Params{
		Prefix: q.Get("prefix"), Delimiter: q.Get("delimiter"), MaxKeys: maxKeys,
		ContinuationToken: q.Get("continuation-token"), StartAfter: q.Get("start-after"),
	}

	records, werr := walkBucketKeys(r.Context(), h.s3.Files, userID, b.RootFileID)
	if werr != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	result := computeListObjectsV2(records, params)

	resp := listBucketResult{
		Xmlns: xmlNamespace, Name: name, Prefix: params.Prefix, Delimiter: params.Delimiter,
		MaxKeys: result.MaxKeys, KeyCount: result.KeyCount, IsTruncated: result.IsTruncated,
		ContinuationToken: params.ContinuationToken, NextContinuationToken: result.NextContinuationToken,
		StartAfter: params.StartAfter,
	}
	for _, rec := range result.Contents {
		resp.Contents = append(resp.Contents, listBucketContent{
			Key: rec.key, LastModified: iso8601(rec.modifiedAt), ETag: h.etagFor(r.Context(), rec.contentID),
			Size: rec.sizeBytes, StorageClass: "STANDARD",
		})
	}
	for _, p := range result.CommonPrefixes {
		resp.CommonPrefixes = append(resp.CommonPrefixes, listBucketCommonPrefix{Prefix: p})
	}
	writeXML(w, http.StatusOK, resp)
}

// etagFor 给 ListObjectsV2 的一条 Contents 记录算 ETag(docs/slices/
// 26-s3-object-read-write.md §1.5)。h.zoneWrite 为 nil(桶操作专用的测试
// 场景,见 handlers_test.go)或 contentID 为 nil、查询出错、历史行 md5 为
// NULL 时统一退化成空字符串——列表操作不应该因为查一个 ETag 失败或设备
// 暂时不可用就让整个请求 500,ETag 本来就只是展示字段。
func (h *handler) etagFor(ctx context.Context, contentID *uuid.UUID) string {
	if h.zoneWrite == nil || contentID == nil {
		return `""`
	}
	md5Hex, found, err := h.zoneWrite.MD5ForContent(ctx, *contentID)
	if err != nil || !found || md5Hex == "" {
		return `""`
	}
	return `"` + md5Hex + `"`
}

// handleUnsupported 兜底处理真正未实现的操作(比如 §4.2 表格里明确列出统一
// 返回 501 的那批桶子资源)和其它未识别的路径/方法组合。
func (h *handler) handleUnsupported(w http.ResponseWriter, r *http.Request) {
	writeXMLError(w, r, "NotImplemented", "This operation is not supported by ZoneVault's S3 endpoint yet.")
}
