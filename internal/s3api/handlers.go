// handlers.go 实现 docs/slices/25-s3-endpoint-and-buckets.md §4.2 表格里的
// 每一个原生 S3 协议端点。对象读写(PutObject/GetObject/HeadObject/
// DeleteObject)不在本切片范围内,统一落到 handleUnsupported,返回标准
// NotImplemented,不静默 200(§4.2 最后一行)。
package s3api

import (
	"context"
	"net/http"
	"strconv"

	"zonevault/internal/s3"
)

// NewHandler 组装独立监听器用的顶层 http.Handler:SigV4 鉴权中间件包一层
// 路由。s3Service 同时提供业务逻辑(桶操作)和凭据反查(Verifier 依赖)。
func NewHandler(s3Service *s3.Service) http.Handler {
	h := &handler{s3: s3Service}
	v := &Verifier{
		LookupCredential: func(ctx context.Context, accessKeyID string) (id, userID uint64, secret string, found bool, err error) {
			return s3Service.LookupForAuth(ctx, accessKeyID)
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", h.handleListBuckets)
	mux.HandleFunc("PUT /{bucket}", h.handleCreateBucket)
	mux.HandleFunc("HEAD /{bucket}", h.handleHeadBucket)
	mux.HandleFunc("DELETE /{bucket}", h.handleDeleteBucket)
	mux.HandleFunc("GET /{bucket}", h.handleGetBucket)
	// 兜底:对象级路径("/{bucket}/{key...}")和任何其它未识别的组合,统一
	// 报标准 NotImplemented,而不是标准库 ServeMux 默认的纯文本 404——那不是
	// 一个合法的 S3 错误信封,会让客户端把"这个操作还没做"误判成"传输层错误"。
	mux.HandleFunc("/", h.handleUnsupported)

	return withSigV4Auth(v, s3Service, mux)
}

type handler struct {
	s3 *s3.Service
}

type userIDContextKey struct{}

func userIDFromContext(ctx context.Context) uint64 {
	v, _ := ctx.Value(userIDContextKey{}).(uint64)
	return v
}

// withSigV4Auth 是整个独立监听器唯一的鉴权入口:验签失败统一返回
// 403 SignatureDoesNotMatch(§4.2),成功则把 user_id 放进 context 供下游
// handler 使用,并按最佳努力更新这个密钥的最后使用时间(credentials.go
// TouchLastUsed 的调用约定:失败不阻断请求)。
func withSigV4Auth(v *Verifier, s3Service *s3.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, authErr := v.Authenticate(r)
		if authErr != nil {
			writeXMLError(w, r, authErr.Code, authErr.Message)
			return
		}
		_ = s3Service.TouchLastUsed(r.Context(), result.CredentialID)
		ctx := context.WithValue(r.Context(), userIDContextKey{}, result.UserID)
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
			// ETag 需要内容的 MD5,本切片只读 files 树元数据、不碰 zone 内容层
			// (docs/slices/25-s3-endpoint-and-buckets.md §2.1),留空引号对
			// 是明确的已知限制,留给切片 26(zone_contents 加 md5 列)补上。
			Key: rec.key, LastModified: iso8601(rec.modifiedAt), ETag: `""`,
			Size: rec.sizeBytes, StorageClass: "STANDARD",
		})
	}
	for _, p := range result.CommonPrefixes {
		resp.CommonPrefixes = append(resp.CommonPrefixes, listBucketCommonPrefix{Prefix: p})
	}
	writeXML(w, http.StatusOK, resp)
}

// handleUnsupported 兜底处理对象级操作和其它未识别的路径/方法组合。
func (h *handler) handleUnsupported(w http.ResponseWriter, r *http.Request) {
	writeXMLError(w, r, "NotImplemented", "This operation is not supported by ZoneVault's S3 endpoint yet.")
}
