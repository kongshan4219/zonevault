// 本文件实现无认证的分享内容路由 GET /public/s/{token}[/{path...}]:切片 33
// (docs/slices/33-file-share-links.md §4.3)只处理单文件分享,本文件按切片
// 34(docs/slices/34-folder-share-links.md §4.1)扩展成"目标是文件就返回
// 字节流、目标是文件夹就返回这一层的目录清单 JSON"。这条路由刻意不挂在
// NewMux 返回的 /api/v1/ 子树里——那棵子树整体会被 cmd/zonevaultd/main.go
// 挂到 "/api/v1/" 前缀下,挂在里面的路由实际地址会变成
// "/api/v1/public/s/{token}",不是预期的顶级路径(docs/slices/
// 25-s3-endpoint-and-buckets.md §1.5 记录过同类陷阱)。
package httpapi

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"zonevault/internal/files"
	"zonevault/internal/zonewrite"
)

// NewPublicMux 构建无认证的分享内容路由,和 NewMux 平级,由
// cmd/zonevaultd/main.go 单独注册到 "/public/s/" 前缀,不受
// requireAuthenticated 约束。裸 token(没有更深路径)和带路径两条 pattern
// 都要注册——Go 的 {path...} 通配段不匹配"没有多余路径"的裸 {token} 请求。
func NewPublicMux(filesService *files.Service, zoneWriteService *zonewrite.Service) http.Handler {
	s := &Server{Files: filesService, ZoneWrite: zoneWriteService}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /public/s/{token}", s.handlePublicShared)
	mux.HandleFunc("GET /public/s/{token}/{path...}", s.handlePublicShared)
	return mux
}

// sharedItemResponse 是目录清单 JSON 里的一条子节点(docs/slices/
// 34-folder-share-links.md §4.1)。只有名字/类型,文件夹再补大小/修改时间
// ——不回传内部 id,访问者的整个导航过程只按名字走(ResolveSharedPath),
// 没有理由把内部 UUID 暴露出去。
type sharedItemResponse struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	SizeBytes  int64  `json:"sizeBytes,omitempty"`
	ModifiedAt string `json:"modifiedAt,omitempty"`
}

// sharedFolderResponse 的 RootName 是分享根目录(token 本身对应的那个节点)
// 的真实名字,不是当前这一层的名字——分享根目录的名字不会出现在 URL 路径里
// (路径只由"往下钻"的子节点名字组成),前端拼面包屑"根目录名 / .../ 当前
// 目录名"要靠这个字段,不然进了子文件夹之后就无从得知根目录本来叫什么。
type sharedFolderResponse struct {
	RootName string               `json:"rootName"`
	Name     string               `json:"name"`
	Items    []sharedItemResponse `json:"items"`
}

// handlePublicShared 不认证、不套用 /api/v1/ 那套 {error:{code,message}}
// JSON 信封——这条路由面向的是浏览器地址栏/<img>/CDN 回源/前端的目录浏览页
// (docs/slices/29-public-file-links.md §4.3、docs/slices/
// 34-folder-share-links.md §4.1,行为沿用)。token 不存在、路径中任意一段
// 找不到、分享已过期,统一按 files.Service.ResolveSharedPath 的约定返回
// 同一个 404,不区分。
func (s *Server) handlePublicShared(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	segments := splitSharedPath(r.PathValue("path"))

	root, target, ferr := s.Files.ResolveSharedPath(r.Context(), token, segments)
	if ferr != nil {
		http.NotFound(w, r)
		return
	}

	if target.Type == files.TypeFolder {
		s.writeSharedFolderListing(w, r, root, target)
		return
	}
	s.writeSharedFileContent(w, r, target)
}

// splitSharedPath 把 {path...} 通配段切成按名字下钻的分段,和
// Service.ResolvePath 已有的分段规则保持一致,不重新发明一套。
func splitSharedPath(path string) []string {
	trimmed := strings.TrimPrefix(path, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

func (s *Server) writeSharedFolderListing(w http.ResponseWriter, r *http.Request, root, folder files.Node) {
	_, children, _, ferr := s.Files.ListChildren(r.Context(), folder.OwnerID, &folder.ID, files.ListChildrenParams{})
	if ferr != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	items := make([]sharedItemResponse, 0, len(children))
	for _, n := range children {
		item := sharedItemResponse{Name: n.Name, Type: string(n.Type)}
		if n.Type == files.TypeFile {
			item.SizeBytes = n.SizeBytes
			item.ModifiedAt = n.ModifiedAt.UTC().Format(time.RFC3339)
		}
		items = append(items, item)
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(sharedFolderResponse{RootName: root.Name, Name: folder.Name, Items: items})
}

func (s *Server) writeSharedFileContent(w http.ResponseWriter, r *http.Request, node files.Node) {
	if node.ContentID == nil {
		// 理论上不会发生,道理同 handleDownloadFile:本包是 files 表唯一的
		// 写者,文件行创建时 ContentID 必然已知。
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	release, err := s.ZoneWrite.AcquireContentRead(r.Context())
	if err != nil {
		return
	}
	defer release()
	loc, found, avail, err := s.ZoneWrite.ResolveContent(r.Context(), *node.ContentID)
	if err != nil || !found {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !avail {
		http.Error(w, "content unavailable", http.StatusServiceUnavailable)
		return
	}

	// 图床场景要求浏览器能内联展示图片,不能像 handleDownloadFile 默认那样固定
	// application/octet-stream + attachment(docs/slices/29-public-file-links.md
	// §1.5)。但只对预览白名单(file_handlers.go 的 previewContentType,和
	// docs/slices/35-file-preview.md §3.2/§4.1 是同一张表)里的类型才用真实
	// MIME + inline——这条路由本身不需要登录就能访问,如果对 html/svg 这类
	// 文件也不加区分地按真实 MIME inline 返回,浏览器会把它们当成可执行文档
	// 解析,访问者(包括点开链接的登录用户)的浏览器会在 ZoneVault 自己的
	// Origin 下执行分享者上传的任意脚本,存在越权调用同源接口的风险——
	// 这是切片 35 处理认证态预览时发现、回头一并修的历史缺口(fix/
	// shared-content-inline-mime-whitelist,和切片 29/33/34 本身的分享语义
	// 无关,不改分享的生成/撤销/过期逻辑)。未命中白名单的一律回退成
	// application/octet-stream + attachment,只能下载,不再无差别 inline。
	contentType := "application/octet-stream"
	disposition := "attachment"
	if ct, ok := previewContentType(node.Name); ok {
		contentType = ct
		disposition = "inline"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename*=UTF-8''%s`, disposition, url.PathEscape(node.Name)))
	// ETag 的取值与"md5 为空就不设头"的规则和 docs/HTTP_API.md §7.5 的 Web
	// 下载、S3 端点完全一致,理由见 docs/slices/52-web-download-etag.md §1
	// 决策 1。分享链接是图床/外链场景,重复访问最多,拿到 304 的收益也最大。
	if loc.MD5Hex != "" {
		w.Header().Set("ETag", `"`+loc.MD5Hex+`"`)
	}

	segReader := zonewrite.NewSegmentReaderContext(r.Context(), loc.MountPoint, loc.Segments, loc.TotalLength)
	defer func() {
		if cerr := segReader.Close(); cerr != nil {
			log.Printf("httpapi: close segment reader for shared file %s: %v", node.ID, cerr)
		}
	}()
	http.ServeContent(w, r, "", node.ModifiedAt, segReader)
}
