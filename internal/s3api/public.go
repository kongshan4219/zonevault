package s3api

import (
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
)

// hasAuthorizationHeader 区分完全匿名与显式提交了空认证头的请求。
func hasAuthorizationHeader(r *http.Request) bool {
	for key := range r.Header {
		if strings.EqualFold(key, "Authorization") {
			return true
		}
	}
	return false
}

// hasQueryAuthentication 在解析部分查询参数失败时也不能遗漏已出现的认证字段。
func hasQueryAuthentication(r *http.Request) bool {
	for _, field := range strings.Split(r.URL.RawQuery, "&") {
		key, _, _ := strings.Cut(field, "=")
		key, err := url.QueryUnescape(key)
		if err != nil {
			continue
		}
		switch strings.ToLower(key) {
		case "x-amz-algorithm", "x-amz-credential", "x-amz-signature", "x-amz-date", "x-amz-expires", "x-amz-signedheaders", "x-amz-security-token", "awsaccesskeyid", "signature", "expires", "securitytoken":
			return true
		}
	}
	return false
}

// publicCacheWriter 在 ServeContent 清理错误响应头后仍保留公开权限的回源验证约束。
type publicCacheWriter struct{ http.ResponseWriter }

func (w publicCacheWriter) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "no-cache")
	w.ResponseWriter.WriteHeader(status)
}

// handlePublicObject 仅处理匿名对象读取，不注入桶所有者身份或进入其它 S3 操作路由。
func (h *handler) handlePublicObject(w http.ResponseWriter, r *http.Request) {
	w = publicCacheWriter{w}
	w.Header().Set("Cache-Control", "no-cache")
	if path.Clean(r.URL.Path) != r.URL.Path {
		writeXMLError(w, r, "InvalidArgument", "The specified key is not valid.")
		return
	}
	bucketName, key, objectPath := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || !objectPath || key == "" {
		writeXMLError(w, r, "AccessDenied", "Access Denied")
		return
	}
	if _, valid := splitObjectKey(key); !valid {
		writeXMLError(w, r, "InvalidArgument", "The specified key is not valid.")
		return
	}
	b, found, err := h.s3.GetBucketByName(r.Context(), bucketName)
	if err != nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	if !found || !b.PublicRead {
		writeXMLError(w, r, "AccessDenied", "Access Denied")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeXMLError(w, r, "NotImplemented", "Query parameters are not supported for public reads.")
		return
	}
	node, ok := h.resolveObject(r.Context(), b.OwnerID, b, key)
	if !ok {
		writeXMLError(w, r, "NoSuchKey", "The specified key does not exist.")
		return
	}
	if node.ContentID == nil {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	release, guardErr := h.zoneWrite.AcquireContentRead(r.Context())
	if guardErr != nil {
		return
	}
	defer release()
	loc, contentFound, available, err := h.zoneWrite.ResolveContent(r.Context(), *node.ContentID)
	if err != nil || !contentFound {
		writeXMLError(w, r, "InternalError", "internal error")
		return
	}
	if !available {
		writeXMLError(w, r, "ServiceUnavailable", "The device that holds this object is unavailable.")
		return
	}
	contentType := mime.TypeByExtension(path.Ext(node.Name))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename*=UTF-8''%s", url.PathEscape(node.Name)))
	serveObjectContent(w, r, node, loc, bucketName, key)
}
