// 本文件测试 docs/slices/24-write-failure-notifications.md §4 的三个接口。
// 四个用例共用同一套 fixture,按顺序累积状态(List → MarkAllRead → Clear)。
// 当初这么写是因为每个 fixture 都要重新建表,开销高达 8~9 秒;切片 48
// (docs/slices/48-test-fixture-speedup.md)之后建表整包只做一次,这个理由
// 已经不成立,累积状态的写法保留只是因为它本身读起来是一条完整的用户动线。
package httpapi

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"zonevault/internal/messages"
)

// setupFailureMessagesTable 建出 failure_messages 表,重放它在生产环境经历过
// 的迁移序列(0016 建表 → 0030 换 UUID 主键 → 0040 加 kind/detail)。
func setupFailureMessagesTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	applyPrefixedMigration(t, db, prefix, "failure_messages", "failure_messages")
	applyPrefixedMigration(t, db, prefix, "failure_messages_ids_to_uuid", "failure_messages")
	applyPrefixedMigration(t, db, prefix, "failure_messages_add_kind", "failure_messages")
}

// newMessageTestServer 返回一个带真实 Auth+Messages 的 Server;表统一在
// createHTTPAPITables 里建,这里只做接线。
func newMessageTestServer(t *testing.T, prefix string) *Server {
	t.Helper()
	db := testDB(t)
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

// TestHandleListMessagesKindAndDetail 覆盖 docs/slices/
// 37-s3-scheduled-sync.md §4.3:write_failure 消息回显 path、省略 detail;
// sync_failure 消息回显 detail、省略 path(omitempty)。
func TestHandleListMessagesKindAndDetail(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newMessageTestServer(t, prefix)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	memberID := idOf(t, db, prefix, "member")

	if err := s.Messages.RecordFailure(testCtx(t), memberID, "/a.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if err := s.Messages.RecordSyncFailure(testCtx(t), memberID, "backup-nas ↔ my-offsite-backup"); err != nil {
		t.Fatalf("RecordSyncFailure: %v", err)
	}

	rec := doAdminRequest(t, s, s.handleListMessages, "GET", "/api/v1/messages", cookie, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 先按裸 map 解一遍,确认 omitempty 真的省略了字段,而不是序列化成空
	// 字符串("path":"")——两者对前端 JS 的意义不同(有 key 就能 .length 到
	// undefined 以外的值)。
	var raw struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw: %v, body = %s", err, rec.Body.String())
	}
	if len(raw.Items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(raw.Items))
	}
	// List 按 created_at 倒序,后插入的 sync_failure 排在前面。
	syncItem, writeItem := raw.Items[0], raw.Items[1]
	if syncItem["kind"] != "sync_failure" {
		t.Fatalf("syncItem[kind] = %v, want sync_failure", syncItem["kind"])
	}
	if syncItem["detail"] != "backup-nas ↔ my-offsite-backup" {
		t.Fatalf("syncItem[detail] = %v, want the bucket pair", syncItem["detail"])
	}
	if _, ok := syncItem["path"]; ok {
		t.Fatalf("syncItem has a \"path\" key = %v, want it omitted entirely", syncItem["path"])
	}
	if writeItem["kind"] != "write_failure" {
		t.Fatalf("writeItem[kind] = %v, want write_failure", writeItem["kind"])
	}
	if writeItem["path"] != "/a.txt" {
		t.Fatalf("writeItem[path] = %v, want /a.txt", writeItem["path"])
	}
	if _, ok := writeItem["detail"]; ok {
		t.Fatalf("writeItem has a \"detail\" key = %v, want it omitted entirely", writeItem["detail"])
	}
}
