// 本文件实现 docs/slices/04-admin-console.md §5 的一组后台管理接口:
// /api/v1/admin/users 及其子资源。这组接口在既有的会话校验之外,额外要求
// users.is_admin = TRUE——见该文档 §1 决策 3 连带影响 2:现有三个接口都不
// 校验 is_admin,这里是第一批要做这件事的。
package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/auth"
	"zonevault/internal/zonewrite"
)

// requireAdmin 校验请求带有效会话且 users.is_admin = TRUE;不满足时直接写好
// 错误响应并返回 ok=false。调用方在 ok=false 时必须立刻 return,不能继续
// 处理请求。成功时返回会话所属用户的 id,供防自锁校验使用(§4.7)。
func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (userID uuid.UUID, ok bool) {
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
	if !result.IsAdmin {
		writeError(w, http.StatusForbidden, auth.CodeForbidden, "没有权限执行此操作", time.Time{})
		return uuid.UUID{}, false
	}
	return result.UserID, true
}

// requireAdminIdentity 和 requireAdmin 校验条件完全一样,额外多返回一次
// CheckSession 已经查到的 IsSuperAdmin,只给 handleListUsers 用于列表可见
// 范围收紧(docs/slices/15-admin-list-scope.md §4)。其余调用点不需要这个
// 信息,继续用 requireAdmin,不为了这一处需求改动全部调用点的返回签名。
func (s *Server) requireAdminIdentity(w http.ResponseWriter, r *http.Request) (userID uuid.UUID, isSuperAdmin bool, ok bool) {
	var token string
	if c, err := r.Cookie(cookieName); err == nil {
		token = c.Value
	}
	result, sessErr := s.Auth.CheckSession(r.Context(), token)
	if sessErr != nil {
		status, message := mapSessionError(sessErr)
		writeError(w, status, sessErr.Code, message, time.Time{})
		return uuid.UUID{}, false, false
	}
	if result.MustChangePassword {
		writePasswordResetRequired(w)
		return uuid.UUID{}, false, false
	}
	if !result.IsAdmin {
		writeError(w, http.StatusForbidden, auth.CodeForbidden, "没有权限执行此操作", time.Time{})
		return uuid.UUID{}, false, false
	}
	return result.UserID, result.IsSuperAdmin, true
}

// requireSuperAdmin 在 requireAdmin 的会话和管理员校验基础上,进一步要求
// 登录者是唯一超级管理员 admin。用户名判断只在 auth 包内完成,HTTP 层只消费
// 同一次 CheckSession 查询返回的 IsSuperAdmin,不重复硬编码用户名。
func (s *Server) requireSuperAdmin(w http.ResponseWriter, r *http.Request) (userID uuid.UUID, ok bool) {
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
	if !result.IsAdmin {
		writeError(w, http.StatusForbidden, auth.CodeForbidden, "没有权限执行此操作", time.Time{})
		return uuid.UUID{}, false
	}
	if !result.IsSuperAdmin {
		writeError(w, http.StatusForbidden, auth.CodeForbidden, "只有超级管理员能执行此操作", time.Time{})
		return uuid.UUID{}, false
	}
	return result.UserID, true
}

// parsePathID 解析路径里的 {id},格式不对时直接当作"找不到这个用户"处理——
// 一个不是合法 UUID 的 id 必然查不到任何行,没必要单独区分成 400。
func parsePathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, auth.CodeUserNotFound, "找不到指定的用户", time.Time{})
		return uuid.UUID{}, false
	}
	return id, true
}

// adminUserResponse 是 §5 里 GET/POST /api/v1/admin/users 响应体里的一行。
type adminUserResponse struct {
	ID          string  `json:"id"`
	Username    string  `json:"username"`
	IsAdmin     bool    `json:"isAdmin"`
	State       string  `json:"state"`
	Locked      bool    `json:"locked"`
	LockedUntil *string `json:"lockedUntil"`
	LastLoginAt *string `json:"lastLoginAt"`
	CreatedAt   string  `json:"createdAt"`
}

func toAdminUserResponse(u auth.AdminUser) adminUserResponse {
	return adminUserResponse{
		ID:          u.ID.String(),
		Username:    u.Username,
		IsAdmin:     u.IsAdmin,
		State:       u.State,
		Locked:      u.Locked,
		LockedUntil: formatTimePtr(u.LockedUntil),
		LastLoginAt: formatTimePtr(u.LastLoginAt),
		CreatedAt:   u.CreatedAt.UTC().Format(time.RFC3339),
	}
}

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

type listUsersResponse struct {
	Items []adminUserResponse `json:"items"`
	Total int                 `json:"total"`
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	viewerID, viewerIsSuperAdmin, ok := s.requireAdminIdentity(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("pageSize"))

	result, adminErr := s.Auth.ListUsers(r.Context(), auth.ListUsersParams{
		Query:              strings.TrimSpace(q.Get("q")),
		Status:             q.Get("status"),
		Page:               page,
		PageSize:           pageSize,
		ViewerUserID:       viewerID,
		ViewerIsSuperAdmin: viewerIsSuperAdmin,
	})
	if adminErr != nil {
		status, message := mapAdminError(adminErr)
		writeError(w, status, adminErr.Code, message, time.Time{})
		return
	}
	items := make([]adminUserResponse, len(result.Items))
	for i, u := range result.Items {
		items[i] = toAdminUserResponse(u)
	}
	writeJSON(w, http.StatusOK, listUsersResponse{Items: items, Total: result.Total})
}

type createUserRequest struct {
	Username           string `json:"username"`
	Password           string `json:"password"`
	IsAdmin            bool   `json:"isAdmin"`
	MustChangePassword bool   `json:"mustChangePassword"`
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	actingID, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var req createUserRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, auth.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	user, adminErr := s.Auth.CreateUser(r.Context(), actingID, auth.CreateUserParams{
		Username:           req.Username,
		Password:           req.Password,
		IsAdmin:            req.IsAdmin,
		MustChangePassword: req.MustChangePassword,
	})
	if adminErr != nil {
		status, message := mapAdminError(adminErr)
		writeError(w, status, adminErr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusCreated, toAdminUserResponse(*user))
}

func (s *Server) handleDisableUser(w http.ResponseWriter, r *http.Request) {
	s.handleSetEnabled(w, r, false)
}

func (s *Server) handleEnableUser(w http.ResponseWriter, r *http.Request) {
	s.handleSetEnabled(w, r, true)
}

func (s *Server) handleSetEnabled(w http.ResponseWriter, r *http.Request, enabled bool) {
	actingID, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	targetID, ok := parsePathID(w, r)
	if !ok {
		return
	}
	if adminErr := s.Auth.SetUserEnabled(r.Context(), actingID, targetID, enabled); adminErr != nil {
		status, message := mapAdminError(adminErr)
		writeError(w, status, adminErr.Code, message, time.Time{})
		return
	}
	writeOK(w)
}

type setRoleRequest struct {
	IsAdmin bool `json:"isAdmin"`
}

func (s *Server) handleSetUserRole(w http.ResponseWriter, r *http.Request) {
	actingID, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	targetID, ok := parsePathID(w, r)
	if !ok {
		return
	}
	var req setRoleRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, auth.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	if adminErr := s.Auth.SetUserRole(r.Context(), actingID, targetID, req.IsAdmin); adminErr != nil {
		status, message := mapAdminError(adminErr)
		writeError(w, status, adminErr.Code, message, time.Time{})
		return
	}
	writeOK(w)
}

type resetPasswordResponse struct {
	Password string `json:"password"`
}

func (s *Server) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	actingID, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	targetID, ok := parsePathID(w, r)
	if !ok {
		return
	}
	password, adminErr := s.Auth.ResetUserPassword(r.Context(), actingID, targetID)
	if adminErr != nil {
		status, message := mapAdminError(adminErr)
		writeError(w, status, adminErr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, resetPasswordResponse{Password: password})
}

func (s *Server) handleUnlockUser(w http.ResponseWriter, r *http.Request) {
	actingID, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	targetID, ok := parsePathID(w, r)
	if !ok {
		return
	}
	if adminErr := s.Auth.UnlockUser(r.Context(), actingID, targetID); adminErr != nil {
		status, message := mapAdminError(adminErr)
		writeError(w, status, adminErr.Code, message, time.Time{})
		return
	}
	writeOK(w)
}

const (
	codeNoWritableDevice = "NO_WRITABLE_DEVICE"
	codeGCFailed         = "GC_FAILED"
)

// maxGCErrorMessageBytes 对齐格式化接口 FORMAT_FAILED 的先例
// (internal/storage/format.go maxFormatErrorBytes),截断下发给客户端的
// 错误原文,防止意外的超长错误信息。
const maxGCErrorMessageBytes = 2000

// handleRunGC 实现 docs/slices/13-shallow-gc.md §4 POST
// /api/v1/admin/gc/run:无请求体,同步执行完浅 GC 并直接返回这次的回收结果。
// 鉴权按 docs/slices/17-deep-gc.md §1 决策 6 从 requireAdmin 提升到
// requireSuperAdmin——浅 GC 和深 GC 都是真实设备写入/擦除类操作,统一到同一
// 档权限,对已验收切片 13 行为的一次修订。
func (s *Server) handleRunGC(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireSuperAdmin(w, r); !ok {
		return
	}
	result, err := s.ZoneWrite.RunShallowGC(r.Context())
	if err != nil {
		status, code, message := mapGCError(err)
		writeError(w, status, code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, gcRunResponse{
		ZonesReclaimed: result.ZonesReclaimed,
		BytesReclaimed: result.BytesReclaimed,
	})
}

type gcRunResponse struct {
	ZonesReclaimed int    `json:"zonesReclaimed"`
	BytesReclaimed uint64 `json:"bytesReclaimed"`
}

func mapGCError(err error) (status int, code, message string) {
	if errors.Is(err, zonewrite.ErrNoWritableDevice) {
		return http.StatusConflict, codeNoWritableDevice, "没有找到唯一可写设备，请检查设备登记状态"
	}
	var zoneErr *zonewrite.ZoneResetError
	if errors.As(err, &zoneErr) {
		msg := zoneErr.Error()
		if len(msg) > maxGCErrorMessageBytes {
			msg = msg[:maxGCErrorMessageBytes]
		}
		return http.StatusInternalServerError, codeGCFailed, msg
	}
	return http.StatusInternalServerError, "INTERNAL_ERROR", "服务器内部错误，请稍后重试"
}

// handleZoneUsage 实现 docs/slices/14-zone-usage.md §4 GET
// /api/v1/admin/zones/usage:普通管理员权限即可,无请求体/参数,纯只读。
// available=false(零个或多个 status=ok 设备)不是错误,是 §4 决策 2 定下的
// 正常空态,响应里不下发其它字段(不是"全零")。
func (s *Server) handleZoneUsage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	result, available, err := s.ZoneWrite.ZoneUsage(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "服务器内部错误，请稍后重试", time.Time{})
		return
	}
	if !available {
		writeJSON(w, http.StatusOK, zoneUsageUnavailableResponse{Available: false})
		return
	}
	writeJSON(w, http.StatusOK, zoneUsageResponse{
		Available:        true,
		DevicePath:       result.DevicePath,
		TotalZones:       result.TotalZones,
		IdleZones:        result.IdleZones,
		PartialZones:     result.PartialZones,
		FullZones:        result.FullZones,
		ReclaimableZones: result.ReclaimableZones,
		ReclaimableBytes: result.ReclaimableBytes,
		InvalidZones:     result.InvalidZones,
		InvalidBytes:     result.InvalidBytes,
	})
}

type zoneUsageUnavailableResponse struct {
	Available bool `json:"available"`
}

// zoneUsageResponse 的 InvalidZones/InvalidBytes 是
// docs/slices/32-zone-invalid-data-visibility.md §4 新增的两个字段:字节
// 精确统计的无效数据,覆盖范围包含 ReclaimableZones/ReclaimableBytes 对应
// 的整 zone 部分,两者不可相加。
type zoneUsageResponse struct {
	Available        bool   `json:"available"`
	DevicePath       string `json:"devicePath"`
	TotalZones       int    `json:"totalZones"`
	IdleZones        int    `json:"idleZones"`
	PartialZones     int    `json:"partialZones"`
	FullZones        int    `json:"fullZones"`
	ReclaimableZones int    `json:"reclaimableZones"`
	ReclaimableBytes uint64 `json:"reclaimableBytes"`
	InvalidZones     int    `json:"invalidZones"`
	InvalidBytes     uint64 `json:"invalidBytes"`
}

const (
	codeInvalidThreshold = "INVALID_THRESHOLD"
	codeInvalidCount     = "INVALID_COUNT"
)

// parseThresholdParam 解析 ?threshold= 查询参数,docs/slices/17-deep-gc.md
// §4.1/§4.2 要求的存活率阈值:必须是 1-99 之间的整数百分比。
func parseThresholdParam(r *http.Request) (int, bool) {
	v, err := strconv.Atoi(r.URL.Query().Get("threshold"))
	if err != nil || v < 1 || v > 99 {
		return 0, false
	}
	return v, true
}

// handleDeepGCCandidates 实现 docs/slices/17-deep-gc.md §4.1 GET
// /api/v1/admin/gc/deep/candidates:只读查询,requireSuperAdmin(§1 决策 6)。
// available=false 语义和 handleZoneUsage 一样(§3.6:候选查询按"查看"语义)。
func (s *Server) handleDeepGCCandidates(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireSuperAdmin(w, r); !ok {
		return
	}
	threshold, ok := parseThresholdParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, codeInvalidThreshold, "threshold 必须是 1-99 之间的整数", time.Time{})
		return
	}
	result, available, err := s.ZoneWrite.DeepGCCandidates(r.Context(), threshold)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "服务器内部错误，请稍后重试", time.Time{})
		return
	}
	if !available {
		writeJSON(w, http.StatusOK, deepGCCandidatesUnavailableResponse{Available: false})
		return
	}
	writeJSON(w, http.StatusOK, deepGCCandidatesResponse{
		Available:      true,
		CandidateZones: result.CandidateZones,
		EstimatedBytes: result.EstimatedBytes,
	})
}

type deepGCCandidatesUnavailableResponse struct {
	Available bool `json:"available"`
}

type deepGCCandidatesResponse struct {
	Available      bool   `json:"available"`
	CandidateZones int    `json:"candidateZones"`
	EstimatedBytes uint64 `json:"estimatedBytes"`
}

type runDeepGCRequest struct {
	Threshold int `json:"threshold"`
	Count     int `json:"count"`
}

type deepGCRunResponse struct {
	Reclaimed      int    `json:"reclaimed"`
	BytesReclaimed uint64 `json:"bytesReclaimed"`
	Failed         bool   `json:"failed"`
	FailedAtIndex  int    `json:"failedAtIndex,omitempty"`
	ErrorMessage   string `json:"errorMessage,omitempty"`
}

// handleRunDeepGC 实现 docs/slices/17-deep-gc.md §4.2 POST
// /api/v1/admin/gc/deep/run:requireSuperAdmin(§1 决策 6)。一旦真实开始处理
// 候选 zone(RunDeepGC 内部第 3 步),不管处理了几个都返回 200,用响应体的
// failed/failedAtIndex/errorMessage 表达结果(§3.5,刻意不沿用浅 GC"失败报
// 500"的先例);409/500 只出现在这之前的前置检查失败。
func (s *Server) handleRunDeepGC(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireSuperAdmin(w, r); !ok {
		return
	}
	var req runDeepGCRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, auth.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	if req.Threshold < 1 || req.Threshold > 99 {
		writeError(w, http.StatusBadRequest, codeInvalidThreshold, "threshold 必须是 1-99 之间的整数", time.Time{})
		return
	}
	if req.Count < 1 {
		writeError(w, http.StatusBadRequest, codeInvalidCount, "count 必须是大于等于 1 的整数", time.Time{})
		return
	}
	result, err := s.ZoneWrite.RunDeepGC(r.Context(), req.Threshold, req.Count)
	if err != nil {
		if errors.Is(err, zonewrite.ErrNoWritableDevice) {
			writeError(w, http.StatusConflict, codeNoWritableDevice, "没有找到唯一可写设备，请检查设备登记状态", time.Time{})
			return
		}
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "服务器内部错误，请稍后重试", time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, deepGCRunResponse{
		Reclaimed:      result.Reclaimed,
		BytesReclaimed: result.BytesReclaimed,
		Failed:         result.Failed,
		FailedAtIndex:  result.FailedAtIndex,
		ErrorMessage:   result.ErrorMessage,
	})
}

func mapAdminError(e *auth.AdminError) (status int, message string) {
	switch e.Code {
	case auth.CodeInvalidRequest:
		return http.StatusBadRequest, "用户名不能为空，密码至少 8 位"
	case auth.CodeUsernameTaken:
		return http.StatusConflict, "用户名已存在"
	case auth.CodeUserNotFound:
		return http.StatusNotFound, "找不到指定的用户"
	case auth.CodeCannotModifySelf:
		return http.StatusBadRequest, "不能对当前登录账号执行此操作"
	case auth.CodeCannotModifySuperAdmin:
		return http.StatusBadRequest, "不能对唯一超级管理员账号执行此操作"
	case auth.CodeCannotModifyAdmin:
		return http.StatusBadRequest, "不能对其它管理员账号执行此操作，只有唯一超级管理员能管理管理员账号"
	case auth.CodeCannotGrantAdmin:
		return http.StatusBadRequest, "只有唯一超级管理员能授予管理员权限"
	default:
		return http.StatusInternalServerError, "服务器内部错误，请稍后重试"
	}
}
