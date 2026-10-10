package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// pausedContentResponse 在定位完成、首字节读取前暂停；只用于合成 HTTP 请求。
type pausedContentResponse struct {
	*httptest.ResponseRecorder
	ready  chan struct{}
	resume chan struct{}
	once   sync.Once
}

func (w *pausedContentResponse) WriteHeader(code int) {
	w.ResponseRecorder.WriteHeader(code)
	w.once.Do(func() { close(w.ready); <-w.resume })
}

func TestOrdinaryReadWaitsForGC(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "web", true: "share"}[shared], func(t *testing.T) {
			s, cookie, owner := newArchiveTestServer(t)
			data := strings.Repeat("a", 4096)
			node := archiveUpload(t, s, cookie, owner, nil, "held.bin", data)
			loc, _, _, err := s.ZoneWrite.ResolveContent(testCtx(t), *node.ContentID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Files.DB.ExecContext(testCtx(t), "UPDATE `"+s.Devices.DevicesTable+"` SET zone_size_bytes=8192"); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(loc.MountPoint, "seq", strconv.FormatUint(loc.Segments[0].Zone, 10))
			f, err := os.OpenFile(source, os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteAt([]byte(strings.Repeat("o", 4096)), 4096)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/files/"+node.ID.String()+"/content", nil)
			req.SetPathValue("id", node.ID.String())
			req.AddCookie(cookie)
			rec := &pausedContentResponse{ResponseRecorder: httptest.NewRecorder(), ready: make(chan struct{}), resume: make(chan struct{})}
			done := make(chan struct{})
			go func() {
				defer close(done)
				if shared {
					s.writeSharedFileContent(rec, req, node)
				} else {
					s.handleDownloadFile(rec, req)
				}
			}()
			var resume sync.Once
			release := func() { resume.Do(func() { close(rec.resume) }) }
			defer func() { release(); <-done }()
			select {
			case <-rec.ready:
			case <-time.After(3 * time.Second):
				t.Fatal("handler did not reach body boundary")
			}
			ctx, cancel := context.WithTimeout(testCtx(t), 100*time.Millisecond)
			result, gerr := s.ZoneWrite.RunDeepGC(ctx, 50, 1, nil)
			cancel()
			if !errors.Is(gerr, context.DeadlineExceeded) {
				t.Errorf("GC must wait for reader: result=%+v err=%v", result, gerr)
				// 旧实现没有共享保护：由另一用户正常上传复用已回收的源区。
				insertUser(t, s.Auth.DB, strings.TrimSuffix(s.Files.FilesTable, "files"), "other", "correct horse")
				otherCookie := loginAndGetCookie(t, s, "other", "correct horse")
				if response := doMultipartUpload(t, s, otherCookie, "", "other.bin", strings.Repeat("b", 4096)); response.Code != 202 {
					t.Fatalf("reuse upload: %d", response.Code)
				}
				drainQueue(t, s)
			}
			release()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("handler did not finish")
			}
			if rec.Code != 200 || rec.Body.String() != data {
				t.Fatalf("original read changed: status=%d bytes=%d equal=%v otherUserBytes=%v", rec.Code, rec.Body.Len(), rec.Body.String() == data, rec.Body.String() == strings.Repeat("b", 4096))
			}
			result, err = s.ZoneWrite.RunDeepGC(testCtx(t), 50, 1, nil)
			if err != nil || result.Failed || result.Reclaimed != 1 {
				t.Fatalf("GC after reader release: %+v %v", result, err)
			}
		})
	}
}

func TestOrdinaryReadReleasesProtectionOnCancelAndShortRead(t *testing.T) {
	for _, shared := range []bool{false, true} {
		for _, cancelRead := range []bool{false, true} {
			name := map[bool]string{false: "web", true: "share"}[shared] + "/" + map[bool]string{false: "short", true: "cancel"}[cancelRead]
			t.Run(name, func(t *testing.T) {
				s, cookie, owner := newArchiveTestServer(t)
				data := strings.Repeat("a", 4096)
				node := archiveUpload(t, s, cookie, owner, nil, "held.bin", data)
				loc, _, _, err := s.ZoneWrite.ResolveContent(testCtx(t), *node.ContentID)
				if err != nil {
					t.Fatal(err)
				}
				source := filepath.Join(loc.MountPoint, "seq", strconv.FormatUint(loc.Segments[0].Zone, 10))
				ctx, cancel := context.WithCancel(testCtx(t))
				defer cancel()
				req := httptest.NewRequest(http.MethodGet, "/api/v1/files/content", nil).WithContext(ctx)
				req.SetPathValue("id", node.ID.String())
				req.AddCookie(cookie)
				rec := &pausedContentResponse{ResponseRecorder: httptest.NewRecorder(), ready: make(chan struct{}), resume: make(chan struct{})}
				done := make(chan struct{})
				go func() {
					defer close(done)
					if shared {
						s.writeSharedFileContent(rec, req, node)
					} else {
						s.handleDownloadFile(rec, req)
					}
				}()
				var once sync.Once
				resume := func() { once.Do(func() { close(rec.resume) }) }
				defer func() {
					// 回归时也恢复合成文件，让旧版提前 EOF 忙循环安全退出。
					os.WriteFile(source, []byte(data), 0600)
					resume()
					<-done
				}()
				select {
				case <-rec.ready:
				case <-time.After(3 * time.Second):
					t.Fatal("handler did not reach read")
				}
				want := 2
				if cancelRead {
					cancel()
					want = 0
				} else {
					if err := os.Truncate(source, 2); err != nil {
						t.Fatal(err)
					}
				}
				resume()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("aborted reader did not return")
				}
				if rec.Body.Len() != want {
					t.Fatalf("aborted body=%d want=%d", rec.Body.Len(), want)
				}
				gcCtx, stop := context.WithTimeout(testCtx(t), time.Second)
				defer stop()
				if _, err := s.ZoneWrite.RunShallowGC(gcCtx, nil); err != nil {
					t.Fatalf("read protection leaked: %v", err)
				}
			})
		}
	}
}
