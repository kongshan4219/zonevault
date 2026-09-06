// 本文件测试 docs/slices/24-write-failure-notifications.md §4 的三个接口。
// 四个用例共用同一套 fixture(一次建表 + 一次登录),按顺序累积状态
// (List → MarkAllRead → Clear)而不是各自独立建表——内部包实测每个真实
// MySQL fixture 的建表+登录开销在这台机器上高达 8~9 秒,四份独立 fixture
// 会把这个已经逼近 Go 默认 600s 测试超时的包(§ AGENTS.md §7 的
// `go test ./...` 门禁不带 -timeout)直接推过界。
package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"zonevault/internal/messages"
)

// newMessageTestServer 建好一张专属的 failure_messages 表,返回一个带真实
// Auth+Messages 的 Server。
func newMessageTestServer(t *testing.T, prefix string) *Server {
	t.Helper()
	db := testDB(t)
	applyPrefixedMigration(t, db, prefix, "failure_messages", "failure_messages")
	applyPrefixedMigration(t, db, prefix, "failure_messages_ids_to_uuid", "failure_messages")
	s := newTestServer(db, prefix, epoch)
	s.Messages = &messages.Service{DB: db, Table: prefix + "failure_messages", Now: func() time.Time { return epoch }}
	return s
}

func decodeListMessages(t *testing.T, rec *httptest.ResponseRecorder) listMessagesResponse {
	t.Helper()
	var resp listMessagesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode listMessagesResponse: %v, body = %s", err, rec.Body.String())
	}
	return resp
}

func TestMessageHandlers(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	insertUser(t, db, prefix, "other", "correct horse")
	s := newMessageTestServer(t, prefix)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	memberID := idOf(t, db, prefix, "member")
	otherID := idOf(t, db, prefix, "other")

	t.Run("RequiresAuthentication", func(t *testing.T) {
		rec := doAdminRequest(t, s, s.handleListMessages, "GET", "/api/v1/messages", nil, "", "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	// 下面三个子测试按顺序在同一份 fixture 上累积状态:先造出 user 1 的两条
	// 未读 + user 2 的一条,再验证 List/未读数隔离,再验证 MarkAllRead 保留
	// 列表只清角标,最后验证 Clear 只删自己的、不动 user 2 的那条。
	t.Run("ListReturnsOnlyOwnMessagesWithUnreadCount", func(t *testing.T) {
		if err := s.Messages.RecordFailure(testCtx(t), memberID, "/a.txt"); err != nil {
			t.Fatalf("RecordFailure: %v", err)
		}
		if err := s.Messages.RecordFailure(testCtx(t), memberID, "/b.txt"); err != nil {
			t.Fatalf("RecordFailure: %v", err)
		}
		if err := s.Messages.RecordFailure(testCtx(t), otherID, "/other-user.txt"); err != nil {
			t.Fatalf("RecordFailure: %v", err)
		}

		rec := doAdminRequest(t, s, s.handleListMessages, "GET", "/api/v1/messages", cookie, "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		resp := decodeListMessages(t, rec)
		if len(resp.Items) != 2 || resp.UnreadCount != 2 {
			t.Fatalf("resp = %+v, want 2 items / unreadCount=2", resp)
		}
		for _, it := range resp.Items {
			if it.Read {
				t.Errorf("item %+v: Read = true, want false before read-all", it)
			}
			if it.CreatedAt == "" {
				t.Errorf("item %+v: CreatedAt is empty", it)
			}
		}
	})

	t.Run("MarkAllReadKeepsThemListedButUnreadCountDropsToZero", func(t *testing.T) {
		rec := doAdminRequest(t, s, s.handleMarkAllMessagesRead, "POST", "/api/v1/messages/read-all", cookie, "", "")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}

		listRec := doAdminRequest(t, s, s.handleListMessages, "GET", "/api/v1/messages", cookie, "", "")
		resp := decodeListMessages(t, listRec)
		if resp.UnreadCount != 0 {
			t.Fatalf("unreadCount = %d, want 0 after read-all", resp.UnreadCount)
		}
		if len(resp.Items) != 2 {
			t.Fatalf("items = %+v, want the same 2 items still listed (marked read, not deleted)", resp.Items)
		}
		for _, it := range resp.Items {
			if !it.Read {
				t.Errorf("item %+v: Read = false, want true after read-all", it)
			}
		}
	})

	t.Run("ClearRemovesOnlyOwnMessages", func(t *testing.T) {
		rec := doAdminRequest(t, s, s.handleClearMessages, "DELETE", "/api/v1/messages", cookie, "", "")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}

		items, unread, err := s.Messages.List(testCtx(t), memberID)
		if err != nil {
			t.Fatalf("List(user 1): %v", err)
		}
		if len(items) != 0 || unread != 0 {
			t.Fatalf("user 1 after Clear: items=%d unread=%d, want 0/0", len(items), unread)
		}

		otherItems, otherUnread, err := s.Messages.List(testCtx(t), otherID)
		if err != nil {
			t.Fatalf("List(user 2): %v", err)
		}
		if len(otherItems) != 1 || otherUnread != 1 {
			t.Fatalf("user 2 after user 1's Clear: items=%d unread=%d, want 1/1 (Clear must not touch other users)", len(otherItems), otherUnread)
		}
	})
}
