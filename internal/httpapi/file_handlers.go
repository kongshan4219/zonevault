// 本文件实现 docs/slices/08-file-browser.md §4 的一组文件管理占位接口:
// /api/v1/files 及其子资源。鉴权用 requireAuthenticated——只要求会话有效,
// 不要求 is_admin,是 ZoneVault 第一组面向任意登录用户而不是管理员的接口。
package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"zonevault/internal/files"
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
	ID         uint64 `json:"id"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	SizeBytes  int64  `json:"sizeBytes"`
	ModifiedAt string `json:"modifiedAt"`
}

func toFileNodeResponse(n files.Node) fileNodeResponse {
	return fileNodeResponse{
		ID:         n.ID,
		Name:       n.Name,
		Type:       string(n.Type),
		SizeBytes:  n.SizeBytes,
		ModifiedAt: n.ModifiedAt.UTC().Format(time.RFC3339),
	}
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

// handleUploadFile 实现 §4.3 POST /api/v1/files/upload。请求体按标准
// multipart/form-data 流式处理(§3.5):用 r.MultipartReader() 而不是
// r.ParseMultipartForm/r.FormFile,后者对超过内存阈值的分片会先落一份临时
// 文件到磁盘再交给调用方,和"读完即丢弃、不写入磁盘任何位置"的确认设计冲突。
func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	reader, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "请求不是合法的 multipart/form-data", time.Time{})
		return
	}

	var parentID *uint64
	var fileName string
	var sizeBytes int64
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
			fileName = part.FileName()
			n, cerr := io.Copy(io.Discard, part)
			if cerr != nil {
				part.Close()
				writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "读取上传内容失败", time.Time{})
				return
			}
			sizeBytes = n
			foundFile = true
		}
		part.Close()
	}

	if !foundFile {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "缺少 file 字段", time.Time{})
		return
	}

	node, ferr := s.Files.CreateFile(r.Context(), userID, parentID, fileName, sizeBytes)
	if ferr != nil {
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusCreated, toFileNodeResponse(node))
}

// placeholderDownloadContent 是所有文件下载共用的固定占位内容(§3.6)——本
// 切片从未真正保留过上传字节,下载接口如实返回一段说明文字,不是原始内容。
var placeholderDownloadContent = []byte("ZoneVault 文件管理占位后端，尚未接入真实存储引擎，这不是文件的原始内容。\n")

// handleDownloadFile 实现 §4.4 GET /api/v1/files/{id}/content。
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
	// 中文文件名通过 RFC 5987 的 filename* 传递,ASCII 的 filename 作为老浏览器
	// 兜底,两者都指向同一个名字。
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="download"; filename*=UTF-8''%s`, url.PathEscape(node.Name)))
	w.Header().Set("Content-Length", strconv.Itoa(len(placeholderDownloadContent)))
	w.WriteHeader(http.StatusOK)
	w.Write(placeholderDownloadContent)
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
