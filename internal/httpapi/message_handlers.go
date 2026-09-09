// 本文件实现 docs/slices/24-write-failure-notifications.md §4 的三个接口:
// /api/v1/messages 及其子资源。鉴权是 requireAuthenticated——只要求会话
// 有效,不要求 is_admin,和文件管理那组接口一样;每个用户只能看到/操作自己
// 的失败消息,不接受调用方指定别的 user_id。
package httpapi

import (
	"net/http"
	"time"

	"github.com/google/uuid"
)

type messageResponse struct {
	ID        uuid.UUID `json:"id"`
	Kind      string    `json:"kind"`
	Path      string    `json:"path,omitempty"`
	Detail    string    `json:"detail,omitempty"`
	CreatedAt string    `json:"createdAt"`
	Read      bool      `json:"read"`
}

type listMessagesResponse struct {
	Items       []messageResponse `json:"items"`
	UnreadCount int               `json:"unreadCount"`
}

// handleListMessages 实现 GET /api/v1/messages:列出当前用户的失败消息,
// 按时间倒序,不分页(预期消息量很小)。
func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	items, unreadCount, err := s.Messages.List(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "服务器内部错误，请稍后重试", time.Time{})
		return
	}
	resp := listMessagesResponse{Items: make([]messageResponse, len(items)), UnreadCount: unreadCount}
	for i, m := range items {
		resp.Items[i] = messageResponse{
			ID:        m.ID,
			Kind:      m.Kind,
			Path:      m.Path,
			Detail:    m.Detail,
			CreatedAt: m.CreatedAt.UTC().Format(time.RFC3339),
			Read:      m.Read,
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleMarkAllMessagesRead 实现 POST /api/v1/messages/read-all:把当前
// 用户全部未读消息标记已读,消息本身保留,前端展开消息面板时调用。
func (s *Server) handleMarkAllMessagesRead(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	if err := s.Messages.MarkAllRead(r.Context(), userID); err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "服务器内部错误，请稍后重试", time.Time{})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleClearMessages 实现 DELETE /api/v1/messages:清空当前用户的全部
// 消息记录("清空"按钮)。
func (s *Server) handleClearMessages(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	if err := s.Messages.Clear(r.Context(), userID); err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "服务器内部错误，请稍后重试", time.Time{})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
