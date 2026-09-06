// 本文件实现 docs/slices/29-public-file-links.md §4.3 的无认证公开文件路由:
// GET /public/files/{id}。这条路由刻意不挂在 NewMux 返回的 /api/v1/ 子树里——
// 那棵子树整体会被 cmd/zonevaultd/main.go 挂到 "/api/v1/" 前缀下,挂在里面的
// 路由实际地址会变成 "/api/v1/public/files/{id}",不是预期的顶级路径
// (docs/slices/25-s3-endpoint-and-buckets.md §1.5 记录过同类陷阱)。
package httpapi

import (
	"fmt"
	"log"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"

	"github.com/google/uuid"

	"zonevault/internal/files"
	"zonevault/internal/zonewrite"
)

// NewPublicMux 构建无认证的公开文件路由,和 NewMux 平级,由
// cmd/zonevaultd/main.go 单独注册到 "/public/files/" 前缀,不受
// requireAuthenticated 约束。
func NewPublicMux(filesService *files.Service, zoneWriteService *zonewrite.Service) http.Handler {
	s := &Server{Files: filesService, ZoneWrite: zoneWriteService}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /public/files/{id}", s.handlePublicFileContent)
	return mux
}

// handlePublicFileContent 不认证、不套用 /api/v1/ 那套 {error:{code,message}}
// JSON 信封——这条路由面向的是浏览器地址栏/<img>/CDN 回源,不是本项目自己的
// API 客户端(docs/slices/29-public-file-links.md §4.3)。{id} 不是合法数字、
// 不存在、指向文件夹、或未公开,统一按 files.Service.GetPublic 的约定返回
// 同一个 404,不区分(§1.6)。
func (s *Server) handlePublicFileContent(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	node, ferr := s.Files.GetPublic(r.Context(), id)
	if ferr != nil {
		http.NotFound(w, r)
		return
	}
	if node.ContentID == nil {
		// 理论上不会发生,道理同 handleDownloadFile:本包是 files 表唯一的
		// 写者,文件行创建时 ContentID 必然已知。
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	loc, found, avail, err := s.ZoneWrite.ResolveContent(r.Context(), *node.ContentID)
	if err != nil || !found {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !avail {
		http.Error(w, "content unavailable", http.StatusServiceUnavailable)
		return
	}

	// 图床场景要求浏览器能内联展示图片,不能像 handleDownloadFile 那样固定
	// application/octet-stream + attachment(docs/slices/29-public-file-links.md
	// §1.5):按文件名后缀猜真实 MIME 类型,猜不出时回退成二进制流。
	contentType := mime.TypeByExtension(filepath.Ext(node.Name))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename*=UTF-8''%s`, url.PathEscape(node.Name)))

	segReader := zonewrite.NewSegmentReader(loc.MountPoint, loc.Segments, loc.TotalLength)
	defer func() {
		if cerr := segReader.Close(); cerr != nil {
			log.Printf("httpapi: close segment reader for public file %s: %v", id, cerr)
		}
	}()
	http.ServeContent(w, r, "", node.ModifiedAt, segReader)
}
