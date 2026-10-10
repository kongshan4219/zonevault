// 本文件实现 docs/slices/04-admin-console.md §5 的一组后台管理接口:
// /api/v1/admin/users 及其子资源。这组接口在既有的会话校验之外,额外要求
// users.is_admin = TRUE——见该文档 §1 决策 3 连带影响 2:现有三个接口都不
// 校验 is_admin,这里是第一批要做这件事的。
package httpapi

import (
	"context"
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
	// codeGCAlreadyRunning 对应 docs/slices/45-gc-execution-progress.md 补充
	// 确认的场景:管理员在一个 GC(浅或深,不区分)还在执行时又发起了一次执行
	// 请求——ZoneWrite.beginGC 在抢 mu 之前就能立刻判断,不会让第二个请求挂起
	// 等锁。
	codeGCAlreadyRunning = "GC_ALREADY_RUNNING"
)

// maxGCErrorMessageBytes 对齐格式化接口 FORMAT_FAILED 的先例
// (internal/storage/format.go maxFormatErrorBytes),截断下发给客户端的
// 错误原文,防止意外的超长错误信息。
const maxGCErrorMessageBytes = 2000

// gcStream 是 docs/slices/45-gc-execution-progress.md §4 的分块 NDJSON 流式
// 响应帮手,浅 GC/深 GC 两个执行接口共用。started 记录"是否已经写出过第一个
// 字节"——这是状态码能不能再变的唯一分界线:一旦 write 被调用过一次,HTTP
// 状态就锁定在 200,后续任何失败都只能通过流的最后一行表达,不能再改用
// writeError。write 本身刻意忽略 Encode/Flush 的错误:按 §3 已确认的"客户端
// 断线不中止服务端执行",这里写失败只说明这一条通知送不到客户端了,不代表
// 也不应该影响服务端继续真实处理后面的 zone。
type gcStream struct {
	w       http.ResponseWriter
	flusher http.Flusher
	enc     *json.Encoder
	started bool
}

func newGCStream(w http.ResponseWriter) *gcStream {
	flusher, _ := w.(http.Flusher)
	return &gcStream{w: w, flusher: flusher}
}

func (g *gcStream) write(v any) {
	if !g.started {
		g.started = true
		g.w.Header().Set("Content-Type", "application/x-ndjson")
		g.w.WriteHeader(http.StatusOK)
		g.enc = json.NewEncoder(g.w)
	}
	_ = g.enc.Encode(v)
	if g.flusher != nil {
		g.flusher.Flush()
	}
}

// gcProgressEvent 是浅 GC 执行流的 "scanning"/"progress" 行。Done 用
// omitempty 是因为第一条 progress 事件天然是 done=0(建立分母),这时候就该
// 省略,不是遗漏;Total 同理留 omitempty,但 onProgress 只在 len(zones)>0
// 时才会被调用(gc.go),实际不会出现 total=0 被吞掉的情况。
type gcProgressEvent struct {
	Type  string `json:"type"`
	Done  int    `json:"done,omitempty"`
	Total int    `json:"total,omitempty"`
}

// gcResultEvent 是浅 GC 执行流的成功终止行,字段和 gcRunResponse 完全一致
// ——刻意不用 omitempty:zonesReclaimed=0(比如 touched zone 都还有存活内容,
// 一个都没真的被回收)也是合法结果,必须显式下发,不能让客户端把"字段缺失"
// 和"零"混为一谈。
type gcResultEvent struct {
	Type           string `json:"type"`
	ZonesReclaimed int    `json:"zonesReclaimed"`
	BytesReclaimed uint64 `json:"bytesReclaimed"`
}

// gcErrorEvent 是浅 GC 执行流中途失败的终止行,ZonesReclaimed/BytesReclaimed
// 是失败前已经真实回收的部分(和 gcResultEvent 同一个"不用 omitempty"理由),
// 和 deep GC 的 partial 语义对齐。
type gcErrorEvent struct {
	Type           string `json:"type"`
	Code           string `json:"code"`
	Message        string `json:"message"`
	ZonesReclaimed int    `json:"zonesReclaimed"`
	BytesReclaimed uint64 `json:"bytesReclaimed"`
}

// handleRunGC 实现 docs/slices/13-shallow-gc.md §4/docs/slices/
// 45-gc-execution-progress.md §4 的 POST /api/v1/admin/gc/run:无请求体,
// 执行仍是同步阻塞的单次调用,但响应体从切片 13 的一次性 JSON 改成分块
// NDJSON 流,通过 RunShallowGC 的 onProgress 回调边执行边下发进度。鉴权按
// docs/slices/17-deep-gc.md §1 决策 6 维持 requireSuperAdmin。
//
// 是否进入流式模式,由 RunShallowGC 内部第一次调用 onProgress 的时机决定:
// 调用过,说明已经过了 findSingleActiveDevice 检查、touched zone 总数非零,
// 状态码已经锁定 200;从没调用过(要么更早的前置检查就失败,要么 touched
// 总数为 0 没有 zone 需要处理),完全等同切片 13 原来的一次性 JSON 路径,
// 状态码可以照常是 409/500。
func (s *Server) handleRunGC(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireSuperAdmin(w, r); !ok {
		return
	}

	stream := newGCStream(w)
	firstProgress := true
	// docs/slices/45-gc-execution-progress.md §2/§3 已确认的决策:客户端断线
	// 不中止服务端执行——真实的 Zone Reset 一旦开始就跑完这一批。net/http 在
	// 客户端连接断开时会取消 r.Context(),而循环内部的 DB 查询用的是同一个
	// ctx(QueryContext/ExecContext 会因 ctx 取消而报错、提前中断循环),所以
	// 必须用 context.WithoutCancel 摘掉取消信号再传进去,只保留 ctx 里的值。
	result, err := s.ZoneWrite.RunShallowGC(context.WithoutCancel(r.Context()), func(done, total int) {
		if firstProgress {
			firstProgress = false
			stream.write(gcProgressEvent{Type: "scanning"})
		}
		stream.write(gcProgressEvent{Type: "progress", Done: done, Total: total})
	})

	if !stream.started {
		if err != nil {
			status, code, message := mapGCError(err)
			writeError(w, status, code, message, time.Time{})
			return
		}
		writeJSON(w, http.StatusOK, gcRunResponse{
			ZonesReclaimed: result.ZonesReclaimed,
			BytesReclaimed: result.BytesReclaimed,
		})
		return
	}

	if err != nil {
		code := "INTERNAL_ERROR"
		message := "服务器内部错误，请稍后重试"
		var zoneErr *zonewrite.ZoneResetError
		if errors.As(err, &zoneErr) {
			code = codeGCFailed
			msg := zoneErr.Error()
			if len(msg) > maxGCErrorMessageBytes {
				msg = msg[:maxGCErrorMessageBytes]
			}
			message = msg
		}
		stream.write(gcErrorEvent{
			Type:           "error",
			Code:           code,
			Message:        message,
			ZonesReclaimed: result.ZonesReclaimed,
			BytesReclaimed: result.BytesReclaimed,
		})
		return
	}
	stream.write(gcResultEvent{
		Type:           "result",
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
	if errors.Is(err, zonewrite.ErrGCAlreadyRunning) {
		return http.StatusConflict, codeGCAlreadyRunning, "已经有一个 GC 在执行中，请等它完成后再试"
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
//
// gcInProgress 是 docs/slices/45-gc-execution-progress.md 补充确认的字段:
// 直接读 ZoneWrite.GCInProgress()(纯原子读,不经过 GC 用的那把 mu,即使真有
// GC 在跑也立刻返回),不管 available 是否为 true 都下发——这是否有 GC 在跑
// 和是否存在可写设备是两件独立的事,两种响应形状都带上,前端不用为了这一个
// 字段区分两种响应。
func (s *Server) handleZoneUsage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	gcInProgress := s.ZoneWrite.GCInProgress()
	result, available, err := s.ZoneWrite.ZoneUsage(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "服务器内部错误，请稍后重试", time.Time{})
		return
	}
	if !available {
		writeJSON(w, http.StatusOK, zoneUsageUnavailableResponse{Available: false, GCInProgress: gcInProgress})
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
		GCInProgress:     gcInProgress,
	})
}

type zoneUsageUnavailableResponse struct {
	Available    bool `json:"available"`
	GCInProgress bool `json:"gcInProgress"`
}

// zoneUsageResponse 的 InvalidZones/InvalidBytes 是
// docs/slices/32-zone-invalid-data-visibility.md §4 新增的两个字段:字节
// 精确统计的无效数据,覆盖范围包含 ReclaimableZones/ReclaimableBytes 对应
// 的整 zone 部分,两者不可相加。GCInProgress 见 handleZoneUsage 上面的注释。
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
	GCInProgress     bool   `json:"gcInProgress"`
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

// deepGCProgressEvent 是深 GC 执行流的 "progress" 行,total 是服务端算出的
// 实际候选数 n,可能比客户端提交的 count 小。深 GC 不需要浅 GC 那种
// "scanning" 不确定态:count 由管理员自己填,一开始就知道分母(docs/slices/
// 45-gc-execution-progress.md §3)。
type deepGCProgressEvent struct {
	Type  string `json:"type"`
	Done  int    `json:"done,omitempty"`
	Total int    `json:"total,omitempty"`
}

// deepGCResultEvent 是深 GC 执行流的终止行,字段和 deepGCRunResponse 完全
// 一致(同样刻意不对 Reclaimed/BytesReclaimed/Failed 用 omitempty,理由和
// gcResultEvent 一样)——深 GC 一旦进入第 3 步处理循环,中途失败也只通过
// Failed/FailedAtIndex/ErrorMessage 表达,不需要单独的 "error" type,§3.5
// 原有语义不变。
type deepGCResultEvent struct {
	Type           string `json:"type"`
	Reclaimed      int    `json:"reclaimed"`
	BytesReclaimed uint64 `json:"bytesReclaimed"`
	Failed         bool   `json:"failed"`
	FailedAtIndex  int    `json:"failedAtIndex,omitempty"`
	ErrorMessage   string `json:"errorMessage,omitempty"`
}

// handleRunDeepGC 实现 docs/slices/17-deep-gc.md §4.2/docs/slices/
// 45-gc-execution-progress.md §4 的 POST /api/v1/admin/gc/deep/run:
// requireSuperAdmin(§1 决策 6)。响应体从一次性 JSON 改成分块 NDJSON 流,
// 通过 RunDeepGC 的 onProgress 回调边执行边下发进度,是否进入流式模式的
// 判断方式和 handleRunGC 完全一样(第一次 onProgress 调用之前的失败,包括
// requireSuperAdmin/请求体校验/ErrNoWritableDevice/第 1 步账本清理阶段的
// 失败,都还没写过响应头,可以照常返回 400/409/500);一旦真实开始处理候选
// zone(RunDeepGC 内部第 3 步,状态码已经锁定 200),不管处理了几个都用流的
// 最后一行 result 表达 failed/failedAtIndex/errorMessage(§3.5)。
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

	stream := newGCStream(w)
	// 同 handleRunGC:断线不中止服务端执行,摘掉 ctx 的取消信号(见上面的注释)。
	result, err := s.ZoneWrite.RunDeepGC(context.WithoutCancel(r.Context()), req.Threshold, req.Count, func(done, total int) {
		stream.write(deepGCProgressEvent{Type: "progress", Done: done, Total: total})
	})

	if !stream.started {
		if err != nil {
			if errors.Is(err, zonewrite.ErrNoWritableDevice) {
				writeError(w, http.StatusConflict, codeNoWritableDevice, "没有找到唯一可写设备，请检查设备登记状态", time.Time{})
				return
			}
			if errors.Is(err, zonewrite.ErrGCAlreadyRunning) {
				writeError(w, http.StatusConflict, codeGCAlreadyRunning, "已经有一个 GC 在执行中，请等它完成后再试", time.Time{})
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
		return
	}

	// 进入过流式模式之后 RunDeepGC 的 err 恒为 nil(deepgc.go 文档注释:第 3
	// 步一旦开始,失败只通过 result.Failed 表达),终止行直接是 result。
	stream.write(deepGCResultEvent{
		Type:           "result",
		Reclaimed:      result.Reclaimed,
		BytesReclaimed: result.BytesReclaimed,
		Failed:         result.Failed,
		FailedAtIndex:  result.FailedAtIndex,
		ErrorMessage:   result.ErrorMessage,
	})
}

func mapAdminError(e *auth.AdminError) (status int, message string) {
	switch e.Code {
	case auth.CodeNotAuthenticated, auth.CodeAccountDisabled:
		return mapSessionError(&auth.LoginError{Code: e.Code})
	case auth.CodeForbidden:
		return http.StatusForbidden, "没有权限执行此操作"
	case auth.CodePasswordResetRequired:
		return http.StatusForbidden, "该账号需要先修改密码后才能继续"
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
