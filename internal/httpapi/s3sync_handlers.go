// 本文件实现 docs/slices/36-s3-bucket-sync.md §4.4 的 Web 管理接口:
// /api/v1/s3-sync/targets 及其子资源。鉴权是 requireAuthenticated,和
// /api/v1/s3/* 一样,每个用户只能看到/操作自己的同步目标。
package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/s3sync"
)

type s3SyncTargetResponse struct {
	ID                      uuid.UUID `json:"id"`
	BucketID                uuid.UUID `json:"bucketId"`
	BucketName              string    `json:"bucketName"`
	Endpoint                string    `json:"endpoint"`
	RemoteBucket            string    `json:"remoteBucket"`
	Region                  string    `json:"region"`
	ScheduleEnabled         bool      `json:"scheduleEnabled"`
	ScheduleIntervalMinutes int       `json:"scheduleIntervalMinutes"`
	AccessKeyID             string    `json:"accessKeyId"`
	LastSyncAt              *string   `json:"lastSyncAt"`
	LastSyncFailed          bool      `json:"lastSyncFailed"`
	CreatedAt               string    `json:"createdAt"`
}

// secretAccessKey 是 §3.1 已确认的"不回显"字段,任何响应形状里都不出现,
// 和 s3CredentialResponse 省略 secret 是同一个约定。
func toS3SyncTargetResponse(t s3sync.Target) s3SyncTargetResponse {
	resp := s3SyncTargetResponse{
		ID: t.ID, BucketID: t.BucketID, BucketName: t.BucketName, Endpoint: t.Endpoint,
		RemoteBucket: t.RemoteBucket, Region: t.Region,
		ScheduleEnabled: t.ScheduleEnabled, ScheduleIntervalMinutes: t.ScheduleIntervalMinutes,
		AccessKeyID: t.AccessKeyID, LastSyncFailed: t.LastSyncFailed,
		CreatedAt: t.CreatedAt.UTC().Format(time.RFC3339),
	}
	if t.LastSyncAt != nil {
		v := t.LastSyncAt.UTC().Format(time.RFC3339)
		resp.LastSyncAt = &v
	}
	return resp
}

type listS3SyncTargetsResponse struct {
	Items []s3SyncTargetResponse `json:"items"`
}

// handleListS3SyncTargets 实现 GET /api/v1/s3-sync/targets。
func (s *Server) handleListS3SyncTargets(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	items, serr := s.S3Sync.List(r.Context(), userID)
	if serr != nil {
		status, message := mapS3SyncError(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	resp := listS3SyncTargetsResponse{Items: make([]s3SyncTargetResponse, len(items))}
	for i, t := range items {
		resp.Items[i] = toS3SyncTargetResponse(t)
	}
	writeJSON(w, http.StatusOK, resp)
}

type createS3SyncTargetRequest struct {
	BucketID                uuid.UUID `json:"bucketId"`
	Endpoint                string    `json:"endpoint"`
	RemoteBucket            string    `json:"remoteBucket"`
	Region                  string    `json:"region"`
	ScheduleEnabled         bool      `json:"scheduleEnabled"`
	ScheduleIntervalMinutes int       `json:"scheduleIntervalMinutes"`
	AccessKeyID             string    `json:"accessKeyId"`
	SecretAccessKey         string    `json:"secretAccessKey"`
}

// handleCreateS3SyncTarget 实现 POST /api/v1/s3-sync/targets,校验规则见
// §3.3。
func (s *Server) handleCreateS3SyncTarget(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	var req createS3SyncTargetRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, s3sync.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	t, serr := s.S3Sync.Create(r.Context(), userID, s3sync.CreateTargetInput{
		BucketID: req.BucketID, Endpoint: req.Endpoint, RemoteBucket: req.RemoteBucket, Region: req.Region,
		ScheduleEnabled: req.ScheduleEnabled, ScheduleIntervalMinutes: req.ScheduleIntervalMinutes,
		AccessKeyID: req.AccessKeyID, SecretAccessKey: req.SecretAccessKey,
	})
	if serr != nil {
		status, message := mapS3SyncError(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	// 联查一次 bucketName,和列表接口保持同一个响应形状(§3.1)。
	t.BucketName = s.bucketNameForResponse(r, userID, t.BucketID)
	writeJSON(w, http.StatusCreated, toS3SyncTargetResponse(t))
}

// bucketNameForResponse 是 Create/Update 响应体拼 bucketName 的小工具,查
// 不到时留空,不影响主流程成功与否。
func (s *Server) bucketNameForResponse(r *http.Request, ownerID, bucketID uuid.UUID) string {
	if s.S3 == nil {
		return ""
	}
	buckets, serr := s.S3.ListBuckets(r.Context(), ownerID)
	if serr != nil {
		return ""
	}
	for _, b := range buckets {
		if b.ID == bucketID {
			return b.Name
		}
	}
	return ""
}

type updateS3SyncTargetRequest struct {
	Endpoint                string `json:"endpoint"`
	RemoteBucket            string `json:"remoteBucket"`
	Region                  string `json:"region"`
	ScheduleEnabled         bool   `json:"scheduleEnabled"`
	ScheduleIntervalMinutes int    `json:"scheduleIntervalMinutes"`
	AccessKeyID             string `json:"accessKeyId"`
	SecretAccessKey         string `json:"secretAccessKey"`
}

// handleUpdateS3SyncTarget 实现 PATCH /api/v1/s3-sync/targets/{id}:bucketId
// 不可改;secretAccessKey 留空 = 不修改(§3.3/§4.4)。
func (s *Server) handleUpdateS3SyncTarget(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseS3SyncPathID(w, r)
	if !ok {
		return
	}
	var req updateS3SyncTargetRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, s3sync.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	t, serr := s.S3Sync.Update(r.Context(), userID, id, s3sync.UpdateTargetInput{
		Endpoint: req.Endpoint, RemoteBucket: req.RemoteBucket, Region: req.Region,
		ScheduleEnabled: req.ScheduleEnabled, ScheduleIntervalMinutes: req.ScheduleIntervalMinutes,
		AccessKeyID: req.AccessKeyID, SecretAccessKey: req.SecretAccessKey,
	})
	if serr != nil {
		status, message := mapS3SyncError(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	t.BucketName = s.bucketNameForResponse(r, userID, t.BucketID)
	writeJSON(w, http.StatusOK, toS3SyncTargetResponse(t))
}

// handleDeleteS3SyncTarget 实现 DELETE /api/v1/s3-sync/targets/{id}:删除
// 同步关系和全部基线快照行,不影响 files/zone 数据。
func (s *Server) handleDeleteS3SyncTarget(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseS3SyncPathID(w, r)
	if !ok {
		return
	}
	if serr := s.S3Sync.Delete(r.Context(), userID, id); serr != nil {
		status, message := mapS3SyncError(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type testS3SyncConnectionRequest struct {
	Endpoint        string `json:"endpoint"`
	RemoteBucket    string `json:"remoteBucket"`
	Region          string `json:"region"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
}

// handleTestS3SyncConnectionNew 实现 POST /api/v1/s3-sync/targets/test-connection:
// 新建场景,四个字段都必填(§4.4)。
func (s *Server) handleTestS3SyncConnectionNew(w http.ResponseWriter, r *http.Request) {
	_, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	var req testS3SyncConnectionRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, s3sync.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	if serr := s.S3Sync.TestConnectionNew(r.Context(), req.Endpoint, req.RemoteBucket, req.AccessKeyID, req.SecretAccessKey, req.Region); serr != nil {
		status, message := mapS3SyncError(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	writeOK(w)
}

// handleTestS3SyncConnectionExisting 实现
// POST /api/v1/s3-sync/targets/{id}/test-connection:编辑场景,
// secretAccessKey 可省略(留空字符串代入已存库的值,§4.3)。
func (s *Server) handleTestS3SyncConnectionExisting(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseS3SyncPathID(w, r)
	if !ok {
		return
	}
	var req testS3SyncConnectionRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, s3sync.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	if serr := s.S3Sync.TestConnectionExisting(r.Context(), userID, id, req.Endpoint, req.RemoteBucket, req.AccessKeyID, req.SecretAccessKey, req.Region); serr != nil {
		status, message := mapS3SyncError(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	writeOK(w)
}

// handlePreviewS3Sync 实现 GET /api/v1/s3-sync/targets/{id}/preview:只比对
// 不执行,复用 Run 现有的错误码分类(§4.4,用户已确认补上,见设计文档 §6)。
func (s *Server) handlePreviewS3Sync(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseS3SyncPathID(w, r)
	if !ok {
		return
	}
	result, serr := s.S3Sync.Preview(r.Context(), userID, id)
	if serr != nil {
		status, message := mapS3SyncError(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// handleRunS3Sync 实现 POST /api/v1/s3-sync/targets/{id}/run:同步阻塞至
// 完成,响应体直接带最终结果(§4.1 决策 1)。
func (s *Server) handleRunS3Sync(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseS3SyncPathID(w, r)
	if !ok {
		return
	}
	result, serr := s.S3Sync.Run(r.Context(), userID, id)
	if serr != nil {
		status, message := mapS3SyncError(serr)
		writeError(w, status, serr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// parseS3SyncPathID 和 parseS3PathID 是同一个思路:格式不对的 id 必然查不到
// 任何行,直接按 404 处理。
func parseS3SyncPathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, s3sync.CodeTargetNotFound, "找不到指定的同步目标", time.Time{})
		return uuid.UUID{}, false
	}
	return id, true
}

func mapS3SyncError(e *s3sync.Error) (status int, message string) {
	switch e.Code {
	case s3sync.CodeInvalidRequest:
		return http.StatusBadRequest, "请求参数不正确"
	case s3sync.CodeBucketNotFound:
		return http.StatusNotFound, "找不到指定的桶"
	case s3sync.CodeBucketAlreadyHasTarget:
		return http.StatusConflict, "该桶已经配置过同步目标"
	case s3sync.CodeTargetNotFound:
		return http.StatusNotFound, "找不到指定的同步目标"
	case s3sync.CodeSyncAlreadyRunning:
		return http.StatusConflict, "该目标已有一次同步在执行"
	case s3sync.CodeUpstreamUnreachable:
		return http.StatusBadGateway, "无法连接到外部端点"
	case s3sync.CodeUpstreamAuthFailed:
		return http.StatusBadGateway, "外部认证失败，请检查 Access Key/Secret"
	case s3sync.CodeUpstreamBucketNotFound:
		return http.StatusBadGateway, "外部桶不存在"
	default:
		return http.StatusInternalServerError, "服务器内部错误，请稍后重试"
	}
}
