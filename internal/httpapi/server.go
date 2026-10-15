// httpapi 包实现 docs/slices/01-login.md §5 以及(建好之后的)docs/HTTP_API.md
// 里描述的版本化 HTTP API:/api/v1/ 下的 JSON 请求/响应体,以及统一的一套
// 错误信封结构。
package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"zonevault/internal/auth"
	"zonevault/internal/devices"
	"zonevault/internal/files"
	"zonevault/internal/messages"
	"zonevault/internal/s3"
	"zonevault/internal/s3sync"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// cookieName 是这个切片之后所有切片都会用来做身份认证的会话 Cookie。
const cookieName = "zv_session"

// maxBodyBytes 限制这个 API 解析 JSON 的请求体大小;登录请求体就两个短字符串,
// 不会超过这个值。
const maxBodyBytes = 4096

// Server 持有 HTTP handler 需要用到的依赖。
type Server struct {
	CookieSecure bool
	Auth         *auth.Service
	Devices      *devices.Service
	Files        *files.Service
	UploadCache  *uploadcache.Service
	ZoneWrite    *zonewrite.Service
	Messages     *messages.Service
	S3           *s3.Service
	S3Sync       *s3sync.Service
}

// NewMux 构建这套版本化 API 的 HTTP handler。方法+路径的路由用标准库
// ServeMux 自带的模式匹配语法(Go 1.22+),不需要额外引入路由库。
// cookieSecure 由配置显式控制 HTTPS 代理部署，不信任客户端的转发头。
func NewMux(authService *auth.Service, devicesService *devices.Service, filesService *files.Service, uploadCacheService *uploadcache.Service, zoneWriteService *zonewrite.Service, messagesService *messages.Service, s3Service *s3.Service, s3SyncService *s3sync.Service, cookieSecure bool) http.Handler {
	s := &Server{Auth: authService, Devices: devicesService, Files: filesService, UploadCache: uploadCacheService, ZoneWrite: zoneWriteService, Messages: messagesService, S3: s3Service, S3Sync: s3SyncService}
	s.CookieSecure = cookieSecure
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("GET /api/v1/auth/session", s.handleSession)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	mux.HandleFunc("POST /api/v1/auth/change-password", s.handleChangePassword)
	// docs/slices/11-admin-dashboard.md §4:后台看板聚合,拼已有五个服务的
	// 读方法,鉴权同下面几组 requireAdmin 接口。
	mux.HandleFunc("GET /api/v1/admin/overview", s.handleAdminOverview)
	// docs/slices/04-admin-console.md §5:后台用户管理,鉴权见 requireAdmin。
	mux.HandleFunc("GET /api/v1/admin/users", s.handleListUsers)
	mux.HandleFunc("POST /api/v1/admin/users", s.handleCreateUser)
	mux.HandleFunc("POST /api/v1/admin/users/{id}/disable", s.handleDisableUser)
	mux.HandleFunc("POST /api/v1/admin/users/{id}/enable", s.handleEnableUser)
	mux.HandleFunc("POST /api/v1/admin/users/{id}/role", s.handleSetUserRole)
	mux.HandleFunc("POST /api/v1/admin/users/{id}/reset-password", s.handleResetPassword)
	mux.HandleFunc("POST /api/v1/admin/users/{id}/unlock", s.handleUnlockUser)
	// docs/slices/06-device-discovery.md §4:设备发现与登记,同样要求
	// requireAdmin。"scan"/"probe" 是字面量路径,和 "{id}" 通配符按 Go 1.22+
	// ServeMux 的规则共存不冲突——同一位置字面量段的优先级高于通配符段,见
	// device_handlers_test.go 里对真实 mux 的验证。
	mux.HandleFunc("GET /api/v1/admin/devices/scan", s.handleScanDevices)
	mux.HandleFunc("GET /api/v1/admin/devices/probe", s.handleProbeDevice)
	mux.HandleFunc("GET /api/v1/admin/devices", s.handleListDevices)
	mux.HandleFunc("POST /api/v1/admin/devices", s.handleRegisterDevice)
	mux.HandleFunc("GET /api/v1/admin/devices/{id}", s.handleGetDevice)
	mux.HandleFunc("DELETE /api/v1/admin/devices/{id}", s.handleUnregisterDevice)
	mux.HandleFunc("POST /api/v1/admin/devices/{id}/format", s.handleFormatDevice)
	// docs/slices/13-shallow-gc.md §4:管理员手动触发浅 GC。鉴权按
	// docs/slices/17-deep-gc.md §1 决策 6 从 requireAdmin 提升到
	// requireSuperAdmin,和新增的深 GC 两个接口统一到同一档权限。
	mux.HandleFunc("POST /api/v1/admin/gc/run", s.handleRunGC)
	// docs/slices/14-zone-usage.md §4:唯一可写设备的 zone 用量只读快照,
	// requireAdmin 即可,不受深 GC 鉴权收紧影响(纯展示,不是真实设备写入/
	// 擦除操作)。
	mux.HandleFunc("GET /api/v1/admin/zones/usage", s.handleZoneUsage)
	// docs/slices/17-deep-gc.md §4:深 GC 候选查询与执行,均
	// requireSuperAdmin(§1 决策 6)。
	mux.HandleFunc("GET /api/v1/admin/gc/deep/candidates", s.handleDeepGCCandidates)
	mux.HandleFunc("POST /api/v1/admin/gc/deep/run", s.handleRunDeepGC)
	// docs/slices/08-file-browser.md §4:文件管理接口,鉴权是
	// requireAuthenticated(任意登录用户,不要求 is_admin)。"folders"/"upload"
	// 和 "{id}" 通配符共存的道理与上面的 "scan"/"probe" 一致。
	mux.HandleFunc("GET /api/v1/files", s.handleListFiles)
	// docs/slices/43-global-file-search.md §4:全局跨目录搜索,同样是比 "{id}"
	// 更长的字面量路径,共存道理不变。
	mux.HandleFunc("GET /api/v1/files/search", s.handleSearchFiles)
	mux.HandleFunc("GET /api/v1/files/{id}/location", s.handleFileLocation)
	// docs/slices/44-storage-stats-and-trash-retention.md §4:当前用户的存储
	// 用量统计,同样是比 "{id}" 更长的字面量路径,共存道理不变。
	mux.HandleFunc("GET /api/v1/files/stats", s.handleUserStats)
	mux.HandleFunc("POST /api/v1/files/folders", s.handleCreateFolder)
	mux.HandleFunc("POST /api/v1/files/upload", s.handleUploadFile)
	// docs/slices/09-upload-cache.md §4.1:免传快速路径,"upload/commit" 是
	// 比 "upload" 更长的字面量路径,和上面 "scan"/"probe" 共存的道理一致。
	mux.HandleFunc("POST /api/v1/files/upload/commit", s.handleUploadCommit)
	mux.HandleFunc("GET /api/v1/files/{id}/content", s.handleDownloadFile)
	mux.HandleFunc("POST /api/v1/files/archive", s.handleArchiveFiles)
	mux.HandleFunc("POST /api/v1/files/{id}/move", s.handleMoveFile)
	// docs/slices/33-file-share-links.md §4.1/§4.2:"{id}/share" 同样是比
	// "{id}" 更长的字面量路径,共存道理不变。替代切片 29 的 "{id}/public"。
	mux.HandleFunc("POST /api/v1/files/{id}/share", s.handleSetShare)
	mux.HandleFunc("DELETE /api/v1/files/{id}/share", s.handleRevokeShare)
	mux.HandleFunc("DELETE /api/v1/files/{id}", s.handleDeleteFile)
	// docs/slices/22-batch-file-operations.md §4:批量移动/删除,同样是
	// "batch/move"/"batch/delete" 字面量路径先于 "{id}" 通配符匹配。
	mux.HandleFunc("POST /api/v1/files/batch/move", s.handleBatchMoveFiles)
	mux.HandleFunc("POST /api/v1/files/batch/delete", s.handleBatchDeleteFiles)
	// docs/slices/23-recycle-bin.md §4:回收站——"trash"、"trash/restore" 等
	// 同样是比 "{id}" 更长的字面量路径,共存道理不变。DELETE /api/v1/files/{id}
	// 与批量删除的 Service 行为已经改成软删除,HTTP 路由和响应形状不变。
	mux.HandleFunc("GET /api/v1/files/trash", s.handleListTrash)
	mux.HandleFunc("POST /api/v1/files/trash/restore", s.handleRestoreFiles)
	mux.HandleFunc("POST /api/v1/files/trash/purge", s.handlePurgeFiles)
	mux.HandleFunc("POST /api/v1/files/trash/empty", s.handleEmptyTrash)
	// docs/slices/24-write-failure-notifications.md §4:写入失败消息通知,
	// requireAuthenticated,每个用户只能看到/操作自己的消息。
	mux.HandleFunc("GET /api/v1/messages", s.handleListMessages)
	mux.HandleFunc("POST /api/v1/messages/read-all", s.handleMarkAllMessagesRead)
	mux.HandleFunc("DELETE /api/v1/messages", s.handleClearMessages)
	// docs/slices/25-s3-endpoint-and-buckets.md §4.1:S3 密钥与桶的 Web 管理
	// 接口,requireAuthenticated,每个用户只能看到/操作自己的密钥和桶。原生
	// S3 协议端点(§4.2)是独立监听器,不挂在这个 mux 上。
	mux.HandleFunc("GET /api/v1/s3/credentials", s.handleListS3Credentials)
	mux.HandleFunc("POST /api/v1/s3/credentials", s.handleCreateS3Credential)
	mux.HandleFunc("DELETE /api/v1/s3/credentials/{id}", s.handleRevokeS3Credential)
	mux.HandleFunc("GET /api/v1/s3/buckets", s.handleListS3Buckets)
	mux.HandleFunc("POST /api/v1/s3/buckets", s.handleCreateS3Bucket)
	mux.HandleFunc("DELETE /api/v1/s3/buckets/{id}", s.handleDeleteS3Bucket)
	mux.HandleFunc("PUT /api/v1/s3/buckets/{id}/public-read", s.handleSetS3BucketPublicRead)
	// docs/slices/36-s3-bucket-sync.md §4.4:S3 桶双向同步的 Web 管理接口,
	// requireAuthenticated,每个用户只能看到/操作自己的同步目标。
	// "test-connection"/"{id}/test-connection"/"{id}/run" 和上面
	// "scan"/"probe"/"{id}" 共存的道理一致:同一位置字面量段优先于通配符段。
	mux.HandleFunc("GET /api/v1/s3-sync/targets", s.handleListS3SyncTargets)
	mux.HandleFunc("POST /api/v1/s3-sync/targets", s.handleCreateS3SyncTarget)
	mux.HandleFunc("POST /api/v1/s3-sync/targets/test-connection", s.handleTestS3SyncConnectionNew)
	mux.HandleFunc("PATCH /api/v1/s3-sync/targets/{id}", s.handleUpdateS3SyncTarget)
	mux.HandleFunc("DELETE /api/v1/s3-sync/targets/{id}", s.handleDeleteS3SyncTarget)
	mux.HandleFunc("POST /api/v1/s3-sync/targets/{id}/test-connection", s.handleTestS3SyncConnectionExisting)
	mux.HandleFunc("GET /api/v1/s3-sync/targets/{id}/preview", s.handlePreviewS3Sync)
	mux.HandleFunc("POST /api/v1/s3-sync/targets/{id}/run", s.handleRunS3Sync)
	return mux
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code        string `json:"code"`
	Message     string `json:"message"`
	LockedUntil string `json:"lockedUntil,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code, message string, lockedUntil time.Time) {
	body := errorBody{Code: code, Message: message}
	if !lockedUntil.IsZero() {
		body.LockedUntil = lockedUntil.UTC().Format(time.RFC3339)
	}
	writeJSON(w, status, errorEnvelope{Error: body})
}

func writeOK(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, struct{}{})
}
