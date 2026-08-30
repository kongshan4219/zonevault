// 本文件实现 docs/slices/08-file-browser.md §4 的一组文件管理占位接口,
// 以及切片 09(docs/slices/09-upload-cache.md)在此基础上接入的真实上传
// 缓存:/api/v1/files 及其子资源。鉴权用 requireAuthenticated——只要求会话
// 有效,不要求 is_admin,是 ZoneVault 第一组面向任意登录用户而不是管理员的
// 接口。
package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"zonevault/internal/files"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// 下面两个是 docs/slices/10-zone-write.md §4.2 新增的下载失败码,只在这个
// handler 用,没有对应的业务包错误类型(不是 files/uploadcache 包的既有
// 错误,不复用它们的 Code* 常量)。
const (
	codeContentNotReady    = "CONTENT_NOT_READY"
	codeContentUnavailable = "CONTENT_UNAVAILABLE"
)

// requireAuthenticated 校验请求带有效会话,不检查 is_admin——和
// requireAdmin/requireSuperAdmin(admin_handlers.go)共用同一次 CheckSession
// 查询,只是少一道权限判断。
func (s *Server) requireAuthenticated(w http.ResponseWriter, r *http.Request) (userID uint64, ok bool) {
	var token string
	if c, err := r.Cookie(cookieName); err == nil {
		token = c.Value
	}
	result, sessErr := s.Auth.CheckSession(r.Context(), token)
	if sessErr != nil {
		status, message := mapSessionError(sessErr)
		writeError(w, status, sessErr.Code, message, time.Time{})
		return 0, false
	}
	return result.UserID, true
}

// parseFilePathID 和 device_handlers.go 的 parseDevicePathID 是同一个思路:
// 找不到时映射的错误码换成 files.CodeNotFound——一个不是合法数字的 id 必然
// 查不到任何行,没必要单独区分成 400。
func parseFilePathID(w http.ResponseWriter, r *http.Request) (uint64, bool) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, files.CodeNotFound, "找不到指定的文件或文件夹", time.Time{})
		return 0, false
	}
	return id, true
}

// parseOptionalParentID 解析可选的 ?parentId= 查询参数;省略或空字符串表示
// 根目录(nil)。
func parseOptionalParentID(w http.ResponseWriter, r *http.Request) (*uint64, bool) {
	raw := r.URL.Query().Get("parentId")
	if raw == "" {
		return nil, true
	}
	id, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "parentId 不是合法的数字", time.Time{})
		return nil, false
	}
	return &id, true
}

type fileNodeResponse struct {
	ID         uint64  `json:"id"`
	Name       string  `json:"name"`
	Type       string  `json:"type"`
	SizeBytes  int64   `json:"sizeBytes"`
	ModifiedAt string  `json:"modifiedAt"`
	Status     *string `json:"status,omitempty"`
}

// toFileNodeResponse 实现 docs/slices/10-zone-write.md §4.1:status 只有
// type=="file" 的条目才带,文件夹这个键完全不出现(不是 null)。
func toFileNodeResponse(n files.Node) fileNodeResponse {
	resp := fileNodeResponse{
		ID:         n.ID,
		Name:       n.Name,
		Type:       string(n.Type),
		SizeBytes:  n.SizeBytes,
		ModifiedAt: n.ModifiedAt.UTC().Format(time.RFC3339),
	}
	if n.Type == files.TypeFile {
		status := string(n.Status)
		resp.Status = &status
	}
	return resp
}

type folderRefResponse struct {
	ID       uint64  `json:"id"`
	Name     string  `json:"name"`
	ParentID *uint64 `json:"parentId"`
}

type listFilesResponse struct {
	Folder *folderRefResponse `json:"folder"`
	Items  []fileNodeResponse `json:"items"`
}

// handleListFiles 实现 §4.1 GET /api/v1/files。
func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	parentID, ok := parseOptionalParentID(w, r)
	if !ok {
		return
	}
	folder, items, ferr := s.Files.ListChildren(r.Context(), userID, parentID)
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	resp := listFilesResponse{Items: make([]fileNodeResponse, len(items))}
	if folder != nil {
		resp.Folder = &folderRefResponse{ID: folder.ID, Name: folder.Name, ParentID: folder.ParentID}
	}
	for i, it := range items {
		resp.Items[i] = toFileNodeResponse(it)
	}
	writeJSON(w, http.StatusOK, resp)
}

type createFolderRequest struct {
	ParentID *uint64 `json:"parentId"`
	Name     string  `json:"name"`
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
	writeJSON(w, http.StatusCreated, toFileNodeResponse(node))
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

	var parentID *uint64
	var declaredSHA256 string
	var fileName string
	var tmpPath string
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
				id, perr := strconv.ParseUint(val, 10, 64)
				if perr != nil {
					part.Close()
					writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "parentId 不是合法的数字", time.Time{})
					return
				}
				parentID = &id
			}
		case "file":
			if !uploadcache.ValidSHA256(declaredSHA256) {
				part.Close()
				writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "缺少合法的 sha256 字段（必须排在 file 之前发送）", time.Time{})
				return
			}
			fileName = part.FileName()
			tp, serverSHA256, _, serr := s.UploadCache.StageFile(part, uint64(r.ContentLength))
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

	virtualPath, ferr := s.Files.VirtualPath(r.Context(), userID, parentID, fileName)
	if ferr != nil {
		s.UploadCache.DiscardStaged(tmpPath)
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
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

	// docs/slices/10-zone-write.md §3.5:先建 files 行(status=pending)拿到
	// 它的 id,再把这个 id 作为 target_file_id 写进 upload_tasks——异步 worker
	// 按这个 id 精确关联,不再靠 Path 快照(用户可能在 worker 处理到这一行
	// 之前就把文件改了名/挪了目录)。
	node, ferr := s.Files.CreateFile(r.Context(), userID, parentID, fileName, int64(stagedSize))
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	if err := s.UploadCache.InsertTask(r.Context(), uploadcache.Task{
		UserID: userID, SHA256: declaredSHA256, Path: virtualPath, SizeBytes: stagedSize, TargetFileID: node.ID,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, files.CodeInvalidRequest, "记录上传任务失败", time.Time{})
		return
	}
	writeJSON(w, http.StatusCreated, toFileNodeResponse(node))
}

type uploadCommitRequest struct {
	SHA256   string  `json:"sha256"`
	ParentID *uint64 `json:"parentId"`
	Name     string  `json:"name"`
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

	virtualPath, ferr := s.Files.VirtualPath(r.Context(), userID, req.ParentID, req.Name)
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	node, ferr := s.Files.CreateFile(r.Context(), userID, req.ParentID, req.Name, int64(size))
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	if err := s.UploadCache.InsertTask(r.Context(), uploadcache.Task{
		UserID: userID, SHA256: req.SHA256, Path: virtualPath, SizeBytes: size, TargetFileID: node.ID,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, files.CodeInvalidRequest, "记录上传任务失败", time.Time{})
		return
	}
	writeJSON(w, http.StatusCreated, toFileNodeResponse(node))
}

// handleDownloadFile 实现 docs/slices/10-zone-write.md §4.2 GET
// /api/v1/files/{id}/content。切片 10 起不再读本地上传缓存目录——
// status=committed 的文件按 ContentID 从真实 zone 里读字节;pending 的文件
// 内容还没写进 zone,报 409 CONTENT_NOT_READY(原型 §2 已确认的提示文案由
// 这个响应触发)。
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
	if node.Status != files.StatusCommitted || node.ContentID == nil {
		writeError(w, http.StatusConflict, codeContentNotReady, "内容还在写入存储中，请稍后重试", time.Time{})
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
	// 兜底,两者都指向同一个名字。
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="download"; filename*=UTF-8''%s`, url.PathEscape(node.Name)))
	w.Header().Set("Content-Length", strconv.FormatUint(loc.TotalLength, 10))
	w.WriteHeader(http.StatusOK)
	if err := zonewrite.WriteContent(w, loc); err != nil {
		// 响应头已经发出去了,这里没法再改状态码,只能如实记日志。
		log.Printf("httpapi: stream content for file %d failed mid-transfer: %v", id, err)
	}
}

type moveFileRequest struct {
	Name     string  `json:"name"`
	ParentID *uint64 `json:"parentId"`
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
	writeJSON(w, http.StatusOK, toFileNodeResponse(node))
}

// handleDeleteFile 实现 §4.6 DELETE /api/v1/files/{id}。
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
	default:
		return http.StatusInternalServerError, "服务器内部错误，请稍后重试"
	}
}
