package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/files"
)

func newArchiveTestServer(t *testing.T) (*Server, *http.Cookie, uuid.UUID) {
	t.Helper()
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	session, err := s.Auth.CheckSession(testCtx(t), cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	return s, cookie, session.UserID
}

func archiveBody(t *testing.T, req archiveRequest) string {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return url.Values{"payload": {string(data)}}.Encode()
}

func doArchive(t *testing.T, s *Server, cookie *http.Cookie, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/files/archive", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	s.handleArchiveFiles(rec, req)
	return rec
}

func prepareArchive(t *testing.T, s *Server, cookie *http.Cookie, ids ...uuid.UUID) archiveRequest {
	t.Helper()
	req := archiveRequest{Phase: "prepare", IDs: ids}
	rec := doArchive(t, s, cookie, archiveBody(t, req))
	if rec.Code != 200 {
		t.Fatalf("prepare: %d %s", rec.Code, rec.Body.String())
	}
	var prepared archivePrepared
	if err := json.Unmarshal(rec.Body.Bytes(), &prepared); err != nil {
		t.Fatal(err)
	}
	if prepared.ArchiveName == "" || len(prepared.Items) != len(ids) || len(prepared.Snapshot) != 64 {
		t.Fatalf("invalid preparation: %+v", prepared)
	}
	req.Phase, req.Snapshot = "download", prepared.Snapshot
	return req
}

func archiveFolder(t *testing.T, s *Server, owner uuid.UUID, parent *uuid.UUID, name string) files.Node {
	t.Helper()
	n, err := s.Files.CreateFolder(testCtx(t), owner, parent, name)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func archiveUpload(t *testing.T, s *Server, cookie *http.Cookie, owner uuid.UUID, parent *uuid.UUID, name, data string) files.Node {
	t.Helper()
	parentText := ""
	if parent != nil {
		parentText = parent.String()
	}
	if rec := doMultipartUpload(t, s, cookie, parentText, name, data); rec.Code != 202 {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	drainQueue(t, s)
	_, nodes, _, err := s.Files.ListChildren(testCtx(t), owner, parent, files.ListChildrenParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.Name == name {
			return n
		}
	}
	t.Fatalf("uploaded node missing: %s", name)
	return files.Node{}
}

func assertArchive(t *testing.T, raw []byte, want map[string]string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != len(want) {
		t.Fatalf("ZIP has %d entries, want %d", len(zr.File), len(want))
	}
	seen := map[string]bool{}
	for _, f := range zr.File {
		expected, ok := want[f.Name]
		if !ok || seen[f.Name] || f.Method != zip.Store {
			t.Fatalf("unexpected ZIP entry: %+v", f.FileHeader)
		}
		seen[f.Name] = true
		if strings.HasSuffix(f.Name, "/") && !f.FileInfo().IsDir() {
			t.Errorf("directory lost: %s", f.Name)
		}
		reader, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || sha256.Sum256(data) != sha256.Sum256([]byte(expected)) {
			t.Fatalf("ZIP content %s: bytes=%d err=%v", f.Name, len(data), err)
		}
	}
}

func TestArchiveDirectoryMixedFilesAndEmptyEntries(t *testing.T) {
	s, cookie, owner := newArchiveTestServer(t)
	folder := archiveFolder(t, s, owner, nil, "项目文档")
	sub := archiveFolder(t, s, owner, &folder.ID, "子目录")
	archiveFolder(t, s, owner, &folder.ID, "空目录")
	archiveUpload(t, s, cookie, owner, &folder.ID, "同名.txt", "顶层内容")
	archiveUpload(t, s, cookie, owner, &sub.ID, "同名.txt", "子目录内容")
	archiveUpload(t, s, cookie, owner, &sub.ID, "空文件", "")
	root := archiveUpload(t, s, cookie, owner, nil, "单独.txt", "独立内容")
	another := archiveUpload(t, s, cookie, owner, nil, "另一个.txt", "另一个内容")
	empty := archiveFolder(t, s, owner, nil, "空文件夹")
	directoryWant := map[string]string{
		"项目文档/": "", "项目文档/子目录/": "", "项目文档/空目录/": "",
		"项目文档/同名.txt": "顶层内容", "项目文档/子目录/同名.txt": "子目录内容", "项目文档/子目录/空文件": "",
	}
	for _, tc := range []struct {
		name string
		ids  []uuid.UUID
		want map[string]string
	}{
		{"directory", []uuid.UUID{folder.ID}, directoryWant},
		{"files", []uuid.UUID{root.ID, another.ID}, map[string]string{"单独.txt": "独立内容", "另一个.txt": "另一个内容"}},
		{"empty", []uuid.UUID{empty.ID}, map[string]string{"空文件夹/": ""}},
		{"mixed", []uuid.UUID{folder.ID, root.ID}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.want
			if want == nil {
				want = map[string]string{"单独.txt": "独立内容"}
				for k, v := range directoryWant {
					want[k] = v
				}
			}
			req := prepareArchive(t, s, cookie, tc.ids...)
			rec := doArchive(t, s, cookie, archiveBody(t, req))
			if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/zip" || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("download headers: %d %v", rec.Code, rec.Header())
			}
			_, params, err := mime.ParseMediaType(rec.Header().Get("Content-Disposition"))
			if err != nil || !strings.HasSuffix(params["filename"], ".zip") {
				t.Fatalf("filename: %v, %v", params, err)
			}
			assertArchive(t, rec.Body.Bytes(), want)
		})
	}
}

func TestArchiveRejectsChangesBetweenPreparationAndDownload(t *testing.T) {
	s, cookie, owner := newArchiveTestServer(t)
	folder := archiveFolder(t, s, owner, nil, "目录")
	file := archiveUpload(t, s, cookie, owner, &folder.ID, "原名.txt", "原文")
	for _, change := range []func(){
		func() { archiveFolder(t, s, owner, &folder.ID, "新增目录") },
		func() {
			if _, err := s.Files.Move(testCtx(t), owner, file.ID, "新名.txt", &folder.ID); err != nil {
				t.Fatal(err)
			}
		},
		func() {
			if _, err := s.Files.PutFile(testCtx(t), owner, &folder.ID, "新名.txt", 12, uuid.New()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		req := prepareArchive(t, s, cookie, folder.ID)
		change()
		rec := doArchive(t, s, cookie, archiveBody(t, req))
		if rec.Code != 409 || decodeError(t, rec).Error.Code != files.CodeArchiveSelectionChanged {
			t.Fatalf("changed selection: %d %s", rec.Code, rec.Body.String())
		}
	}
}

func TestArchiveAuthenticatesBothPhasesAndRejectsUnavailableOrUnsafeItems(t *testing.T) {
	s, cookie, owner := newArchiveTestServer(t)
	file := archiveUpload(t, s, cookie, owner, nil, "文件.txt", "内容")
	unsafe := archiveFolder(t, s, owner, nil, "..")
	foreign := archiveFolder(t, s, uuid.New(), nil, "其他人的目录")
	prepared := prepareArchive(t, s, cookie, file.ID)
	for _, phase := range []string{"prepare", "download"} {
		base := prepared
		base.Phase = phase
		if phase == "prepare" {
			base.Snapshot = ""
		}
		rec := doArchive(t, s, nil, archiveBody(t, base))
		if rec.Code != 401 {
			t.Fatalf("unauthenticated %s: %d", phase, rec.Code)
		}
		for _, tc := range []struct {
			id   uuid.UUID
			code int
		}{
			{uuid.New(), 404}, {foreign.ID, 404}, {unsafe.ID, 400},
		} {
			base.IDs = []uuid.UUID{tc.id}
			rec = doArchive(t, s, cookie, archiveBody(t, base))
			if rec.Code != tc.code || rec.Header().Get("Content-Type") == "application/zip" {
				t.Fatalf("invalid selection %s: %d %s", phase, rec.Code, rec.Body.String())
			}
		}
	}
	if _, err := s.Devices.DB.ExecContext(testCtx(t), "DELETE FROM `"+s.Devices.DevicesTable+"`"); err != nil {
		t.Fatal(err)
	}
	rec := doArchive(t, s, cookie, archiveBody(t, prepared))
	if rec.Code != 503 || decodeError(t, rec).Error.Code != codeContentUnavailable {
		t.Fatalf("unavailable device: %d %s", rec.Code, rec.Body.String())
	}
}

func TestArchiveRequestBoundsAndStrictEncoding(t *testing.T) {
	ids := make([]uuid.UUID, 200)
	for i := range ids {
		ids[i] = uuid.New()
	}
	valid := archiveBody(t, archiveRequest{Phase: "prepare", IDs: ids})
	for _, tc := range []struct {
		body string
		want int
	}{
		{valid, 200},
		{"payload=" + strings.Repeat("a", maxArchiveRequestBytes), 413},
		{"payload=%zz", 400},
		{`payload={"phase":"prepare","paths":["/etc/passwd"]}`, 400},
		{`payload={"phase":"download","snapshot":"invalid"}`, 400},
		{valid + "&payload={}", 400},
		{valid + "null", 400},
	} {
		r := httptest.NewRequest("POST", "/api/v1/files/archive", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		parsed, ok := parseArchiveRequest(w, r)
		if w.Code != tc.want || ok != (tc.want == 200) {
			t.Fatalf("request (length %d): %d %s", len(tc.body), w.Code, w.Body.String())
		}
		if ok && len(parsed.IDs) != 200 {
			t.Fatalf("large selection truncated: %d", len(parsed.IDs))
		}
	}
}

func TestArchiveShortReadAbortsHTTPResponse(t *testing.T) {
	s, cookie, owner := newArchiveTestServer(t)
	file := archiveUpload(t, s, cookie, owner, nil, "broken.bin", strings.Repeat("abcd", 32768))
	req := prepareArchive(t, s, cookie, file.ID)
	loc, _, _, err := s.ZoneWrite.ResolveContent(testCtx(t), *file.ContentID)
	if err != nil {
		t.Fatal(err)
	}
	seg := loc.Segments[0]
	// 只截断 fixture 的临时普通文件，模拟账本仍完整但物理内容提前结束。
	if err := os.Truncate(filepath.Join(loc.MountPoint, "seq", strconv.FormatUint(seg.Zone, 10)), int64(seg.Offset+32768)); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(s.handleArchiveFiles))
	defer server.Close()
	request, _ := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(archiveBody(t, req)))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(cookie)
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	partial, err := io.ReadAll(response.Body)
	if response.StatusCode != 200 || err == nil {
		t.Fatalf("short read must abort transport: status=%d bytes=%d err=%v", response.StatusCode, len(partial), err)
	}
	if _, err := zip.NewReader(bytes.NewReader(partial), int64(len(partial))); err == nil {
		t.Fatal("failure created a valid partial ZIP")
	}
	// 请求退出后读取保护必须释放，否则 GC 将一直等待。
	ctx, cancel := context.WithTimeout(testCtx(t), time.Second)
	defer cancel()
	if _, err := s.ZoneWrite.RunShallowGC(ctx, nil); err != nil {
		t.Fatal(err)
	}
}

// archivePausedWriter 在 ZIP 开始输出后等待连接取消，精确覆盖持有读取保护
// 时的取消路径，不依赖文件大小、客户端读速或操作系统发送缓冲区。
type archivePausedWriter struct {
	http.ResponseWriter
	ctx     context.Context
	started chan struct{}
	once    sync.Once
}

func (w *archivePausedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *archivePausedWriter) Write(_ []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.ctx.Done()
	return 0, w.ctx.Err()
}

func TestArchiveClientCancellationReleasesReader(t *testing.T) {
	s, cookie, owner := newArchiveTestServer(t)
	file := archiveUpload(t, s, cookie, owner, nil, "cancel.bin", strings.Repeat("1234", 8192))
	req := prepareArchive(t, s, cookie, file.ID)
	started, finished := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		s.handleArchiveFiles(&archivePausedWriter{ResponseWriter: w, ctx: r.Context(), started: started}, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(testCtx(t), 5*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "POST", server.URL, strings.NewReader(archiveBody(t, req)))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(cookie)
	res, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("ZIP did not start writing")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("canceled handler did not release resources")
	}
	gcCtx, stop := context.WithTimeout(testCtx(t), time.Second)
	defer stop()
	if _, err := s.ZoneWrite.RunShallowGC(gcCtx, nil); err != nil {
		t.Fatalf("reader leaked after cancellation: %v", err)
	}
}

func TestArchiveThroughHTTPSReverseProxy(t *testing.T) {
	s, cookie, owner := newArchiveTestServer(t)
	file := archiveUpload(t, s, cookie, owner, nil, "代理下载.txt", "HTTPS 代理后的真实内容")
	backend := httptest.NewServer(NewMux(s.Auth, s.Devices, s.Files, s.UploadCache, s.ZoneWrite, s.Messages, s.S3, s.S3Sync, true))
	defer backend.Close()
	target, _ := url.Parse(backend.URL)
	proxy := httptest.NewTLSServer(httputil.NewSingleHostReverseProxy(target))
	defer proxy.Close()
	client := proxy.Client()
	client.Timeout = 5 * time.Second
	login, err := client.Post(proxy.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{"username":"member","password":"correct horse"}`))
	if err != nil {
		t.Fatal(err)
	}
	login.Body.Close()
	if login.StatusCode != 200 || len(login.Cookies()) != 1 || !login.Cookies()[0].Secure {
		t.Fatalf("proxy login did not set secure cookie: %d %v", login.StatusCode, login.Cookies())
	}
	req := archiveRequest{Phase: "prepare", IDs: []uuid.UUID{file.ID}}
	for _, phase := range []string{"prepare", "download"} {
		req.Phase = phase
		r, _ := http.NewRequest("POST", proxy.URL+"/api/v1/files/archive", strings.NewReader(archiveBody(t, req)))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(login.Cookies()[0])
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != 200 {
			t.Fatalf("proxy %s: %d %s %v", phase, response.StatusCode, body, err)
		}
		if phase == "prepare" {
			var prepared archivePrepared
			if err := json.Unmarshal(body, &prepared); err != nil {
				t.Fatal(err)
			}
			req.Snapshot = prepared.Snapshot
		} else {
			assertArchive(t, body, map[string]string{"代理下载.txt": "HTTPS 代理后的真实内容"})
		}
	}
}
