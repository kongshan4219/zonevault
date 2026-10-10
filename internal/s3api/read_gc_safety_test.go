package s3api

import (
	"context"
	"errors"
	"fmt"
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

// pausedObjectResponse 将真实路由暂停在定位完成、写出对象字节之前。
type pausedObjectResponse struct {
	*httptest.ResponseRecorder
	ready, resume chan struct{}
	once          sync.Once
}

func (w *pausedObjectResponse) WriteHeader(code int) {
	w.ResponseRecorder.WriteHeader(code)
	w.once.Do(func() { close(w.ready); <-w.resume })
}

func newReadSafetyObject(t *testing.T, public bool, method string) (objectTestEnv, *http.Request, string, string) {
	t.Helper()
	env := newObjectTestEnv(t, handlerTestEpoch)
	access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "held-root")
	bucket, err := env.s3.CreateBucket(handlerTestCtx(t), testOwnerID, "held-bucket", root.ID)
	if err != nil {
		t.Fatal(err)
	}
	target := "http://s3.example.internal/held-bucket/held.bin"
	content := strings.Repeat("a", 4096)
	put := httptest.NewRecorder()
	env.handler.ServeHTTP(put, env.signedObjectRequest(t, access, secret, handlerTestEpoch, "PUT", target, []byte(content)))
	if put.Code != 200 {
		t.Fatalf("put: %d %s", put.Code, put.Body.String())
	}
	env.drainQueue(t)
	node, ok := env.files.FindChild(handlerTestCtx(t), testOwnerID, &root.ID, "held.bin")
	if !ok {
		t.Fatal("uploaded content missing")
	}
	loc, found, available, rerr := env.zoneWrite.ResolveContent(handlerTestCtx(t), *node.ContentID)
	if rerr != nil || !found || !available {
		t.Fatalf("resolve: %v", rerr)
	}
	source := filepath.Join(loc.MountPoint, "seq", strconv.FormatUint(loc.Segments[0].Zone, 10))
	req := env.signedObjectRequest(t, access, secret, handlerTestEpoch, method, target, nil)
	if public {
		if err := env.s3.SetPublicRead(handlerTestCtx(t), testOwnerID, bucket.ID, true); err != nil {
			t.Fatal(err)
		}
		req = httptest.NewRequest(method, target, nil)
	}
	return env, req, source, content
}

func TestS3ReadWaitsForGC(t *testing.T) {
	for _, public := range []bool{false, true} {
		for _, method := range []string{"GET", "HEAD"} {
			t.Run(map[bool]string{false: "signed", true: "public"}[public]+"/"+method, func(t *testing.T) {
				env, req, source, want := newReadSafetyObject(t, public, method)
				if _, err := env.zoneWrite.DB.ExecContext(handlerTestCtx(t), "UPDATE `"+env.zoneWrite.Devices.DevicesTable+"` SET zone_size_bytes=8192"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(source, []byte(want+strings.Repeat("o", 4096)), 0600); err != nil {
					t.Fatal(err)
				}
				rec := &pausedObjectResponse{ResponseRecorder: httptest.NewRecorder(), ready: make(chan struct{}), resume: make(chan struct{})}
				done := make(chan struct{})
				go func() { defer close(done); env.handler.ServeHTTP(rec, req) }()
				var once sync.Once
				resume := func() { once.Do(func() { close(rec.resume) }) }
				defer func() { os.WriteFile(source, []byte(want), 0600); resume(); <-done }()
				select {
				case <-rec.ready:
				case <-time.After(3 * time.Second):
					t.Fatal("object handler did not reach headers")
				}
				ctx, cancel := context.WithTimeout(handlerTestCtx(t), 100*time.Millisecond)
				result, err := env.zoneWrite.RunDeepGC(ctx, 50, 1, nil)
				cancel()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("GC bypassed object read: %+v %v", result, err)
					// 负对照通过另一用户的正常 S3 PUT 复用刚回收的源，不直接覆盖物理内容。
					access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID2)
					root := mustHandlerFolder(t, env.files, testOwnerID2, nil, "other-root")
					if _, err := env.s3.CreateBucket(handlerTestCtx(t), testOwnerID2, "other-bucket", root.ID); err != nil {
						t.Fatal(err)
					}
					put := httptest.NewRecorder()
					env.handler.ServeHTTP(put, env.signedObjectRequest(t, access, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/other-bucket/other.bin", []byte(strings.Repeat("b", 4096))))
					if put.Code != 200 {
						t.Fatalf("reuse put: %d", put.Code)
					}
					env.drainQueue(t)
				}
				resume()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("object handler did not finish")
				}
				expected := want
				if method == "HEAD" {
					expected = ""
				}
				if rec.Code != 200 || rec.Body.String() != expected {
					t.Fatalf("object read changed: status=%d bytes=%d otherUserBytes=%v", rec.Code, rec.Body.Len(), rec.Body.String() == strings.Repeat("b", 4096))
				}
				if errors.Is(err, context.DeadlineExceeded) {
					result, err = env.zoneWrite.RunDeepGC(handlerTestCtx(t), 50, 1, nil)
					if err != nil || result.Failed || result.Reclaimed != 1 {
						t.Fatalf("GC after read: %+v %v", result, err)
					}
				}
			})
		}
	}
}

func TestS3ReadReleasesProtectionOnCancelAndShortRead(t *testing.T) {
	for _, public := range []bool{false, true} {
		for _, abort := range []bool{false, true} {
			t.Run(map[bool]string{false: "signed", true: "public"}[public]+"/"+map[bool]string{false: "short", true: "cancel"}[abort], func(t *testing.T) {
				env, req, source, original := newReadSafetyObject(t, public, "GET")
				ctx, cancel := context.WithCancel(handlerTestCtx(t))
				defer cancel()
				req = req.WithContext(ctx)
				rec := &pausedObjectResponse{ResponseRecorder: httptest.NewRecorder(), ready: make(chan struct{}), resume: make(chan struct{})}
				done := make(chan struct{})
				go func() { defer close(done); env.handler.ServeHTTP(rec, req) }()
				var once sync.Once
				resume := func() { once.Do(func() { close(rec.resume) }) }
				defer func() { os.WriteFile(source, []byte(original), 0600); resume(); <-done }()
				select {
				case <-rec.ready:
				case <-time.After(3 * time.Second):
					t.Fatal("handler did not reach read")
				}
				want := 2
				if abort {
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
					t.Fatal("handler did not stop")
				}
				if rec.Body.Len() != want {
					t.Fatalf("body bytes=%d want=%d", rec.Body.Len(), want)
				}
				gcCtx, stop := context.WithTimeout(handlerTestCtx(t), time.Second)
				defer stop()
				if _, err := env.zoneWrite.RunShallowGC(gcCtx, nil); err != nil {
					t.Fatalf("read guard leaked: %v", err)
				}
			})
		}
	}
}

func TestS3ReadLetsSameWaitingGCFinish(t *testing.T) {
	for _, public := range []bool{false, true} {
		t.Run(map[bool]string{false: "signed", true: "public"}[public], func(t *testing.T) {
			env, req, source, want := newReadSafetyObject(t, public, "GET")
			if _, err := env.zoneWrite.DB.ExecContext(handlerTestCtx(t), "UPDATE `"+env.zoneWrite.Devices.DevicesTable+"` SET zone_size_bytes=8192"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(source, []byte(want+strings.Repeat("o", 4096)), 0600); err != nil {
				t.Fatal(err)
			}
			rec := &pausedObjectResponse{ResponseRecorder: httptest.NewRecorder(), ready: make(chan struct{}), resume: make(chan struct{})}
			done := make(chan struct{})
			go func() { defer close(done); env.handler.ServeHTTP(rec, req) }()
			var once sync.Once
			resume := func() { once.Do(func() { close(rec.resume) }) }
			defer func() { os.WriteFile(source, []byte(want), 0600); resume(); <-done }()
			select {
			case <-rec.ready:
			case <-time.After(3 * time.Second):
				t.Fatal("handler did not reach body")
			}
			ctx, cancel := context.WithTimeout(handlerTestCtx(t), 3*time.Second)
			gcDone := make(chan error, 1)
			go func() {
				defer close(gcDone)
				result, err := env.zoneWrite.RunDeepGC(ctx, 50, 1, nil)
				if err == nil && (result.Failed || result.Reclaimed != 1) {
					err = fmt.Errorf("GC result: %+v", result)
				}
				gcDone <- err
			}()
			defer func() { cancel(); <-gcDone }()
			startedDeadline := time.After(3 * time.Second)
			for !env.zoneWrite.GCInProgress() {
				select {
				case err := <-gcDone:
					t.Fatalf("GC finished before protected wait: %v", err)
				case <-startedDeadline:
					t.Fatal("GC did not start")
				case <-time.After(time.Millisecond):
				}
			}
			select {
			case err := <-gcDone:
				t.Fatalf("GC finished while body paused: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			resume()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("handler did not finish")
			}
			if rec.Code != 200 || rec.Body.String() != want {
				t.Fatalf("protected read changed: status=%d bytes=%d", rec.Code, rec.Body.Len())
			}
			select {
			case err := <-gcDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("same waiting GC did not continue")
			}
			stat, err := os.Stat(source)
			if err != nil || stat.Size() != 0 {
				t.Fatalf("source not reset after reader: %v", err)
			}
		})
	}
}
