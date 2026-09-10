package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"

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
// mustChangePassword(切片 19,docs/slices/19-web-change-password.md §4)为
// true 时前端要强制跳转到改密页,登录本身不再因为这个原因返回失败。
type loginResponse struct {
	IsAdmin            bool `json:"isAdmin"`
	IsSuperAdmin       bool `json:"isSuperAdmin"`
	MustChangePassword bool `json:"mustChangePassword"`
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
		Secure:   s.CookieSecure || r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, loginResponse{
		IsAdmin:            result.IsAdmin,
		IsSuperAdmin:       result.IsSuperAdmin,
		MustChangePassword: result.MustChangePassword,
	})
}

// sessionResponse 是会话校验成功时的响应体;比 loginResponse 多一个
// username——登录时前端已经有表单里刚输入的用户名,这个接口是刷新场景下
// 前端唯一能拿到用户名的地方(docs/slices/03-session-restore.md §4)。
type sessionResponse struct {
	Username           string `json:"username"`
	IsAdmin            bool   `json:"isAdmin"`
	IsSuperAdmin       bool   `json:"isSuperAdmin"`
	MustChangePassword bool   `json:"mustChangePassword"`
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
		Username:           result.Username,
		IsAdmin:            result.IsAdmin,
		IsSuperAdmin:       result.IsSuperAdmin,
		MustChangePassword: result.MustChangePassword,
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
		Secure:   s.CookieSecure || r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
	writeOK(w)
}

func mapSessionError(e *auth.LoginError) (status int, message string) {
	switch e.Code {
	case auth.CodeNotAuthenticated:
		return http.StatusUnauthorized, "未登录或登录状态已失效"
	case auth.CodeAccountDisabled:
		return http.StatusForbidden, "该账号已被停用，请联系管理员重新开通"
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
	default:
		return http.StatusInternalServerError, "服务器内部错误，请稍后重试"
	}
}

// writePasswordResetRequired 是受保护接口强制改密拦截的统一错误响应
// (docs/slices/19-web-change-password.md §4),被 requireAuthenticated/
// requireAdmin 系列辅助函数共用。
func writePasswordResetRequired(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, auth.CodePasswordResetRequired, "该账号需要先修改密码后才能继续", time.Time{})
}

// requireAnySession 校验请求带有效会话,不检查 is_admin,也不做强制改密
// 拦截——是 requireAuthenticated 去掉 MustChangePassword 判断之后的版本,
// 专给 handleChangePassword 用:账号处于"需要先改密"状态时必须还能调通这一
// 个接口,否则就会自锁。额外返回原始 token,改密成功后 ChangePassword 要用
// 它在清理其它会话时排除当前这一行。
func (s *Server) requireAnySession(w http.ResponseWriter, r *http.Request) (userID uuid.UUID, token string, ok bool) {
	if c, err := r.Cookie(cookieName); err == nil {
		token = c.Value
	}
	result, sessErr := s.Auth.CheckSession(r.Context(), token)
	if sessErr != nil {
		status, message := mapSessionError(sessErr)
		writeError(w, status, sessErr.Code, message, time.Time{})
		return uuid.UUID{}, "", false
	}
	return result.UserID, token, true
}

type changePasswordRequest struct {
	CurrentPassword string `json:"currentPassword"`
	NewPassword     string `json:"newPassword"`
}

// handleChangePassword 实现 docs/slices/19-web-change-password.md §4 的
// POST /api/v1/auth/change-password。
func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	userID, token, ok := s.requireAnySession(w, r)
	if !ok {
		return
	}

	var req changePasswordRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, auth.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}

	if changeErr := s.Auth.ChangePassword(r.Context(), userID, req.CurrentPassword, req.NewPassword, token); changeErr != nil {
		status, message := mapChangePasswordError(changeErr)
		writeError(w, status, changeErr.Code, message, time.Time{})
		return
	}
	writeOK(w)
}

func mapChangePasswordError(e *auth.LoginError) (status int, message string) {
	switch e.Code {
	case auth.CodeInvalidRequest:
		return http.StatusBadRequest, "新密码至少需要 8 位"
	case auth.CodeOldPasswordIncorrect:
		return http.StatusBadRequest, "当前密码不正确"
	default:
		return http.StatusInternalServerError, "服务器内部错误，请稍后重试"
	}
}
