// 本文件实现 docs/slices/08-file-browser.md §4 的一组文件管理占位接口,
// 以及切片 09(docs/slices/09-upload-cache.md)在此基础上接入的真实上传
// 缓存:/api/v1/files 及其子资源。鉴权用 requireAuthenticated——只要求会话
// 有效,不要求 is_admin,是 ZoneVault 第一组面向任意登录用户而不是管理员的
// 接口。docs/slices/16-defer-file-commit.md:上传接口不再同步创建 files
// 节点,只插一行 upload_tasks,节点在后台 worker 真正写完 zone 后才出现。
package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/files"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// codeContentUnavailable 是 docs/slices/10-zone-write.md §4.2 新增的下载
// 失败码,只在这个 handler 用,没有对应的业务包错误类型(不是
// files/uploadcache 包的既有错误,不复用它们的 Code* 常量)。
// docs/slices/16-defer-file-commit.md 删除了同批引入的 CONTENT_NOT_READY——
// 文件节点只要能被 Files.Get 到就已经是写完 zone 的,不再有"内容还没写完"
// 这个中间态。
const codeContentUnavailable = "CONTENT_UNAVAILABLE"

// previewMIMEByExt、previewTextExt 是文件预览白名单
// (docs/slices/35-file-preview.md §3.2/§4.1),前端在
// web-ui/src/pages/front/HomeShell.tsx 维护一份完全一致的副本，两处各自
// 维护、需要同步修改。html/htm/xhtml/svg 故意不在其中——inline 返回会被
// 浏览器当成可执行内容解析，存在越权风险，只能下载。
var previewMIMEByExt = map[string]string{
	"jpg": "image/jpeg", "jpeg": "image/jpeg", "png": "image/png", "gif": "image/gif",
	"webp": "image/webp", "bmp": "image/bmp", "ico": "image/x-icon",
	"mp4": "video/mp4", "webm": "video/webm",
	"mp3": "audio/mpeg", "wav": "audio/wav", "ogg": "audio/ogg", "m4a": "audio/mp4",
	"pdf": "application/pdf",
}

var previewTextExt = map[string]bool{
	"txt": true, "md": true, "log": true, "json": true, "csv": true, "yaml": true, "yml": true,
	"xml": true, "go": true, "py": true, "js": true, "ts": true, "java": true, "c": true, "cpp": true,
	"h": true, "sh": true, "conf": true, "toml": true, "css": true, "ini": true,
}

// previewContentType 返回 disposition=inline 请求下应该使用的
// Content-Type；ok=false 表示这个扩展名不在预览白名单里，调用方应该忽略
// inline 请求、按现状（application/octet-stream + attachment）返回——
// 即使前端存在 bug 对不可预览类型发起了 inline 请求，后端仍然拒绝把它当成
// 可执行内容 inline 返回，不依赖前端白名单作为唯一防线。文本类统一返回
// text/plain，不按 .js/.css/.xml 等细分，不给浏览器按脚本/样式表解析的
// 机会。
func previewContentType(name string) (contentType string, ok bool) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	if ext == "" {
		return "", false
	}
	if ct, found := previewMIMEByExt[ext]; found {
		return ct, true
	}
	if previewTextExt[ext] {
		return "text/plain; charset=utf-8", true
	}
	return "", false
}

// requireAuthenticated 校验请求带有效会话,不检查 is_admin——和
// requireAdmin/requireSuperAdmin(admin_handlers.go)共用同一次 CheckSession
// 查询,只是少一道权限判断。
func (s *Server) requireAuthenticated(w http.ResponseWriter, r *http.Request) (userID uuid.UUID, ok bool) {
	var token string
	if c, err := r.Cookie(cookieName); err == nil {
		token = c.Value
	}
	result, sessErr := s.Auth.CheckSession(r.Context(), token)
	if sessErr != nil {
		status, message := mapSessionError(sessErr)
		writeError(w, status, sessErr.Code, message, time.Time{})
		return uuid.UUID{}, false
	}
	if result.MustChangePassword {
		writePasswordResetRequired(w)
		return uuid.UUID{}, false
	}
	return result.UserID, true
}

// parseFilePathID 和 device_handlers.go 的 parseDevicePathID 是同一个思路:
// 找不到时映射的错误码换成 files.CodeNotFound——一个不是合法 UUID 的 id 必然
// 查不到任何行,没必要单独区分成 400。
func parseFilePathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, files.CodeNotFound, "找不到指定的文件或文件夹", time.Time{})
		return uuid.UUID{}, false
	}
	return id, true
}

// parseOptionalParentID 解析可选的 ?parentId= 查询参数;省略或空字符串表示
// 根目录(nil)。
func parseOptionalParentID(w http.ResponseWriter, r *http.Request) (*uuid.UUID, bool) {
	raw := r.URL.Query().Get("parentId")
	if raw == "" {
		return nil, true
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "parentId 不是合法的 UUID", time.Time{})
		return nil, false
	}
	return &id, true
}

// shareResponse 是 §3.3 的 share 字段形状,未分享/文件夹/分享已过期时整个
// fileNodeResponse.Share 是 nil,不是这个结构体内部某个字段为零值。
type shareResponse struct {
	URL       string     `json:"url"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

type fileNodeResponse struct {
	ID         uuid.UUID      `json:"id"`
	Name       string         `json:"name"`
	Type       string         `json:"type"`
	SizeBytes  int64          `json:"sizeBytes"`
	ModifiedAt string         `json:"modifiedAt"`
	Share      *shareResponse `json:"share"`
}

// toFileNodeResponse 把一个已经落库的节点(文件夹,或已经写完 zone 的文件)
// 转成响应体形状。docs/slices/16-defer-file-commit.md 删除了切片 10 引入的
// status 字段——文件节点不再有"还没写完"的中间态,能查到就是完整的。
// docs/slices/33-file-share-links.md §3.3:未分享、分享已过期是 nil;url
// 由后端按请求的 scheme/host 拼出完整地址,前端不需要知道 /public/s/、
// /shared/ 这些路径前缀。过期判定用 filesSvc.Clock() 而不是 time.Now(),
// 这样测试注入的固定时钟在这里也生效。
func toFileNodeResponse(r *http.Request, filesSvc *files.Service, n files.Node) fileNodeResponse {
	resp := fileNodeResponse{
		ID:         n.ID,
		Name:       n.Name,
		Type:       string(n.Type),
		SizeBytes:  n.SizeBytes,
		ModifiedAt: n.ModifiedAt.UTC().Format(time.RFC3339),
	}
	if share := n.ActiveShare(filesSvc.Clock()); share != nil {
		resp.Share = &shareResponse{URL: shareURL(r, share.Token, n.Type), ExpiresAt: share.ExpiresAt}
	}
	return resp
}

// shareURL 拼出分享链接的完整地址(docs/slices/34-folder-share-links.md
// §3.3):文件指向 GET /public/s/{token} 本身(内容直出,能贴图床);文件夹
// 指向 GET /shared/{token} 这个前端浏览页面(不是内容本身)。docs/DEPLOYMENT.md
// 记录过"本项目不做 TLS,部署在不受信任网络时由运维自己在前面加反向代理终结
// TLS"是已确认的产品决策——这种部署下 zonevaultd 收到的始终是明文 HTTP,
// 只能靠反向代理转发的 X-Forwarded-Proto 才能拼出正确的 https 外部地址,
// 否则生成的分享链接会带错 scheme。Host 不需要同样处理:反向代理默认原样
// 转发客户端的 Host 头,r.Host 已经是外部可见的域名。
func shareURL(r *http.Request, token string, nodeType files.NodeType) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	if nodeType == files.TypeFolder {
		return fmt.Sprintf("%s://%s/shared/%s", scheme, r.Host, token)
	}
	return fmt.Sprintf("%s://%s/public/s/%s", scheme, r.Host, token)
}

// uploadAcceptedResponse 是 handleUploadFile/handleUploadCommit 的成功响应
// (docs/slices/16-defer-file-commit.md §4):这一刻还没有真正的 files
// 节点——只是回显请求参数,确认"已经排队等待写入",不冒充一个已创建的节点。
type uploadAcceptedResponse struct {
	Name      string     `json:"name"`
	ParentID  *uuid.UUID `json:"parentId"`
	SizeBytes int64      `json:"sizeBytes"`
}

type folderRefResponse struct {
	ID       uuid.UUID  `json:"id"`
	Name     string     `json:"name"`
	ParentID *uuid.UUID `json:"parentId"`
}

type listFilesResponse struct {
	Folder *folderRefResponse `json:"folder"`
	Items  []fileNodeResponse `json:"items"`
	Total  int                `json:"total"`
}

// handleListFiles 实现 §4.1 GET /api/v1/files。docs/slices/20-file-list-pagination.md
// §4:page/pageSize 都是可选查询参数,不是合法数字时和缺省视同(strconv.Atoi
// 失败返回 0,交给 ListChildren 按"<=0"的规则处理),和 handleListUsers
// (admin_handlers.go)同一套惯例,不单独报 400。search/type/sortBy/sortDir
// 是切片 42(docs/slices/42-file-list-search-sort-filter.md §4)新增,同样
// 全部可选、不认识的值一律交给 ListChildren 按默认值处理,不单独报 400。
func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	parentID, ok := parseOptionalParentID(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("pageSize"))

	folder, items, total, ferr := s.Files.ListChildren(r.Context(), userID, parentID, files.ListChildrenParams{
		Page:     page,
		PageSize: pageSize,
		Search:   q.Get("search"),
		Type:     q.Get("type"),
		SortBy:   q.Get("sortBy"),
		SortDir:  q.Get("sortDir"),
	})
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	resp := listFilesResponse{Items: make([]fileNodeResponse, len(items)), Total: total}
	if folder != nil {
		resp.Folder = &folderRefResponse{ID: folder.ID, Name: folder.Name, ParentID: folder.ParentID}
	}
	for i, it := range items {
		resp.Items[i] = toFileNodeResponse(r, s.Files, it)
	}
	writeJSON(w, http.StatusOK, resp)
}

// globalSearchResultResponse 是切片 43(docs/slices/43-global-file-search.md §4)
// 全局搜索一条命中项的响应形状。不复用 fileNodeResponse——下拉面板不展示大小/
// 修改时间/分享状态,没必要带上这些字段。
type globalSearchResultResponse struct {
	ID       uuid.UUID  `json:"id"`
	Name     string     `json:"name"`
	Type     string     `json:"type"`
	ParentID *uuid.UUID `json:"parentId"`
	Path     string     `json:"path"`
}

type globalSearchResponse struct {
	Items []globalSearchResultResponse `json:"items"`
	Total int                          `json:"total"`
}

// handleSearchFiles 实现 §4 GET /api/v1/files/search(docs/slices/
// 43-global-file-search.md):跨目录按名称搜索这个用户名下全部存活节点,不分页,
// 最多返回 files.GlobalSearchLimit 条,total 是未截断的真实命中数。q 省略或
// trim 后为空时 files.SearchNodes 直接返回空结果,不单独报 400。
func (s *Server) handleSearchFiles(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	items, total := s.Files.SearchNodes(r.Context(), userID, r.URL.Query().Get("q"))
	resp := globalSearchResponse{Items: make([]globalSearchResultResponse, len(items)), Total: total}
	for i, it := range items {
		resp.Items[i] = globalSearchResultResponse{
			ID:       it.Node.ID,
			Name:     it.Node.Name,
			Type:     string(it.Node.Type),
			ParentID: it.Node.ParentID,
			Path:     it.Path,
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

type userStatsResponse struct {
	UsedBytes uint64 `json:"usedBytes"`
}

// handleUserStats 实现 §4 GET /api/v1/files/stats(docs/slices/
// 44-storage-stats-and-trash-retention.md):只返回当前登录用户自己的存储用量,
// 不接受任何查询参数、不能查别人。
func (s *Server) handleUserStats(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	st := s.Files.UserStats(r.Context(), userID)
	writeJSON(w, http.StatusOK, userStatsResponse{UsedBytes: st.LogicalBytes})
}

type createFolderRequest struct {
	ParentID *uuid.UUID `json:"parentId"`
	Name     string     `json:"name"`
}

// handleCreateFolder 实现 §4.2 POST /api/v1/files/folders。
func (s *Server) handleCreateFolder(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	var req createFolderRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	node, ferr := s.Files.CreateFolder(r.Context(), userID, req.ParentID, req.Name)
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusCreated, toFileNodeResponse(r, s.Files, node))
}

// handleUploadFile 实现 docs/slices/09-upload-cache.md §4.2 POST
// /api/v1/files/upload。请求体按标准 multipart/form-data 流式处理:用
// r.MultipartReader() 而不是 r.ParseMultipartForm/r.FormFile,这样才能在
// 准入控制通过后把字节边收边写进 UploadCache 管理的缓存目录。字段顺序有
// 要求:`sha256`、`parentId` 必须排在 `file` 之前,流式解析器不能回看
// (§4.2)。
func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}

	if r.ContentLength <= 0 {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求缺少 Content-Length", time.Time{})
		return
	}
	release, ok := s.UploadCache.Reserve(uint64(r.ContentLength))
	if !ok {
		writeError(w, http.StatusServiceUnavailable, uploadcache.CodeCacheBusy, "系统繁忙，请稍后重试", time.Time{})
		return
	}
	var actualSize uint64 // 除非落盘成功,否则保持 0——准入配额按真实占用核销(决策 3/§3.2)
	defer func() { release(actualSize) }()

	reader, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求不是合法的 multipart/form-data", time.Time{})
		return
	}

	var parentID *uuid.UUID
	var declaredSHA256 string
	var fileName string
	var tmpPath string
	// 请求持有暂存文件直到提交；任何后续解析、校验或取消都必须收尾。
	defer func() {
		if tmpPath != "" {
			s.UploadCache.DiscardStaged(tmpPath)
		}
	}()
	foundFile := false

	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求不是合法的 multipart/form-data", time.Time{})
			return
		}
		switch part.FormName() {
		case "sha256":
			buf, _ := io.ReadAll(io.LimitReader(part, 128))
			declaredSHA256 = string(buf)
		case "parentId":
			buf, _ := io.ReadAll(io.LimitReader(part, 64))
			if val := string(buf); val != "" {
				id, perr := uuid.Parse(val)
				if perr != nil {
					part.Close()
					writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "parentId 不是合法的 UUID", time.Time{})
					return
				}
				parentID = &id
			}
		case "file":
			if foundFile {
				part.Close()
				writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求只能包含一个 file 字段", time.Time{})
				return
			}
			if !uploadcache.ValidSHA256(declaredSHA256) {
				part.Close()
				writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "缺少合法的 sha256 字段（必须排在 file 之前发送）", time.Time{})
				return
			}
			fileName = part.FileName()
			tp, serverSHA256, _, _, serr := s.UploadCache.StageFile(part, uint64(r.ContentLength))
			part.Close()
			if serr != nil {
				status := http.StatusInternalServerError
				if errors.Is(serr, uploadcache.ErrSizeExceeded) {
					status = http.StatusBadRequest
				}
				writeError(w, status, files.CodeInvalidRequest, "读取上传内容失败", time.Time{})
				return
			}
			if serverSHA256 != declaredSHA256 {
				s.UploadCache.DiscardStaged(tp)
				writeError(w, http.StatusUnprocessableEntity, uploadcache.CodeChecksumMismatch, "内容校验失败，请重新上传", time.Time{})
				return
			}
			tmpPath = tp
			foundFile = true
			continue // StageFile 已经消费并关闭了 part,跳过循环末尾的 part.Close()
		}
		part.Close()
	}

	if !foundFile {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "缺少 file 字段", time.Time{})
		return
	}

	// docs/slices/16-defer-file-commit.md §3.2:上传阶段只做前置校验(目标
	// 目录存在、当前树里没有同名节点、没有其它任务已经排队去同一个虚拟
	// 路径),不再同步创建 files 节点——真正的节点由后台 worker 在字节写完
	// zone 之后才创建(§3.3)。
	targetPath, ferr := s.Files.TargetAvailable(r.Context(), userID, parentID, fileName)
	if ferr != nil {
		s.UploadCache.DiscardStaged(tmpPath)
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	queued, err := s.UploadCache.PathQueued(r.Context(), userID, targetPath)
	if err != nil {
		s.UploadCache.DiscardStaged(tmpPath)
		writeError(w, http.StatusInternalServerError, files.CodeInternal, "服务器内部错误，请稍后重试", time.Time{})
		return
	}
	if queued {
		s.UploadCache.DiscardStaged(tmpPath)
		writeError(w, http.StatusConflict, files.CodeDuplicateName, "该目录下已存在同名文件或文件夹", time.Time{})
		return
	}

	alreadyExisted, err := s.UploadCache.CommitStaged(tmpPath, declaredSHA256, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, files.CodeInvalidRequest, "保存上传内容失败", time.Time{})
		return
	}
	stagedSize, _ := s.UploadCache.StagedSize(declaredSHA256, userID)
	if !alreadyExisted {
		actualSize = stagedSize // 新的物理字节,计入准入配额;命中去重则保持 0
	}

	if err := s.UploadCache.InsertTask(r.Context(), uploadcache.Task{
		UserID: userID, SHA256: declaredSHA256, Path: targetPath, SizeBytes: stagedSize,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, files.CodeInvalidRequest, "记录上传任务失败", time.Time{})
		return
	}
	writeJSON(w, http.StatusAccepted, uploadAcceptedResponse{Name: fileName, ParentID: parentID, SizeBytes: int64(stagedSize)})
}

type uploadCommitRequest struct {
	SHA256   string     `json:"sha256"`
	ParentID *uuid.UUID `json:"parentId"`
	Name     string     `json:"name"`
}

// handleUploadCommit 实现 docs/slices/09-upload-cache.md §4.1 POST
// /api/v1/files/upload/commit——免传快速路径:客户端已经在本地算出
// sha256,先试探这个用户是否已经在缓存里有这份内容,命中就不需要真的传一个
// 字节。
func (s *Server) handleUploadCommit(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	var req uploadCommitRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	if !uploadcache.ValidSHA256(req.SHA256) {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "sha256 格式不正确", time.Time{})
		return
	}

	size, ok := s.UploadCache.StagedSize(req.SHA256, userID)
	if !ok {
		writeError(w, http.StatusNotFound, uploadcache.CodeCacheMiss, "没有找到可以免传的内容", time.Time{})
		return
	}

	targetPath, ferr := s.Files.TargetAvailable(r.Context(), userID, req.ParentID, req.Name)
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	queued, err := s.UploadCache.PathQueued(r.Context(), userID, targetPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, files.CodeInternal, "服务器内部错误，请稍后重试", time.Time{})
		return
	}
	if queued {
		writeError(w, http.StatusConflict, files.CodeDuplicateName, "该目录下已存在同名文件或文件夹", time.Time{})
		return
	}
	if err := s.UploadCache.InsertTask(r.Context(), uploadcache.Task{
		UserID: userID, SHA256: req.SHA256, Path: targetPath, SizeBytes: size,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, files.CodeInvalidRequest, "记录上传任务失败", time.Time{})
		return
	}
	writeJSON(w, http.StatusAccepted, uploadAcceptedResponse{Name: req.Name, ParentID: req.ParentID, SizeBytes: int64(size)})
}

// handleDownloadFile 实现 docs/slices/10-zone-write.md §4.2 GET
// /api/v1/files/{id}/content,按 docs/slices/16-defer-file-commit.md §4 简化:
// 不再读本地上传缓存目录,按 ContentID 从真实 zone 里读字节。能被
// Files.Get 到的文件节点必然已经写完 zone(不存在中间态),不再需要判断
// "内容还没写完"。docs/slices/28-range-reads.md:支持 Range/If-Range 等条件
// 请求头,把内容包成 zonewrite.SegmentReader 交给标准库
// net/http.ServeContent,206/416/304/412 全部由标准库处理。
func (s *Server) handleDownloadFile(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseFilePathID(w, r)
	if !ok {
		return
	}
	node, ferr := s.Files.Get(r.Context(), userID, id)
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	if node.ContentID == nil {
		// 理论上不会发生:本包是 files 表唯一的写者,文件行创建时 ContentID
		// 必然已知(docs/slices/16-defer-file-commit.md §3.1)。如实报内部
		// 错误,不当成用户可预期的失败。
		writeError(w, http.StatusInternalServerError, files.CodeInternal, "无法读取文件内容", time.Time{})
		return
	}

	loc, found, avail, err := s.ZoneWrite.ResolveContent(r.Context(), *node.ContentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, files.CodeInternal, "无法读取文件内容", time.Time{})
		return
	}
	if !found {
		// 内部状态不一致(files 行指向的 content_id 已经不存在)理论上不会
		// 发生——本轮没有任何路径会删除已经 committed 的 zone_contents 行。
		writeError(w, http.StatusInternalServerError, files.CodeInternal, "无法读取文件内容", time.Time{})
		return
	}
	if !avail {
		writeError(w, http.StatusServiceUnavailable, codeContentUnavailable, "内容所在的存储设备当前不可用，请稍后重试", time.Time{})
		return
	}

	// 中文文件名通过 RFC 5987 的 filename* 传递,ASCII 的 filename 作为老浏览器
	// 兜底,两者都指向同一个名字。disposition=inline 是切片 35 新增的预览
	// 请求方式：只有命中预览白名单的扩展名才会真的按 inline + 真实类型
	// 返回，否则忽略这个参数、保持现状（下载）不变。
	contentType := "application/octet-stream"
	disposition := "attachment"
	if r.URL.Query().Get("disposition") == "inline" {
		if ct, ok := previewContentType(node.Name); ok {
			contentType = ct
			disposition = "inline"
		}
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="download"; filename*=UTF-8''%s`, disposition, url.PathEscape(node.Name)))
	// ETag 是内容 md5 的强校验器,和 S3 端点(internal/s3api/objects.go 的
	// serveObjectContent)取同一个值、同一条"md5 为空(历史内容)就不设头"的
	// 规则,让同一份内容从两个入口拿到的实体标签一致(docs/slices/
	// 52-web-download-etag.md §1 决策 1)。设了它之后 ServeContent 才能真的
	// 处理 If-None-Match/If-Match,以及实体标签形式的 If-Range。预览
	// (?disposition=inline)和下载共用这一个值:两者是不同的 URL,缓存与条件
	// 请求都按完整 URL 键控(同文档决策 2)。
	if loc.MD5Hex != "" {
		w.Header().Set("ETag", `"`+loc.MD5Hex+`"`)
	}
	segReader := zonewrite.NewSegmentReader(loc.MountPoint, loc.Segments, loc.TotalLength)
	defer func() {
		if cerr := segReader.Close(); cerr != nil {
			log.Printf("httpapi: close segment reader for file %s: %v", id, cerr)
		}
	}()
	http.ServeContent(w, r, "", node.ModifiedAt, segReader)
}

type moveFileRequest struct {
	Name     string     `json:"name"`
	ParentID *uuid.UUID `json:"parentId"`
}

// handleMoveFile 实现 §4.5 POST /api/v1/files/{id}/move。
func (s *Server) handleMoveFile(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseFilePathID(w, r)
	if !ok {
		return
	}
	var req moveFileRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	node, ferr := s.Files.Move(r.Context(), userID, id, req.Name, req.ParentID)
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, toFileNodeResponse(r, s.Files, node))
}

// setShareRequest 是 §4.1 的请求体,请求体本身可选(省略/`{}`/`expiresAt`
// 为 `null` 都表示永久有效)。
type setShareRequest struct {
	ExpiresAt *time.Time `json:"expiresAt"`
}

// handleSetShare 实现 docs/slices/33-file-share-links.md §4.1
// POST /api/v1/files/{id}/share(生成或重新生成分享链接,替代切片 29 的
// "开启公开")。{id} 可以是文件也可以是文件夹(docs/slices/
// 34-folder-share-links.md §3.1/§4.2),文件夹是桶根目录时 s.Files.SetShare
// 会返回 CodeFolderBoundAsBucket,走下面的 mapFilesError 报 400。
func (s *Server) handleSetShare(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseFilePathID(w, r)
	if !ok {
		return
	}
	var req setShareRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil && err != io.EOF {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	node, ferr := s.Files.SetShare(r.Context(), userID, id, req.ExpiresAt)
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, toFileNodeResponse(r, s.Files, node))
}

// handleRevokeShare 实现 §4.2 DELETE /api/v1/files/{id}/share(取消分享,
// 替代切片 29 的"取消公开")。
func (s *Server) handleRevokeShare(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseFilePathID(w, r)
	if !ok {
		return
	}
	if ferr := s.Files.RevokeShare(r.Context(), userID, id); ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDeleteFile 实现 §4.6 DELETE /api/v1/files/{id}。
// docs/slices/23-recycle-bin.md §4:Service 层已经从物理删除改成软删除
// (移入回收站),这里的响应形状不变——仍然是 204,不回显节点,调用方无需
// 感知这个变化。
func (s *Server) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseFilePathID(w, r)
	if !ok {
		return
	}
	if ferr := s.Files.Delete(r.Context(), userID, id); ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type batchMoveRequest struct {
	IDs      []uuid.UUID `json:"ids"`
	ParentID *uuid.UUID  `json:"parentId"`
}

// handleBatchMoveFiles 实现 docs/slices/22-batch-file-operations.md §4.1
// POST /api/v1/files/batch/move。DUPLICATE_NAME 这一支不走 mapFilesError 的
// 通用文案——批量场景下"该目录下已存在同名文件或文件夹"不足以让用户知道是
// 哪一项冲突,这里用 files.Error.ConflictName 拼出具体文件名,是批量接口
// 独有的行为,不改动单条目 Move 的既有文案。
func (s *Server) handleBatchMoveFiles(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	var req batchMoveRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	nodes, ferr := s.Files.BatchMove(r.Context(), userID, req.IDs, req.ParentID)
	if ferr != nil {
		if ferr.Code == files.CodeDuplicateName && ferr.ConflictName != "" {
			writeError(w, http.StatusConflict, ferr.Code,
				fmt.Sprintf("目标位置已存在同名文件或文件夹（%s）", ferr.ConflictName), time.Time{})
			return
		}
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	resp := make([]fileNodeResponse, len(nodes))
	for i, n := range nodes {
		resp[i] = toFileNodeResponse(r, s.Files, n)
	}
	writeJSON(w, http.StatusOK, resp)
}

type batchDeleteRequest struct {
	IDs []uuid.UUID `json:"ids"`
}

// handleBatchDeleteFiles 实现 §4.2 POST /api/v1/files/batch/delete。
// docs/slices/23-recycle-bin.md §4:和单条删除一样,Service 层已经改成软
// 删除,响应形状不变。
func (s *Server) handleBatchDeleteFiles(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	var req batchDeleteRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	if ferr := s.Files.BatchDelete(r.Context(), userID, req.IDs); ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type trashEntryResponse struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	Type       string    `json:"type"`
	SizeBytes  int64     `json:"sizeBytes"`
	ModifiedAt string    `json:"modifiedAt"`
	DeletedAt  string    `json:"deletedAt"`
	ParentPath string    `json:"parentPath"`
}

func toTrashEntryResponse(e files.TrashEntry) trashEntryResponse {
	return trashEntryResponse{
		ID:         e.ID,
		Name:       e.Name,
		Type:       string(e.Type),
		SizeBytes:  e.SizeBytes,
		ModifiedAt: e.ModifiedAt.UTC().Format(time.RFC3339),
		DeletedAt:  e.DeletedAt.UTC().Format(time.RFC3339),
		ParentPath: e.ParentPath,
	}
}

type listTrashResponse struct {
	Items []trashEntryResponse `json:"items"`
	Total int                  `json:"total"`
}

// handleListTrash 实现 docs/slices/23-recycle-bin.md §4 GET
// /api/v1/files/trash。page/pageSize 的容错规则和 handleListFiles 一致。
func (s *Server) handleListTrash(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("pageSize"))

	items, total, ferr := s.Files.ListTrash(r.Context(), userID, files.ListTrashParams{
		Page:     page,
		PageSize: pageSize,
	})
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	resp := listTrashResponse{Items: make([]trashEntryResponse, len(items)), Total: total}
	for i, it := range items {
		resp.Items[i] = toTrashEntryResponse(it)
	}
	writeJSON(w, http.StatusOK, resp)
}

type trashIDsRequest struct {
	IDs []uuid.UUID `json:"ids"`
}

// handleRestoreFiles 实现 docs/slices/23-recycle-bin.md §4 POST
// /api/v1/files/trash/restore。DUPLICATE_NAME 复用 handleBatchMoveFiles 那套
// 携带具体文件名的文案——同样是批量操作,同样的理由。
func (s *Server) handleRestoreFiles(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	var req trashIDsRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	nodes, ferr := s.Files.Restore(r.Context(), userID, req.IDs)
	if ferr != nil {
		if ferr.Code == files.CodeDuplicateName && ferr.ConflictName != "" {
			writeError(w, http.StatusConflict, ferr.Code,
				fmt.Sprintf("原位置已存在同名文件或文件夹（%s）", ferr.ConflictName), time.Time{})
			return
		}
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	resp := make([]fileNodeResponse, len(nodes))
	for i, n := range nodes {
		resp[i] = toFileNodeResponse(r, s.Files, n)
	}
	writeJSON(w, http.StatusOK, resp)
}

// handlePurgeFiles 实现 docs/slices/23-recycle-bin.md §4 POST
// /api/v1/files/trash/purge:彻底删除回收站里的指定项。
func (s *Server) handlePurgeFiles(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	var req trashIDsRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	if ferr := s.Files.PurgeDeleted(r.Context(), userID, req.IDs); ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleEmptyTrash 实现 docs/slices/23-recycle-bin.md §4 POST
// /api/v1/files/trash/empty:清空当前用户的整个回收站,没有请求体。
func (s *Server) handleEmptyTrash(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	if ferr := s.Files.EmptyTrash(r.Context(), userID); ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func mapFilesError(e *files.Error) (status int, message string) {
	switch e.Code {
	case files.CodeInvalidRequest:
		return http.StatusBadRequest, "请求参数不正确"
	case files.CodeNotFound:
		return http.StatusNotFound, "找不到指定的文件或文件夹"
	case files.CodeParentNotFound:
		return http.StatusNotFound, "找不到目标目录"
	case files.CodeDuplicateName:
		return http.StatusConflict, "该目录下已存在同名文件或文件夹"
	case files.CodeCannotMoveIntoDescendant:
		return http.StatusConflict, "不能把文件夹移动到它自己的子目录下"
	case files.CodeFolderBoundAsBucket:
		return http.StatusBadRequest, "这个文件夹已绑定为存储桶的根目录，不支持这个操作"
	default:
		return http.StatusInternalServerError, "服务器内部错误，请稍后重试"
	}
}
