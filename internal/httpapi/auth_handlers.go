package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"zonevault/internal/auth"
)

// sessionCookieMaxAge is the Cookie's Max-Age: 12 hours, matching
// auth.Service's default SessionTTL. It is not derived from that value
// because the Cookie is written before Login returns, and the two are
// independently pinned to the same confirmed number in
// docs/slices/01-login.md §5/§1 rather than coupled in code.
const sessionCookieMaxAge = 12 * 60 * 60

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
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
	writeOK(w)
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
