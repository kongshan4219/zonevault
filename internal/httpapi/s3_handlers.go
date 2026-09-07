// 本文件实现 docs/slices/25-s3-endpoint-and-buckets.md §4.1 的 Web 管理接口:
// /api/v1/s3/credentials 和 /api/v1/s3/buckets 及其子资源。鉴权是
// requireAuthenticated,和文件管理那组接口一样,每个用户只能看到/操作自己的
// 密钥和桶。原生 S3 协议端点(§4.2)是独立监听器,不在这个 mux 上。
package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/s3"
)

type s3CredentialResponse struct {
	ID          uuid.UUID `json:"id"`
	AccessKeyID string    `json:"accessKeyId"`
	Note        string    `json:"note"`
	CreatedAt   string    `json:"createdAt"`
	LastUsedAt  *string   `json:"lastUsedAt"`
}

type listS3CredentialsResponse struct {
	Items []s3CredentialResponse `json:"items"`
}

// handleListS3Credentials 实现 GET /api/v1/s3/credentials:列出当前用户的
// 全部密钥,不含 secret。
func (s *Server) handleListS3Credentials(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	items, err := s.S3.ListCredentials(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, s3.CodeInternal, "服务器内部错误，请稍后重试", time.Time{})
		return
	}
	resp := listS3CredentialsResponse{Items: make([]s3CredentialResponse, len(items))}
	for i, c := range items {
		resp.Items[i] = s3CredentialResponse{
			ID: c.ID, AccessKeyID: c.AccessKeyID, Note: c.Note,
			CreatedAt: c.CreatedAt.UTC().Format(time.RFC3339),
		}
		if c.LastUsedAt != nil {
			s := c.LastUsedAt.UTC().Format(time.RFC3339)
			resp.Items[i].LastUsedAt = &s
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

type createS3CredentialRequest struct {
	Note string `json:"note"`
}

type createS3CredentialResponse struct {
	ID              uuid.UUID `json:"id"`
	AccessKeyID     string    `json:"accessKeyId"`
	SecretAccessKey string    `json:"secretAccessKey"`
	Note            string    `json:"note"`
	CreatedAt       string    `json:"createdAt"`
}

// handleCreateS3Credential 实现 POST /api/v1/s3/credentials:生成一对新密钥,
// secret 只在这一次响应里明文出现。
func (s *Server) handleCreateS3Credential(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	var req createS3CredentialRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, s3.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	cred, secret, serr := s.S3.CreateCredential(r.Context(), userID, req.Note)
	if serr != nil {
		status, message := mapS3Error(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusCreated, createS3CredentialResponse{
		ID: cred.ID, AccessKeyID: cred.AccessKeyID, SecretAccessKey: secret,
		Note: cred.Note, CreatedAt: cred.CreatedAt.UTC().Format(time.RFC3339),
	})
}

// handleRevokeS3Credential 实现 DELETE /api/v1/s3/credentials/{id}。
func (s *Server) handleRevokeS3Credential(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseS3PathID(w, r)
	if !ok {
		return
	}
	if serr := s.S3.RevokeCredential(r.Context(), userID, id); serr != nil {
		status, message := mapS3Error(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type s3BucketResponse struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	RootFileID uuid.UUID `json:"rootFileId"`
	RootPath   string    `json:"rootPath"`
	CreatedAt  string    `json:"createdAt"`
	PublicRead bool      `json:"publicRead"`
}

type listS3BucketsResponse struct {
	Items []s3BucketResponse `json:"items"`
}

// handleListS3Buckets 实现 GET /api/v1/s3/buckets:列出当前用户绑定的桶,
// rootPath 是实时计算的当前虚拟路径。
func (s *Server) handleListS3Buckets(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	items, serr := s.S3.ListBuckets(r.Context(), userID)
	if serr != nil {
		status, message := mapS3Error(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	resp := listS3BucketsResponse{Items: make([]s3BucketResponse, len(items))}
	for i, b := range items {
		resp.Items[i] = s3BucketResponse{
			ID: b.ID, Name: b.Name, RootFileID: b.RootFileID, RootPath: b.RootPath,
			CreatedAt: b.CreatedAt.UTC().Format(time.RFC3339), PublicRead: b.PublicRead,
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

type createS3BucketRequest struct {
	Name       string    `json:"name"`
	RootFileID uuid.UUID `json:"rootFileId"`
}

// handleCreateS3Bucket 实现 POST /api/v1/s3/buckets:把一个已有目录绑定成
// 一个新桶。
func (s *Server) handleCreateS3Bucket(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	var req createS3BucketRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, s3.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	b, serr := s.S3.CreateBucket(r.Context(), userID, req.Name, req.RootFileID)
	if serr != nil {
		status, message := mapS3Error(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	rootPath, ferr := s.S3.Files.FullPath(r.Context(), userID, b.RootFileID)
	if ferr != nil {
		rootPath = ""
	}
	writeJSON(w, http.StatusCreated, s3BucketResponse{
		ID: b.ID, Name: b.Name, RootFileID: b.RootFileID, RootPath: rootPath, CreatedAt: b.CreatedAt.UTC().Format(time.RFC3339),
	})
}

// handleDeleteS3Bucket 实现 DELETE /api/v1/s3/buckets/{id}:解绑,不动
// 目录/文件,不要求目录为空。
func (s *Server) handleDeleteS3Bucket(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseS3PathID(w, r)
	if !ok {
		return
	}
	if serr := s.S3.DeleteBucket(r.Context(), userID, id); serr != nil {
		status, message := mapS3Error(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSetS3BucketPublicRead 只接受一个明确布尔目标，避免缺失字段或重复字段误改权限。
func (s *Server) handleSetS3BucketPublicRead(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseS3PathID(w, r)
	if !ok {
		return
	}
	enabled, err := decodePublicRead(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, s3.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	if serr := s.S3.SetPublicRead(r.Context(), userID, id, enabled); serr != nil {
		status, message := mapS3Error(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ID         uuid.UUID `json:"id"`
		PublicRead bool      `json:"publicRead"`
	}{id, enabled})
}

// decodePublicRead 按 token 校验唯一字段，同时拒绝重复字段、null 和尾随 JSON。
func decodePublicRead(body io.Reader) (bool, error) {
	dec := json.NewDecoder(body)
	for _, expected := range []any{json.Delim('{'), "publicRead"} {
		token, err := dec.Token()
		if err != nil || token != expected {
			return false, io.ErrUnexpectedEOF
		}
	}
	token, err := dec.Token()
	enabled, ok := token.(bool)
	if err != nil || !ok {
		return false, io.ErrUnexpectedEOF
	}
	if token, err = dec.Token(); err != nil || token != json.Delim('}') {
		return false, io.ErrUnexpectedEOF
	}
	if _, err = dec.Token(); err != io.EOF {
		return false, io.ErrUnexpectedEOF
	}
	return enabled, nil
}

// parseS3PathID 和 parseFilePathID 是同一个思路:格式不对的 id 必然查不到
// 任何行,直接按 404 处理。
func parseS3PathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, s3.CodeNotFound, "找不到指定的密钥或桶", time.Time{})
		return uuid.UUID{}, false
	}
	return id, true
}

func mapS3Error(e *s3.Error) (status int, message string) {
	switch e.Code {
	case s3.CodeInvalidRequest:
		return http.StatusBadRequest, "请求参数不正确"
	case s3.CodeInvalidBucketName:
		return http.StatusBadRequest, "桶名称不符合命名规则"
	case s3.CodeFolderNotFound:
		return http.StatusNotFound, "找不到指定的目录"
	case s3.CodeNotFound:
		return http.StatusNotFound, "找不到指定的密钥或桶"
	case s3.CodeBucketNameTaken:
		return http.StatusConflict, "桶名称已被占用"
	case s3.CodeFolderAlreadyBound:
		return http.StatusConflict, "该目录已被其它桶绑定"
	case s3.CodeFolderNestedConflict:
		return http.StatusConflict, "该目录与已有桶存在嵌套关系"
	case s3.CodeBucketNotEmpty:
		return http.StatusConflict, "桶内还有对象，无法删除"
	default:
		return http.StatusInternalServerError, "服务器内部错误，请稍后重试"
	}
}
