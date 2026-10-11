package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"zonevault/internal/files"
)

func TestReviewBatchHTTPPageSelection(t *testing.T) {
	for _, op := range []string{"move", "delete", "restore", "purge"} {
		t.Run(op, func(t *testing.T) {
			db, prefix := newFixture(t)
			insertUser(t, db, prefix, "member", "correct horse")
			s := newFileTestServer(t, db, prefix, epoch)
			cookie := loginAndGetCookie(t, s, "member", "correct horse")
			owner := idOf(t, db, prefix, "member")
			ids := make([]uuid.UUID, 200)
			for i := range ids {
				n, err := s.Files.CreateFile(context.Background(), owner, nil, fmt.Sprintf("item-%03d", i), 1, uuid.New())
				if err != nil {
					t.Fatal(err)
				}
				ids[i] = n.ID
			}
			payload := map[string]any{"ids": ids}
			handler := s.handleBatchDeleteFiles
			want := 204
			if op == "move" {
				dest, err := s.Files.CreateFolder(context.Background(), owner, nil, "dest")
				if err != nil {
					t.Fatal(err)
				}
				payload["parentId"] = dest.ID
				handler = s.handleBatchMoveFiles
				want = 200
			}
			if op == "restore" || op == "purge" {
				if err := s.Files.BatchDelete(context.Background(), owner, ids); err != nil {
					t.Fatal(err)
				}
				handler = s.handlePurgeFiles
				if op == "restore" {
					handler = s.handleRestoreFiles
					want = 200
				}
			}
			body, _ := json.Marshal(payload)
			if len(body) <= 4096 {
				t.Fatalf("short fixture: %d", len(body))
			}
			rec := doAdminRequest(t, s, handler, "POST", "/", cookie, string(body), "")
			if rec.Code != want {
				t.Fatalf("%d bytes: status %d: %s", len(body), rec.Code, rec.Body.String())
			}
			_, live, total, err := s.Files.ListChildren(context.Background(), owner, nil, files.ListChildrenParams{})
			if err != nil {
				t.Fatal(err)
			}
			if op == "move" {
				dest := payload["parentId"].(uuid.UUID)
				_, moved, n, err := s.Files.ListChildren(context.Background(), owner, &dest, files.ListChildrenParams{})
				if err != nil || n != 200 {
					t.Fatalf("moved %d: %v", n, err)
				}
				for _, node := range moved {
					if node.OwnerID != owner || node.ParentID == nil || *node.ParentID != dest {
						t.Fatalf("bad moved node: %+v", node)
					}
				}
			}
			_, trashed, ferr := s.Files.ListTrash(context.Background(), owner, files.ListTrashParams{})
			expectedTrash := 0
			if op == "delete" {
				expectedTrash = 200
			}
			if ferr != nil || trashed != expectedTrash {
				t.Fatalf("trash total=%d want=%d err=%v", trashed, expectedTrash, ferr)
			}
			if op == "restore" && len(live) != 200 {
				t.Fatalf("restored %d", len(live))
			}
			if (op == "delete" || op == "purge") && total != 0 {
				t.Fatalf("remaining: %d", total)
			}
		})
	}
}

func TestReviewBatchBodyBoundaries(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	for _, h := range []http.HandlerFunc{s.handleBatchMoveFiles, s.handleBatchDeleteFiles, s.handleRestoreFiles, s.handlePurgeFiles} {
		for _, suffix := range []string{strings.Repeat(" ", 1<<20), " {}"} {
			body := `{"ids":["` + uuid.NewString() + `"]}` + suffix
			rec := doAdminRequest(t, s, h, "POST", "/", cookie, body, "")
			if rec.Code != 400 {
				t.Fatalf("oversized/trailing request accepted: %d", rec.Code)
			}
		}
	}
}

func TestReviewRestoreHTTPShareIsolation(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprint(shared), func(t *testing.T) {
			db, prefix := newFixture(t)
			insertUser(t, db, prefix, "member", "correct horse")
			insertUser(t, db, prefix, "other", "correct horse")
			s := newFileTestServer(t, db, prefix, epoch)
			cookie := loginAndGetCookie(t, s, "member", "correct horse")
			aID := idOf(t, db, prefix, "member")
			bID := idOf(t, db, prefix, "other")
			ctx := context.Background()
			a, err := s.Files.CreateFolder(ctx, aID, nil, "docs")
			if err != nil {
				t.Fatal(err)
			}
			b, err := s.Files.CreateFolder(ctx, bID, nil, "docs")
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range []files.Node{a, b} {
				if _, err := s.Files.CreateFile(ctx, n.OwnerID, &n.ID, "private-"+n.OwnerID.String(), 1, uuid.New()); err != nil {
					t.Fatal(err)
				}
			}
			token := ""
			if shared {
				b, err = s.Files.SetShare(ctx, bID, b.ID, nil)
				if err != nil {
					t.Fatal(err)
				}
				token = b.Share.Token
				rec := doPublicSharedRequest(t, s, token, "", nil)
				if rec.Code != 200 || !strings.Contains(rec.Body.String(), "private-"+bID.String()) {
					t.Fatal("foreign share fixture invalid")
				}
			}
			if err := s.Files.Delete(ctx, aID, a.ID); err != nil {
				t.Fatal(err)
			}
			rec := doAdminRequest(t, s, s.handleRestoreFiles, "POST", "/api/v1/files/trash/restore", cookie, fmt.Sprintf(`{"ids":["%s"]}`, a.ID), "")
			if rec.Code != 200 {
				t.Fatalf("restore: %d %s", rec.Code, rec.Body.String())
			}
			var nodes []fileNodeResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &nodes); err != nil {
				t.Fatal(err)
			}
			if len(nodes) != 1 || nodes[0].ID == b.ID || nodes[0].Share != nil || strings.Contains(rec.Body.String(), b.ID.String()) || (token != "" && strings.Contains(rec.Body.String(), token)) {
				t.Fatalf("foreign capability leaked: %s", rec.Body.String())
			}
			if err := s.Files.LoadAll(ctx); err != nil {
				t.Fatal(err)
			}
			_, own, total, err := s.Files.ListChildren(ctx, aID, &nodes[0].ID, files.ListChildrenParams{})
			if err != nil || total != 1 || own[0].OwnerID != aID {
				t.Fatalf("reloaded tree: %v %v", own, err)
			}
			denied := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files?parentId="+b.ID.String(), cookie, "", "")
			if denied.Code != 404 {
				t.Fatalf("foreign list: %d", denied.Code)
			}
		})
	}
}

func TestReviewBatchExactLimit(t *testing.T) {
	body := `{"ids":["` + uuid.NewString() + `"]}`
	for _, extra := range []int{0, 1} {
		req := httptest.NewRequest("POST", "/", strings.NewReader(body+strings.Repeat(" ", maxBatchBodyBytes-len(body)+extra)))
		var got batchDeleteRequest
		err := decodeBatchRequest(httptest.NewRecorder(), req, &got)
		if (err != nil) != (extra == 1) {
			t.Fatalf("extra %d: %v", extra, err)
		}
		if extra == 0 && len(got.IDs) != 1 {
			t.Fatal("IDs truncated")
		}
	}
}

func TestReviewPaginationHTTP(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	for _, h := range []http.HandlerFunc{s.handleListFiles, s.handleListTrash} {
		rec := doAdminRequest(t, s, h, "GET", fmt.Sprintf("/api/v1/files?page=%d&pageSize=2", int(^uint(0)>>1)), cookie, "", "")
		if rec.Code != 200 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var got struct {
			Items []json.RawMessage `json:"items"`
			Total int               `json:"total"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Items == nil || len(got.Items) != 0 || got.Total != 0 {
			t.Fatalf("response: %s", rec.Body.String())
		}
	}
}
