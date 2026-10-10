package s3api

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"testing"
	"zonevault/internal/uploadcache"
)

func TestLifecycleWorkerDeleteFailureRetry(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	env.uploadCache.MaxBytes = 100
	access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "bucket")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, env.signedObjectRequest(t, access, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/key", []byte("shared")))
	if rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	release, ok := env.uploadCache.Reserve(10)
	if !ok {
		t.Fatal("reserve")
	}
	defer release(0)
	dir := env.uploadCache.Dir
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	processed, err := env.zoneWrite.ConsumeOne(context.Background())
	if err == nil || !processed {
		t.Fatal("expected retriable cleanup failure", processed, err)
	}
	count, _, err := env.uploadCache.QueueStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("lost cleanup owner", count)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("delete failure: queue=%d files=%d remaining=%d (10 in-flight)", count, len(entries), env.uploadCache.Remaining())
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	processed, err = env.zoneWrite.ConsumeOne(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("retry: processed=%v files=%d remaining=%d", processed, len(entries), env.uploadCache.Remaining())
	if len(entries) != 0 || env.uploadCache.Remaining() != 90 {
		t.Errorf("no cleanup retry: files=%d remaining=%d want 0/90", len(entries), env.uploadCache.Remaining())
	}
}

func TestLifecycleStagedUploadSurvivesOldWorker(t *testing.T) {
	env := newObjectTestEnv(t, handlerTestEpoch)
	env.uploadCache.MaxBytes = 100
	access, secret := mustCreateCredential(t, env.testHandlerEnv, testOwnerID)
	root := mustHandlerFolder(t, env.files, testOwnerID, nil, "bucket")
	if _, err := env.s3.CreateBucket(context.Background(), testOwnerID, "backup-nas", root.ID); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, env.signedObjectRequest(t, access, secret, handlerTestEpoch, "PUT", "http://s3.example.internal/backup-nas/one", []byte("shared")))
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	upload, ok := env.uploadCache.BeginUpload(6)
	if !ok {
		t.Fatal("reserve")
	}
	defer upload.Close()
	// 新管线在流式暂存后仍持有自己的文件；旧 worker 先消费不会丢失新源。
	sha, _, size, err := upload.Stage(bytes.NewReader([]byte("shared")), 6)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.uploadCache.DB.ExecContext(context.Background(), "UPDATE "+env.uploadCache.TasksTable+" SET path = '/missing/child'"); err != nil {
		t.Fatal(err)
	}
	if p, err := env.zoneWrite.ConsumeOne(context.Background()); err != nil || !p {
		t.Fatal(p, err)
	}
	if err := upload.Commit(context.Background(), uploadcache.Task{UserID: testOwnerID, SHA256: sha, Path: "/bucket/two", SizeBytes: size, Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	n, _, err := env.uploadCache.QueueStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("new upload accepted by Upload.Commit: queue=%d backingExists=%v remaining=%d", n, env.uploadCache.Exists(sha, testOwnerID), env.uploadCache.Remaining())
	if !env.uploadCache.Exists(sha, testOwnerID) {
		t.Error("worker deleted cache after upload dedup before new task acquired ownership")
	}
	if processed, err := env.zoneWrite.ConsumeOne(context.Background()); err != nil {
		t.Fatal(err)
	} else {
		t.Logf("new task worker processed=%v", processed)
	}
	n, _, err = env.uploadCache.QueueStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("after new task worker queue=%d", n)
}
