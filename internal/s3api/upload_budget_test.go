package s3api

import (
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
	"zonevault/internal/uploadcache"
)

func TestMultipartCompletionRestoresBudget(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	env.uploadCache.MaxBytes = 100
	access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "bucket")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		key := fmt.Sprintf("item-%d", i)
		id := mustInitiateMultipartUpload(t, env, access, secret, "backup-nas", key)
		tag := mustUploadPart(t, env, access, secret, "backup-nas", key, id, 1, []byte("chosen"))
		mustUploadPart(t, env, access, secret, "backup-nas", key, id, 2, []byte("unused"))
		body := completeMultipartUploadBody(completeMultipartUploadPart{PartNumber: 1, ETag: tag})
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, env.signedObjectRequest(t, access, secret, handlerTestEpoch, "POST", "http://s3.example.internal/backup-nas/"+key+"?uploadId="+id, body))
		if rec.Code != 200 {
			t.Fatalf("complete=%d %s", rec.Code, rec.Body.String())
		}
		if got := env.uploadCache.Remaining(); got != 94 {
			t.Errorf("after complete remaining=%d want=94", got)
		}
		env.drainQueue(t)
		if got := env.uploadCache.Remaining(); got != 100 {
			t.Fatalf("after worker remaining=%d want=100", got)
		}
	}
}

func TestSharedCacheRestartRestoresBudget(t *testing.T) {
	for _, failWorker := range []bool{false, true} {
		t.Run(fmt.Sprintf("worker_failure_%v", failWorker), func(t *testing.T) {
			env := newObjectTestEnv(t, handlerTestEpoch)
			env.uploadCache.MaxBytes = 100
			access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
			root := mustHandlerFolder(t, env.files, testOwnerID, nil, "bucket")
			if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"one", "two"} {
				rec := httptest.NewRecorder()
				env.handler.ServeHTTP(rec, env.signedObjectRequest(t, access, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/"+key, []byte("shared")))
				if rec.Code != 200 {
					t.Fatal(rec.Code, rec.Body.String())
				}
			}
			fresh := &uploadcache.Service{Dir: env.uploadCache.Dir, MaxBytes: 100, DB: env.uploadCache.DB, TasksTable: env.uploadCache.TasksTable}
			env.uploadCache = fresh
			env.zoneWrite.UploadCache = fresh
			if err := fresh.Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := env.uploadCache.Remaining(); got != 94 {
				t.Errorf("restart remaining=%d want=94", got)
			}
			if failWorker {
				if _, err := fresh.DB.ExecContext(context.Background(), "UPDATE "+fresh.TasksTable+" SET path = '/missing/child'"); err != nil {
					t.Fatal(err)
				}
			}
			release, ok := env.uploadCache.Reserve(10)
			if !ok {
				t.Fatal("reserve")
			}
			if processed, err := env.zoneWrite.ConsumeOne(context.Background()); err != nil || !processed {
				t.Fatal(processed, err)
			}
			if got := fresh.Remaining(); got != 84 {
				t.Fatalf("first shared task released live cache: %d", got)
			}
			env.drainQueue(t)
			if count, _, err := fresh.QueueStats(context.Background()); err != nil || count != 0 {
				t.Fatal(count, err)
			}
			if entries, err := os.ReadDir(fresh.Dir); err != nil || len(entries) != 0 {
				t.Fatal(entries, err)
			}
			if got := env.uploadCache.Remaining(); got != 90 {
				t.Errorf("worker remaining=%d want=90", got)
			}
			release(0)
			release(0)
			if got := env.uploadCache.Remaining(); got != 100 {
				t.Errorf("final remaining=%d want=100", got)
			}
		})
	}
}

func TestMultipartFailureRetryAndAbortBudget(t *testing.T) {
	for _, mode := range []string{"retry", "missing_file_retry", "abort", "restart", "cleanup_error", "delete_error"} {
		t.Run(mode, func(t *testing.T) {
			env := newObjectTestEnv(t, handlerTestEpoch)
			env.uploadCache.MaxBytes = 100
			access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
			root := mustHandlerFolder(t, env.files, testOwnerID, nil, "bucket")
			if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
				t.Fatal(err)
			}
			id := mustInitiateMultipartUpload(t, env, access, secret, "backup-nas", "key")
			tag := mustUploadPart(t, env, access, secret, "backup-nas", "key", id, 1, []byte("sixsix"))
			target := "http://s3.example.internal/backup-nas/key?uploadId=" + id
			call := func(method string, body []byte) int {
				rec := httptest.NewRecorder()
				env.handler.ServeHTTP(rec, env.signedObjectRequest(t, access, secret, handlerTestEpoch, method, target, body))
				return rec.Code
			}
			release, ok := env.uploadCache.Reserve(10)
			if !ok {
				t.Fatal("reserve")
			}
			defer release(0)
			switch mode {
			case "missing_file_retry":
				source := filepath.Join(env.uploadCache.Dir, "multipart", id, "1")
				backup := filepath.Join(t.TempDir(), "part")
				if err := os.Rename(source, backup); err != nil {
					t.Fatal(err)
				}
				good := completeMultipartUploadBody(completeMultipartUploadPart{PartNumber: 1, ETag: tag})
				if got := call("POST", good); got != 400 {
					t.Fatal(got)
				}
				if got := env.uploadCache.Remaining(); got != 84 {
					t.Fatal("failed assembly retained reservation", got)
				}
				if err := os.Rename(backup, source); err != nil {
					t.Fatal(err)
				}
				if got := call("POST", good); got != 200 {
					t.Fatal(got)
				}
				env.drainQueue(t)
			case "retry":
				bad := completeMultipartUploadBody(completeMultipartUploadPart{PartNumber: 1, ETag: "bad"})
				if got := call("POST", bad); got != 400 {
					t.Fatal(got)
				}
				if got := env.uploadCache.Remaining(); got != 84 {
					t.Fatal("failed complete changed budget", got)
				}
				good := completeMultipartUploadBody(completeMultipartUploadPart{PartNumber: 1, ETag: tag})
				if got := call("POST", good); got != 200 {
					t.Fatal(got)
				}
				env.drainQueue(t)
				if got := call("POST", good); got != 404 {
					t.Fatal("duplicate complete", got)
				}
			case "abort", "cleanup_error", "delete_error":
				if mode == "delete_error" {
					dir := filepath.Join(env.uploadCache.Dir, "multipart", id)
					if err := os.Chmod(dir, 0500); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { os.Chmod(dir, 0700) })
					if got := call("DELETE", nil); got != 500 {
						t.Fatal("delete error", got)
					}
					if got := env.uploadCache.Remaining(); got != 84 {
						t.Fatal("failed deletion released bytes", got)
					}
					if err := os.Chmod(dir, 0700); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "cleanup_error" {
					obstruction := filepath.Join(env.uploadCache.Dir, "multipart", id, "obstruction")
					if err := os.Mkdir(obstruction, 0700); err != nil {
						t.Fatal(err)
					}
					if got := call("DELETE", nil); got != 500 {
						t.Fatal("cleanup error", got)
					}
					if err := os.Remove(obstruction); err != nil {
						t.Fatal(err)
					}
				}
				if got := call("DELETE", nil); got != 204 {
					t.Fatal(got)
				}
				if got := call("DELETE", nil); got != 404 {
					t.Fatal("duplicate abort", got)
				}
			case "restart":
				// 按启动顺序重建对象计数并丢弃分段，不将旧进程的预留带入新实例。
				release(0)
				fresh := &uploadcache.Service{Dir: env.uploadCache.Dir, MaxBytes: 100, DB: env.uploadCache.DB, TasksTable: env.uploadCache.TasksTable}
				if err := fresh.Reconcile(context.Background()); err != nil {
					t.Fatal(err)
				}
				if err := env.s3.ResetAllMultipartUploads(context.Background()); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(filepath.Join(fresh.Dir, "multipart")); err != nil {
					t.Fatal(err)
				}
				if got := fresh.Remaining(); got != 100 {
					t.Fatal(got)
				}
				if got := call("DELETE", nil); got != 404 {
					t.Fatal(got)
				}
				return
			}
			if got := env.uploadCache.Remaining(); got != 90 {
				t.Fatalf("remaining=%d want=90", got)
			}
			release(0)
			release(0)
			if got := env.uploadCache.Remaining(); got != 100 {
				t.Fatal(got)
			}
		})
	}
}

// gatePartBody 将真实请求体暂停在 handler 读取处，明确构造 UploadPart/Abort 交错。
type gatePartBody struct {
	io.ReadCloser
	entered chan struct{}
	resume  chan struct{}
	first   bool
}

func (b *gatePartBody) Read(p []byte) (int, error) {
	if !b.first {
		b.first = true
		close(b.entered)
		<-b.resume
	}
	return b.ReadCloser.Read(p)
}

func TestMultipartAbortWaitsForPartOwner(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	env.uploadCache.MaxBytes = 100
	access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "bucket")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatal(err)
	}
	id := mustInitiateMultipartUpload(t, env, access, secret, "backup-nas", "key")
	target := "http://s3.example.internal/backup-nas/key?uploadId=" + id
	req := env.signedObjectRequest(t, access, secret, handlerTestEpoch, "PUT", target+"&partNumber=1", []byte("sixsix"))
	body := &gatePartBody{ReadCloser: req.Body, entered: make(chan struct{}), resume: make(chan struct{})}
	req.Body = body
	putDone := make(chan struct{})
	putRec := httptest.NewRecorder()
	go func() { defer close(putDone); env.handler.ServeHTTP(putRec, req) }()
	<-body.entered
	abortReq := env.signedObjectRequest(t, access, secret, handlerTestEpoch, "DELETE", target, nil)
	abortDone := make(chan struct{})
	abortRec := httptest.NewRecorder()
	go func() { defer close(abortDone); env.handler.ServeHTTP(abortRec, abortReq) }()
	select {
	case <-abortDone:
		t.Error("Abort completed while UploadPart owns its staging bytes")
	case <-time.After(30 * time.Millisecond):
	}
	close(body.resume)
	<-putDone
	<-abortDone
	if putRec.Code != 200 || abortRec.Code != 204 {
		t.Fatalf("put=%d abort=%d", putRec.Code, abortRec.Code)
	}
	if got := env.uploadCache.Remaining(); got != 100 {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(env.uploadCache.Dir, "multipart", id)); !os.IsNotExist(err) {
		t.Fatal("orphaned part", err)
	}
}

// canceledPartBody 让分段在收到部分字节后中断，真实 StagePart 必须回收临时文件。
type canceledPartBody struct {
	io.ReadCloser
	read bool
}

func (b *canceledPartBody) Read(p []byte) (int, error) {
	if b.read {
		return 0, context.Canceled
	}
	b.read = true
	if len(p) > 2 {
		p = p[:2]
	}
	return b.ReadCloser.Read(p)
}
func TestMultipartCanceledPartReleasesReservation(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	env.uploadCache.MaxBytes = 100
	access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "bucket")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatal(err)
	}
	id := mustInitiateMultipartUpload(t, env, access, secret, "backup-nas", "key")
	req := env.signedObjectRequest(t, access, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/key?uploadId="+id+"&partNumber=1", []byte("sixsix"))
	req.Body = &canceledPartBody{ReadCloser: req.Body}
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code == 200 {
		t.Fatal("canceled request succeeded")
	}
	if got := env.uploadCache.Remaining(); got != 100 {
		t.Fatal(got)
	}
	entries, err := os.ReadDir(filepath.Join(env.uploadCache.Dir, "multipart", id))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatal("canceled stage leaked", entries)
	}
}

func TestMultipartMetadataFailureRetryUsesPhysicalSize(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	env.uploadCache.MaxBytes = 100
	access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "bucket")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatal(err)
	}
	id := mustInitiateMultipartUpload(t, env, access, secret, "backup-nas", "key")
	mustUploadPart(t, env, access, secret, "backup-nas", "key", id, 1, []byte("old"))
	db := env.uploadCache.DB
	// 只向合成 fixture 注入失败，验证物理替换成功、元数据提交失败的退出规则。
	trigger := "CREATE TRIGGER reject_part BEFORE INSERT ON " + env.s3.MultipartPartsTable + " BEGIN SELECT RAISE(FAIL,'synthetic failure'); END"
	if _, err := db.ExecContext(context.Background(), trigger); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS reject_part") })
	req := env.signedObjectRequest(t, access, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/key?uploadId="+id+"&partNumber=1", []byte("sixsix"))
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != 500 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	if got := env.uploadCache.Remaining(); got != 94 {
		t.Fatal("failed metadata must retain physical charge", got)
	}
	if _, err := db.ExecContext(context.Background(), "DROP TRIGGER reject_part"); err != nil {
		t.Fatal(err)
	}
	mustUploadPart(t, env, access, secret, "backup-nas", "key", id, 1, []byte("retry"))
	if got := env.uploadCache.Remaining(); got != 95 {
		t.Fatal("retry released stale metadata size", got)
	}
	rec = httptest.NewRecorder()
	env.handler.ServeHTTP(rec, env.signedObjectRequest(t, access, secret, handlerTestEpoch, "DELETE", "http://s3.example.internal/backup-nas/key?uploadId="+id, nil))
	if rec.Code != 204 {
		t.Fatal(rec.Code)
	}
	if got := env.uploadCache.Remaining(); got != 100 {
		t.Fatal(got)
	}
}
