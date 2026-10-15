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
	"zonevault/internal/auth"
	"zonevault/internal/files"
)

func TestSearchNavigationHTTPContract(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	insertUser(t, db, prefix, "other", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	otherCookie := loginAndGetCookie(t, s, "other", "correct horse")
	owner := idOf(t, db, prefix, "member")
	other := idOf(t, db, prefix, "other")
	ctx := context.Background()
	folder, err := s.Files.CreateFolder(ctx, owner, nil, "项目")
	if err != nil {
		t.Fatal(err)
	}
	deep, err := s.Files.CreateFolder(ctx, owner, &folder.ID, "设计")
	if err != nil {
		t.Fatal(err)
	}
	var target files.Node
	for i := 0; i < 211; i++ {
		target, err = s.Files.CreateFile(ctx, owner, &deep.ID, fmt.Sprintf("match-%03d", i), 1, uuid.New())
		if err != nil {
			t.Fatal(err)
		}
	}
	foreign, err := s.Files.CreateFile(ctx, other, nil, "match-other", 1, uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	mux := NewMux(s.Auth, s.Devices, s.Files, s.UploadCache, s.ZoneWrite, nil, nil, nil, false)
	get := func(url string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, url, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct {
		qs    string
		count int
		first string
	}{
		{"", 8, "match-000"}, {"&page=2&pageSize=50", 50, "match-050"}, {"&page=5&pageSize=50", 11, "match-200"},
		{"&page=0&pageSize=-1", 8, "match-000"}, {"&page=abc&pageSize=abc", 8, "match-000"},
		{"&page=999999999999999999999999&pageSize=99999999999999999999999", 8, "match-000"},
		{"&page=1&pageSize=201", 200, "match-000"}, {"&page=9223372036854775807&pageSize=200", 0, ""},
	} {
		res := decodeGlobalSearch(t, get("/api/v1/files/search?q=MATCH"+tc.qs, cookie))
		if res.Total != 211 || len(res.Items) != tc.count {
			t.Fatalf("%s: %+v", tc.qs, res)
		}
		if tc.count > 0 && (res.Items[0].Name != tc.first || res.Items[0].Path != "/项目/设计") {
			t.Fatalf("%s: first %+v", tc.qs, res.Items[0])
		}
	}
	res := decodeGlobalSearch(t, get("/api/v1/files/search?q=match&pageSize=200", otherCookie))
	if res.Total != 1 || res.Items[0].ID != foreign.ID {
		t.Fatalf("other: %+v", res)
	}
	for _, id := range []uuid.UUID{target.ID, deep.ID} {
		w := get("/api/v1/files/"+id.String()+"/location", cookie)
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		var loc fileLocationResponse
		if err := json.Unmarshal(w.Body.Bytes(), &loc); err != nil {
			t.Fatal(err)
		}
		if loc.Folder.ID != deep.ID || len(loc.Breadcrumbs) != 2 || loc.Breadcrumbs[0].ID != folder.ID || loc.Breadcrumbs[1].ID != deep.ID {
			t.Fatalf("path %+v", loc)
		}
	}
	listing := decodeListFiles(t, get("/api/v1/files?parentId="+deep.ID.String()+"&pageSize=10", cookie))
	if len(listing.Breadcrumbs) != 2 || listing.Total != 211 || len(listing.Items) != 10 {
		t.Fatalf("list %+v", listing)
	}
	root := get("/api/v1/files", cookie)
	if !strings.Contains(root.Body.String(), `"breadcrumbs":[]`) {
		t.Fatal(root.Body.String())
	}
	if _, err := s.Files.Move(ctx, owner, target.ID, "renamed", nil); err != nil {
		t.Fatal(err)
	}
	moved := get("/api/v1/files/"+target.ID.String()+"/location", cookie)
	if !strings.Contains(moved.Body.String(), `"folder":null`) || !strings.Contains(moved.Body.String(), `"name":"renamed"`) {
		t.Fatal(moved.Body.String())
	}
	if err := s.Files.Delete(ctx, owner, target.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"invalid", uuid.New().String(), target.ID.String(), foreign.ID.String()} {
		w := get("/api/v1/files/"+id+"/location", cookie)
		if w.Code != 404 || decodeError(t, w).Error.Code != "NOT_FOUND" {
			t.Fatalf("404 boundary: %d %s", w.Code, w.Body.String())
		}
	}
	paths := []string{"/api/v1/files/search?q=match", "/api/v1/files/" + deep.ID.String() + "/location"}
	for _, url := range paths {
		if w := get(url, nil); w.Code != 401 {
			t.Fatalf("unauth %d", w.Code)
		}
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("UPDATE `%susers` SET must_change_password = 1 WHERE id = ?", prefix), owner[:]); err != nil {
		t.Fatal(err)
	}
	for _, url := range paths {
		if w := get(url, cookie); w.Code != 403 {
			t.Fatalf("reset %d", w.Code)
		}
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("UPDATE `%susers` SET must_change_password = 0, state = ? WHERE id = ?", prefix), auth.StateDisabled, owner[:]); err != nil {
		t.Fatal(err)
	}
	for _, url := range paths {
		if w := get(url, cookie); w.Code != 403 || decodeError(t, w).Error.Code != auth.CodeAccountDisabled {
			t.Fatalf("disabled %d", w.Code)
		}
	}
}
