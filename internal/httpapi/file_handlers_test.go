package httpapi

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"zonevault/internal/auth"
	"zonevault/internal/devices"
	"zonevault/internal/files"
)

// newFileTestServer 和 newTestServer 一样起一个只连会话表的 Server,额外挂上
// 一个全新的内存 files.Service——这个包不接触 MySQL,不需要 zvtest_ 前缀表
// (docs/slices/08-file-browser.md §5:占位后端本来就不建表)。
func newFileTestServer(db *sql.DB, prefix string, now time.Time) *Server {
	s := newTestServer(db, prefix, now)
	s.Files = &files.Service{Now: func() time.Time { return now }}
	return s
}

func doMultipartUpload(t *testing.T, s *Server, cookie *http.Cookie, parentID string, fileName, fileContent string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if parentID != "" {
		if err := w.WriteField("parentId", parentID); err != nil {
			t.Fatalf("write parentId field: %v", err)
		}
	}
	part, err := w.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write([]byte(fileContent)); err != nil {
		t.Fatalf("write file content: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	req := httptest.NewRequest("POST", "/api/v1/files/upload", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	s.handleUploadFile(rec, req)
	return rec
}

func decodeFileNode(t *testing.T, rec *httptest.ResponseRecorder) fileNodeResponse {
	t.Helper()
	var n fileNodeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &n); err != nil {
		t.Fatalf("decode file node: %v, body = %s", err, rec.Body.String())
	}
	return n
}

func decodeListFiles(t *testing.T, rec *httptest.ResponseRecorder) listFilesResponse {
	t.Helper()
	var l listFilesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil {
		t.Fatalf("decode list response: %v, body = %s", err, rec.Body.String())
	}
	return l
}

func TestFileEndpointsRejectMissingSession(t *testing.T) {
	db, prefix := newFixture(t)
	s := newFileTestServer(db, prefix, epoch)

	cases := []struct {
		method, path string
		handler      http.HandlerFunc
	}{
		{"GET", "/api/v1/files", s.handleListFiles},
		{"POST", "/api/v1/files/folders", s.handleCreateFolder},
		{"GET", "/api/v1/files/1/content", s.handleDownloadFile},
		{"POST", "/api/v1/files/1/move", s.handleMoveFile},
		{"DELETE", "/api/v1/files/1", s.handleDeleteFile},
	}
	for _, c := range cases {
		rec := doAdminRequest(t, s, c.handler, c.method, c.path, nil, "", "1")
		if rec.Code != 401 {
			t.Errorf("%s %s: status = %d, want 401", c.method, c.path, rec.Code)
		}
		if env := decodeError(t, rec); env.Error.Code != auth.CodeNotAuthenticated {
			t.Errorf("%s %s: code = %s, want %s", c.method, c.path, env.Error.Code, auth.CodeNotAuthenticated)
		}
	}

	if rec := doMultipartUpload(t, s, nil, "", "a.txt", "hi"); rec.Code != 401 {
		t.Errorf("upload without session: status = %d, want 401", rec.Code)
	}
}

func TestListFilesStartsEmptyAtRoot(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	list := decodeListFiles(t, rec)
	if list.Folder != nil || len(list.Items) != 0 {
		t.Fatalf("list = %+v, want empty root", list)
	}
}

func TestCreateFolderThenListItAtRoot(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie,
		`{"parentId":null,"name":"项目文档"}`, "")
	if rec.Code != 201 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	created := decodeFileNode(t, rec)
	if created.Type != "folder" || created.Name != "项目文档" {
		t.Fatalf("created = %+v", created)
	}

	listRec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	list := decodeListFiles(t, listRec)
	if len(list.Items) != 1 || list.Items[0].ID != created.ID {
		t.Fatalf("items = %+v, want just the created folder", list.Items)
	}
}

func TestCreateFolderRejectsDuplicateName(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"备份"}`, "")
	rec := doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"备份"}`, "")
	if rec.Code != 409 {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != files.CodeDuplicateName {
		t.Errorf("code = %s, want %s", env.Error.Code, files.CodeDuplicateName)
	}
}

func TestUploadFileRecordsRealByteCount(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	content := strings.Repeat("x", 1234)
	rec := doMultipartUpload(t, s, cookie, "", "部署手册.pdf", content)
	if rec.Code != 201 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	node := decodeFileNode(t, rec)
	if node.Type != "file" || node.Name != "部署手册.pdf" || node.SizeBytes != int64(len(content)) {
		t.Fatalf("node = %+v, want sizeBytes = %d", node, len(content))
	}
}

func TestUploadFileRejectsMissingFileField(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("parentId", "")
	_ = w.Close()
	req := httptest.NewRequest("POST", "/api/v1/files/upload", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	s.handleUploadFile(rec, req)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
}

func TestDownloadFileReturnsPlaceholderContentWithRealFilename(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	uploadRec := doMultipartUpload(t, s, cookie, "", "架构图.png", "fake-bytes")
	node := decodeFileNode(t, uploadRec)

	rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", cookie, "", strconv.FormatUint(node.ID, 10))
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	disposition := rec.Header().Get("Content-Disposition")
	if !strings.Contains(disposition, "filename*=UTF-8''") {
		t.Errorf("Content-Disposition = %q, want a filename* segment", disposition)
	}
	if rec.Body.Len() == 0 {
		t.Error("download body is empty, want placeholder content")
	}
}

func TestDownloadRejectsFolder(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	folderRec := doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"备份"}`, "")
	folder := decodeFileNode(t, folderRec)

	rec := doAdminRequest(t, s, s.handleDownloadFile, "GET", "/api/v1/files/{id}/content", cookie, "", strconv.FormatUint(folder.ID, 10))
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestMoveRenamesAndReturnsUpdatedNode(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	created := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"旧名字"}`, ""))

	rec := doAdminRequest(t, s, s.handleMoveFile, "POST", "/api/v1/files/{id}/move", cookie,
		`{"name":"新名字","parentId":null}`, strconv.FormatUint(created.ID, 10))
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	updated := decodeFileNode(t, rec)
	if updated.Name != "新名字" {
		t.Fatalf("name = %q, want 新名字", updated.Name)
	}
}

func TestDeleteRemovesNode(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	created := decodeFileNode(t, doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", cookie, `{"name":"待删除"}`, ""))

	rec := doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", strconv.FormatUint(created.ID, 10))
	if rec.Code != 204 {
		t.Fatalf("status = %d, want 204", rec.Code)
	}

	listRec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	list := decodeListFiles(t, listRec)
	if len(list.Items) != 0 {
		t.Fatalf("items = %+v, want empty after delete", list.Items)
	}
}

func TestFilesAreIsolatedPerOwner(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "alice", "correct horse")
	insertUser(t, db, prefix, "bob", "correct horse")
	s := newFileTestServer(db, prefix, epoch)
	aliceCookie := loginAndGetCookie(t, s, "alice", "correct horse")
	bobCookie := loginAndGetCookie(t, s, "bob", "correct horse")

	doAdminRequest(t, s, s.handleCreateFolder, "POST", "/api/v1/files/folders", aliceCookie, `{"name":"Alice 的文件夹"}`, "")

	bobList := decodeListFiles(t, doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", bobCookie, "", ""))
	if len(bobList.Items) != 0 {
		t.Fatalf("bob's items = %+v, want empty (owner isolation)", bobList.Items)
	}
}

// TestFileRoutesAreRegisteredOnTheRealMux 和
// TestDeviceRoutesAreRegisteredOnTheRealMuxWithoutWildcardCollision 是同一个
// 思路:确认 "folders"/"upload" 这两个字面量路径不会被
// "GET/POST/DELETE .../files/{id}..." 的通配符抢先匹配。
func TestFileRoutesAreRegisteredOnTheRealMux(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	authSvc := &auth.Service{DB: db, UsersTable: prefix + "users", SessionsTable: prefix + "sessions", Now: func() time.Time { return epoch }}
	mux := NewMux(authSvc, &devices.Service{DB: db, DevicesTable: prefix + "devices"}, &files.Service{Now: func() time.Time { return epoch }})

	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"member","password":"correct horse"}`))
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("login: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	createReq := httptest.NewRequest("POST", "/api/v1/files/folders", strings.NewReader(`{"name":"项目文档"}`))
	createReq.AddCookie(cookie)
	createRec := httptest.NewRecorder()
	mux.ServeHTTP(createRec, createReq)
	if createRec.Code != 201 {
		t.Fatalf("create via real mux: status = %d, body = %s", createRec.Code, createRec.Body.String())
	}

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, _ := w.CreateFormFile("file", "笔记.txt")
	part.Write([]byte("hello"))
	w.Close()
	uploadReq := httptest.NewRequest("POST", "/api/v1/files/upload", &buf)
	uploadReq.Header.Set("Content-Type", w.FormDataContentType())
	uploadReq.AddCookie(cookie)
	uploadRec := httptest.NewRecorder()
	mux.ServeHTTP(uploadRec, uploadReq)
	if uploadRec.Code != 201 {
		t.Fatalf("upload via real mux: status = %d, body = %s", uploadRec.Code, uploadRec.Body.String())
	}

	listReq := httptest.NewRequest("GET", "/api/v1/files", nil)
	listReq.AddCookie(cookie)
	listRec := httptest.NewRecorder()
	mux.ServeHTTP(listRec, listReq)
	if listRec.Code != 200 {
		t.Fatalf("list via real mux: status = %d, body = %s", listRec.Code, listRec.Body.String())
	}
	list := decodeListFiles(t, listRec)
	if len(list.Items) != 2 {
		t.Fatalf("items = %+v, want the folder and the uploaded file", list.Items)
	}
}
