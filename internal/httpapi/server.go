// Package httpapi implements the versioned HTTP API described in
// docs/slices/01-login.md §5 and (once it exists) docs/HTTP_API.md: JSON
// request/response bodies under /api/v1/, and a single error envelope shape
// for every failure.
package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"zonevault/internal/auth"
)

// cookieName is the session cookie every slice after this one authenticates
// against.
const cookieName = "zv_session"

// maxBodyBytes bounds request bodies this API parses as JSON; the login
// payload is two short strings and never needs to be larger than this.
const maxBodyBytes = 4096

// Server holds the dependencies HTTP handlers need.
type Server struct {
	Auth *auth.Service
}

// NewMux builds the HTTP handler for the versioned API. Method+path routing
// uses the standard library's ServeMux pattern syntax (Go 1.22+), so no
// router dependency is needed.
func NewMux(authService *auth.Service) http.Handler {
	s := &Server{Auth: authService}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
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
