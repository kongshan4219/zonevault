package webui

import (
	"io/fs"
	"net/http/httptest"
	"testing"
)

func TestHandlerServesIndexAtRoot(t *testing.T) {
	h, err := Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() == 0 {
		t.Error("body is empty, want the built index.html")
	}
}

func TestHandlerFallsBackToIndexForUnknownPaths(t *testing.T) {
	// 切片 04(docs/slices/04-admin-console.md §1 决策 3)引入前端路由后,
	// /admin/users 这样的深链在构建产物里不存在,必须落到 index.html 让前端
	// 路由接管,而不是 404。
	h, err := Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	indexRec := httptest.NewRecorder()
	h.ServeHTTP(indexRec, httptest.NewRequest("GET", "/", nil))

	deepLinkRec := httptest.NewRecorder()
	h.ServeHTTP(deepLinkRec, httptest.NewRequest("GET", "/admin/users", nil))

	if deepLinkRec.Code != 200 {
		t.Fatalf("status = %d, want 200", deepLinkRec.Code)
	}
	if deepLinkRec.Body.String() != indexRec.Body.String() {
		t.Error("deep-link body does not match index.html; fallback did not rewrite to /")
	}
}

func TestHandlerStillServesRealAssetFiles(t *testing.T) {
	// 回退逻辑不能吞掉真实存在的构建产物文件,否则 JS/CSS 全部 404。
	h, err := Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	entries, err := fs.ReadDir(sub, "assets")
	if err != nil {
		t.Fatalf("read dist/assets: %v", err)
	}
	if len(entries) == 0 {
		t.Skip("no files under dist/assets to check")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/assets/"+entries[0].Name(), nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200 for a real asset file", rec.Code)
	}
}
