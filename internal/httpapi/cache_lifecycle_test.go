package httpapi

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"testing"
)

func TestLifecycleHTTPMuxQueueFailureOwnership(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	s.UploadCache.MaxBytes = 8192
	if _, err := db.ExecContext(context.Background(), "CREATE TRIGGER review_reject_task BEFORE INSERT ON "+s.UploadCache.TasksTable+" BEGIN SELECT RAISE(FAIL,'synthetic'); END"); err != nil {
		t.Fatal(err)
	}
	defer db.ExecContext(context.Background(), "DROP TRIGGER review_reject_task")
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("sha256", sha256Hex("payload"))
	p, err := mw.CreateFormFile("file", "one.txt")
	if err != nil {
		t.Fatal(err)
	}
	p.Write([]byte("payload"))
	mw.Close()
	req := httptest.NewRequest("POST", "/api/v1/files/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	NewMux(s.Auth, s.Devices, s.Files, s.UploadCache, s.ZoneWrite, s.Messages, s.S3, s.S3Sync, false).ServeHTTP(rec, req)
	entries, err := os.ReadDir(s.UploadCache.Dir)
	if err != nil {
		t.Fatal(err)
	}
	count := uploadTaskCount(t, s, prefix)
	t.Logf("production mux status=%d queue=%d files=%d remaining=%d", rec.Code, count, len(entries), s.UploadCache.Remaining())
	if rec.Code != 500 {
		t.Fatal(rec.Code)
	}
	if len(entries) != 0 || count != 0 || s.UploadCache.Remaining() != 8192 {
		t.Error("failed enqueue leaves committed cache without task owner")
	}
}

type lifecycleCleanupFailureReader struct {
	r   *bytes.Reader
	dir string
}

func (b *lifecycleCleanupFailureReader) Read(p []byte) (int, error) {
	if b.r.Len() == 0 {
		if err := os.Chmod(b.dir, 0500); err != nil {
			return 0, err
		}
		return 0, context.Canceled
	}
	return b.r.Read(p)
}
func (b *lifecycleCleanupFailureReader) Close() error { return nil }
func TestLifecycleHTTPDiscardFailureAccounting(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")
	s.UploadCache.MaxBytes = 8192
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("sha256", sha256Hex("payload"))
	p, err := mw.CreateFormFile("file", "one.txt")
	if err != nil {
		t.Fatal(err)
	}
	p.Write([]byte("payload"))
	body.WriteString("\r\n--" + mw.Boundary() + "\r\n")
	req := httptest.NewRequest("POST", "/api/v1/files/upload", bytes.NewReader(body.Bytes()))
	req.Body = &lifecycleCleanupFailureReader{r: bytes.NewReader(body.Bytes()), dir: s.UploadCache.Dir}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(cookie)
	defer os.Chmod(s.UploadCache.Dir, 0700)
	rec := httptest.NewRecorder()
	NewMux(s.Auth, s.Devices, s.Files, s.UploadCache, s.ZoneWrite, s.Messages, s.S3, s.S3Sync, false).ServeHTTP(rec, req)
	entries, err := os.ReadDir(s.UploadCache.Dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("cancel plus removal failure status=%d files=%d remaining=%d", rec.Code, len(entries), s.UploadCache.Remaining())
	if len(entries) != 1 || s.UploadCache.Remaining() != 8185 {
		t.Fatal("failed stage deletion must retain accounted owner", len(entries), s.UploadCache.Remaining())
	}
	release, ok := s.UploadCache.Reserve(10)
	if !ok {
		t.Fatal("reserve")
	}
	defer release(0)
	if err := os.Chmod(s.UploadCache.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ZoneWrite.ConsumeOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ZoneWrite.ConsumeOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(s.UploadCache.Dir)
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	if got := s.UploadCache.Remaining(); got != 8182 {
		t.Fatal("cleanup stole another reservation", got)
	}
}
