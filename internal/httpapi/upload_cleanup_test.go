package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"testing"
)

func TestUploadRequestOwnsStagedFile(t *testing.T) {
	for _, mode := range []string{"malformed", "late_parent", "duplicate", "canceled", "success"} {
		t.Run(mode, func(t *testing.T) {
			db, prefix := newFixture(t)
			insertUser(t, db, prefix, "member", "correct horse")
			s := newFileTestServer(t, db, prefix, epoch)
			cookie := loginAndGetCookie(t, s, "member", "correct horse")
			s.UploadCache.MaxBytes = 8192
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			if err := mw.WriteField("sha256", sha256Hex("payload")); err != nil {
				t.Fatal(err)
			}
			p, err := mw.CreateFormFile("file", "one.txt")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Write([]byte("payload")); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "malformed", "canceled":
				fmt.Fprintf(&body, "\r\n--%s\r\nbroken header\r\n\r\n", mw.Boundary())
			case "late_parent":
				if err := mw.WriteField("parentId", "invalid"); err != nil {
					t.Fatal(err)
				}
			case "duplicate":
				p, err = mw.CreateFormFile("file", "two.txt")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := p.Write([]byte("payload")); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "malformed" && mode != "canceled" {
				if err := mw.Close(); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest("POST", "/api/v1/files/upload", &body)
			if mode == "canceled" {
				raw := body.Bytes()
				end := bytes.Index(raw, []byte("broken header"))
				req.Body = &canceledUploadBody{Reader: bytes.NewReader(raw[:end])}
			}
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			s.handleUploadFile(rec, req)
			wantStatus, wantFiles, wantTasks, wantRemaining := 400, 0, 0, uint64(8192)
			if mode == "success" {
				wantStatus, wantFiles, wantTasks, wantRemaining = 202, 1, 1, 8185
			}
			if rec.Code != wantStatus {
				t.Errorf("status=%d want=%d body=%s", rec.Code, wantStatus, rec.Body.String())
			}
			entries, err := os.ReadDir(s.UploadCache.Dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != wantFiles {
				t.Errorf("cache files=%d want=%d", len(entries), wantFiles)
			}
			if got := uploadTaskCount(t, s, prefix); got != wantTasks {
				t.Errorf("tasks=%d want=%d", got, wantTasks)
			}
			if got := s.UploadCache.Remaining(); got != wantRemaining {
				t.Errorf("remaining=%d want=%d", got, wantRemaining)
			}
			if mode == "success" {
				second := doMultipartUpload(t, s, cookie, "", "second.txt", "payload")
				if second.Code != 202 {
					t.Fatal(second.Code, second.Body.String())
				}
				entries, err := os.ReadDir(s.UploadCache.Dir)
				if err != nil || len(entries) != 1 {
					t.Fatal(entries, err)
				}
				if got := uploadTaskCount(t, s, prefix); got != 2 {
					t.Fatal(got)
				}
				if got := s.UploadCache.Remaining(); got != 8185 {
					t.Fatal("same-user dedup charged twice", got)
				}
			}
		})
	}
}

// canceledUploadBody 模拟已传完文件后客户端断开，后续 multipart 解析返回取消。
type canceledUploadBody struct{ io.Reader }

func (r *canceledUploadBody) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		err = context.Canceled
	}
	return n, err
}
func (r *canceledUploadBody) Close() error { return nil }
