// httpapi 包实现 docs/slices/01-login.md §5 以及(建好之后的)docs/HTTP_API.md
// 里描述的版本化 HTTP API:/api/v1/ 下的 JSON 请求/响应体,以及统一的一套
// 错误信封结构。
package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"zonevault/internal/auth"
)

// cookieName 是这个切片之后所有切片都会用来做身份认证的会话 Cookie。
const cookieName = "zv_session"

// maxBodyBytes 限制这个 API 解析 JSON 的请求体大小;登录请求体就两个短字符串,
// 不会超过这个值。
const maxBodyBytes = 4096

// Server 持有 HTTP handler 需要用到的依赖。
type Server struct {
	Auth *auth.Service
}

// NewMux 构建这套版本化 API 的 HTTP handler。方法+路径的路由用标准库
// ServeMux 自带的模式匹配语法(Go 1.22+),不需要额外引入路由库。
func NewMux(authService *auth.Service) http.Handler {
	s := &Server{Auth: authService}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("GET /api/v1/auth/session", s.handleSession)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	// docs/slices/04-admin-console.md §5:后台用户管理,鉴权见 requireAdmin。
	mux.HandleFunc("GET /api/v1/admin/users", s.handleListUsers)
	mux.HandleFunc("POST /api/v1/admin/users", s.handleCreateUser)
	mux.HandleFunc("POST /api/v1/admin/users/{id}/disable", s.handleDisableUser)
	mux.HandleFunc("POST /api/v1/admin/users/{id}/enable", s.handleEnableUser)
	mux.HandleFunc("POST /api/v1/admin/users/{id}/role", s.handleSetUserRole)
	mux.HandleFunc("POST /api/v1/admin/users/{id}/reset-password", s.handleResetPassword)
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
