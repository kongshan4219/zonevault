package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"zonevault/internal/auth"
)

// sessionCookieMaxAge 是 Cookie 的 Max-Age:12 小时,和 auth.Service 默认的
// SessionTTL 一致。这里没有直接引用那个值,因为 Cookie 是在 Login 返回之前
// 就写好的;两处各自独立地固定成 docs/slices/01-login.md §5/§1 确认过的
// 同一个数字,而不是在代码层面耦合。
const sessionCookieMaxAge = 12 * 60 * 60

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// loginResponse 是登录成功时的响应体;isAdmin 决定 Web 端是否展示"后台管理"
// 入口,isSuperAdmin 决定切片 07 的破坏性格式化操作是否可用。
type loginResponse struct {
	IsAdmin      bool `json:"isAdmin"`
	IsSuperAdmin bool `json:"isSuperAdmin"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, auth.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}

	result, loginErr := s.Auth.Login(r.Context(), req.Username, req.Password)
	if loginErr != nil {
		status, message := mapLoginError(loginErr)
		writeError(w, status, loginErr.Code, message, loginErr.LockedUntil)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    result.SessionToken,
		Path:     "/",
		MaxAge:   sessionCookieMaxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, loginResponse{IsAdmin: result.IsAdmin, IsSuperAdmin: result.IsSuperAdmin})
}

// sessionResponse 是会话校验成功时的响应体;比 loginResponse 多一个
// username——登录时前端已经有表单里刚输入的用户名,这个接口是刷新场景下
// 前端唯一能拿到用户名的地方(docs/slices/03-session-restore.md §4)。
type sessionResponse struct {
	Username     string `json:"username"`
	IsAdmin      bool   `json:"isAdmin"`
	IsSuperAdmin bool   `json:"isSuperAdmin"`
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	var token string
	if c, err := r.Cookie(cookieName); err == nil {
		token = c.Value
	}

	result, sessionErr := s.Auth.CheckSession(r.Context(), token)
	if sessionErr != nil {
		status, message := mapSessionError(sessionErr)
		writeError(w, status, sessionErr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, sessionResponse{
		Username:     result.Username,
		IsAdmin:      result.IsAdmin,
		IsSuperAdmin: result.IsSuperAdmin,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	var token string
	if c, err := r.Cookie(cookieName); err == nil {
		token = c.Value
	}
	if err := s.Auth.Logout(r.Context(), token); err != nil {
		writeError(w, http.StatusInternalServerError, auth.CodeInternal, "服务器内部错误，请稍后重试", time.Time{})
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	writeOK(w)
}

func mapSessionError(e *auth.LoginError) (status int, message string) {
	switch e.Code {
	case auth.CodeNotAuthenticated:
		return http.StatusUnauthorized, "未登录或登录状态已失效"
	default:
		return http.StatusInternalServerError, "服务器内部错误，请稍后重试"
	}
}

func mapLoginError(e *auth.LoginError) (status int, message string) {
	switch e.Code {
	case auth.CodeInvalidRequest:
		return http.StatusBadRequest, "用户名或密码不能为空"
	case auth.CodeInvalidCredentials:
		return http.StatusUnauthorized, "用户名或密码不正确"
	case auth.CodeAccountLocked:
		return http.StatusUnauthorized, "登录失败次数过多，账号已临时锁定"
	case auth.CodeAccountDisabled:
		return http.StatusForbidden, "该账号已被停用，请联系管理员重新开通"
	case auth.CodePasswordResetRequired:
		return http.StatusForbidden, "该账号需要先在服务器本机执行命令行设置密码"
	default:
		return http.StatusInternalServerError, "服务器内部错误，请稍后重试"
	}
}
