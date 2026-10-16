package s3sync

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// 不复用同步 Service 的内存状态，确认发布证据能跨服务重建保留。
func restartSyncService(env *syncTestEnv) {
	old := env.svc
	env.svc = &Service{DB: old.DB, Files: old.Files, UploadCache: old.UploadCache, ZoneWrite: old.ZoneWrite, S3: old.S3, Messages: old.Messages, TargetsTable: old.TargetsTable, BaselineTable: old.BaselineTable, Now: old.Now}
}

func wrapRemote(t *testing.T, env *syncTestEnv, wrap func(http.Handler) http.Handler) {
	t.Helper()
	server := httptest.NewServer(wrap(env.remoteServer.Config.Handler))
	t.Cleanup(server.Close)
	env.remoteServer = server
}

func TestPublicationDuringListPreservesUserEdit(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		t.Run(fmt.Sprint(overwrite), func(t *testing.T) {
			env := newSyncTestEnv(t, testEpoch)
			var block atomic.Bool
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			wrapRemote(t, env, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("list-type") == "2" && block.CompareAndSwap(true, false) {
						close(entered)
						<-release
					}
					next.ServeHTTP(w, r)
				})
			})
			bucket := env.newLocalBucket(t, "race")
			target := env.createTarget(t, bucket.ID)
			if overwrite {
				env.putLocalFile(t, bucket.RootFileID, "a", []byte("old"))
				if _, err := env.runSync(t, target.ID); err != nil {
					t.Fatal(err)
				}
			}
			env.putRemoteObject(t, "a", []byte("new"))
			if result, err := env.runSync(t, target.ID); err != nil || result.Downloaded != 1 {
				t.Fatalf("initial: %+v %v", result, err)
			}
			block.Store(true)
			type outcome struct {
				result RunResult
				err    *Error
			}
			done := make(chan outcome, 1)
			go func() { r, e := env.svc.Run(context.Background(), env.ownerID, target.ID); done <- outcome{r, e} }()
			<-entered
			env.local.drain(t)
			env.putLocalFile(t, bucket.RootFileID, "a", []byte("user-edit"))
			unblock()
			got := <-done
			if got.err != nil {
				t.Fatal(got.err)
			}
			env.local.drain(t)
			node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "a")
			if !ok || node.ContentID == nil {
				t.Fatal("missing local file")
			}

			localData := readLocalContent(t, env.local.zoneWrite, *node.ContentID)
			env.remote.drain(t)
			remoteData, remoteOK := env.getRemoteObject(t, "a")
			if string(localData) != "user-edit" || !remoteOK || string(remoteData) != "user-edit" || got.result.Downloaded != 0 || got.result.DeletedRemote != 0 || got.result.DeletedLocal != 0 {
				t.Fatalf("stale snapshot changed data: local=%q remote=%q exists=%v result=%+v", localData, remoteData, remoteOK, got.result)
			}
		})
	}
}

func TestMultipartDownloadPublicationNoReverseUpload(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	wrapRemote(t, env, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("list-type") != "2" {
				rec := httptest.NewRecorder()
				next.ServeHTTP(rec, r)
				for k, v := range rec.Header() {
					w.Header()[k] = v
				}
				// 同一个远端版本的 LIST 和 GET 必须返回一致的分段 ETag。
				if r.Method == "GET" && rec.Code == http.StatusOK {
					w.Header().Set("ETag", `"0123456789abcdef0123456789abcdef-2"`)
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write(rec.Body.Bytes())
				return
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			body := rec.Body.String()
			start := strings.Index(body, "<ETag>")
			end := strings.Index(body, "</ETag>")
			if start >= 0 && end > start {
				body = body[:start] + "<ETag>&#34;0123456789abcdef0123456789abcdef-2&#34;" + body[end:]
			}
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.Header().Del("Content-Length")
			w.WriteHeader(rec.Code)
			fmt.Fprint(w, body)
		})
	})
	bucket := env.newLocalBucket(t, "multipart")
	target := env.createTarget(t, bucket.ID)
	env.putRemoteObject(t, "a", []byte("multipart data"))
	if result, err := env.runSync(t, target.ID); err != nil || result.Downloaded != 1 {
		t.Fatalf("first: %+v %v", result, err)
	}
	env.local.drain(t)
	restartSyncService(env)
	result, err := env.runSync(t, target.ID)
	if err != nil || result.Uploaded != 0 || result.Downloaded != 0 || len(result.Conflicts) != 0 {
		t.Fatalf("unchanged: %+v %v", result, err)
	}
}

func TestPublishedDownloadDeletedBeforeNextRunMirrorsDelete(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "deleted")
	target := env.createTarget(t, bucket.ID)
	env.putRemoteObject(t, "a", []byte("data"))
	if _, err := env.runSync(t, target.ID); err != nil {
		t.Fatal(err)
	}
	env.local.drain(t)
	node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "a")
	if !ok {
		t.Fatal("missing")
	}
	if err := env.local.files.Delete(context.Background(), env.ownerID, node.ID); err != nil {
		t.Fatal(err)
	}
	restartSyncService(env)
	result, err := env.runSync(t, target.ID)
	if err != nil || result.DeletedRemote != 1 || result.Downloaded != 0 {
		t.Fatalf("published then deleted: %+v %v", result, err)
	}
}

func TestLostPutResponseMayModifyFailedObject(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	wrapRemote(t, env, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "PUT" {
				next.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			for {
				processed, err := env.remote.zoneWrite.ConsumeOne(context.Background())
				if err != nil {
					t.Error(err)
					break
				}
				if !processed {
					break
				}
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
		})
	})
	bucket := env.newLocalBucket(t, "lost-response")
	target := env.createTarget(t, bucket.ID)
	env.putLocalFile(t, bucket.RootFileID, "a", []byte("uploaded"))
	result, err := env.runSync(t, target.ID)
	if err != nil || len(result.Failed) != 1 || result.Uploaded != 0 {
		t.Fatalf("lost response: %+v %v", result, err)
	}
	if data, ok := env.getRemoteObject(t, "a"); !ok || string(data) != "uploaded" {
		t.Fatalf("PUT did not persist: %q %v", data, ok)
	}
}

func TestQueuedDownloadCannotOverwriteNewerLocalVersion(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		t.Run(fmt.Sprint(overwrite), func(t *testing.T) {
			env := newSyncTestEnv(t, testEpoch)
			bucket := env.newLocalBucket(t, "cas")
			env.putLocalFile(t, bucket.RootFileID, "edit-source", []byte("user-edit"))
			edited, _ := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "edit-source")
			target := env.createTarget(t, bucket.ID)
			if overwrite {
				env.putLocalFile(t, bucket.RootFileID, "a", []byte("old"))
			}
			if _, err := env.runSync(t, target.ID); err != nil {
				t.Fatal(err)
			}
			env.putRemoteObject(t, "a", []byte("new"))
			if r, err := env.runSync(t, target.ID); err != nil || r.Downloaded != 1 {
				t.Fatalf("download: %+v %v", r, err)
			}
			if _, err := env.local.files.PutFile(context.Background(), env.ownerID, &bucket.RootFileID, "a", edited.SizeBytes, *edited.ContentID); err != nil {
				t.Fatal(err)
			}
			env.local.drain(t)
			node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "a")
			if !ok || node.ContentID == nil || *node.ContentID != *edited.ContentID {
				t.Fatalf("newer local version overwritten: %+v", node)
			}
		})
	}
}

func TestPublicationReceiptFailureRollsBackFile(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "rollback")
	target := env.createTarget(t, bucket.ID)
	env.putRemoteObject(t, "a", []byte("data"))
	if _, err := env.runSync(t, target.ID); err != nil {
		t.Fatal(err)
	}
	cfg := mustResolve(t, env.svc)
	trigger := cfg.publicationsTable() + "_reject"
	if _, err := cfg.db.ExecContext(context.Background(), fmt.Sprintf("CREATE TRIGGER `%s` BEFORE UPDATE OF state ON `%s` WHEN NEW.state = 1 BEGIN SELECT RAISE(ABORT,'synthetic receipt failure'); END", trigger, cfg.publicationsTable())); err != nil {
		t.Fatal(err)
	}
	env.local.drain(t)
	if _, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "a"); ok {
		t.Fatal("file published despite receipt failure")
	}
	var persisted int
	if err := cfg.db.QueryRowContext(context.Background(), fmt.Sprintf("SELECT COUNT(*) FROM `%sfiles` WHERE name = 'a'", env.local.prefix)).Scan(&persisted); err != nil || persisted != 0 {
		t.Fatalf("file SQL did not roll back: %d %v", persisted, err)
	}
	if _, err := cfg.db.ExecContext(context.Background(), "DROP TRIGGER `"+trigger+"`"); err != nil {
		t.Fatal(err)
	}
	restartSyncService(env)
	r, err := env.runSync(t, target.ID)
	if err != nil || r.Downloaded != 1 || r.DeletedRemote != 0 {
		t.Fatalf("retry: %+v %v", r, err)
	}
	env.local.drain(t)
}

func TestPublishedTaskReplayDoesNotOverwriteUserEdit(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "replay")
	env.putLocalFile(t, bucket.RootFileID, "edit-source", []byte("user-edit"))
	edit, _ := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "edit-source")
	target := env.createTarget(t, bucket.ID)
	env.putRemoteObject(t, "a", []byte("data"))
	if _, err := env.runSync(t, target.ID); err != nil {
		t.Fatal(err)
	}
	cfg := mustResolve(t, env.svc)
	trigger := env.local.prefix + "retain_task"
	if _, err := cfg.db.ExecContext(context.Background(), fmt.Sprintf("CREATE TRIGGER `%s` BEFORE DELETE ON `%supload_tasks` BEGIN SELECT RAISE(ABORT,'synthetic cleanup failure'); END", trigger, env.local.prefix)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = cfg.db.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS `"+trigger+"`") })
	if processed, err := env.local.zoneWrite.ConsumeOne(context.Background()); err == nil || !processed {
		t.Fatalf("publication must report cleanup failure: %v %v", processed, err)
	}
	var state int
	if err := cfg.db.QueryRowContext(context.Background(), "SELECT state FROM `"+cfg.publicationsTable()+"` WHERE target_id=?", target.ID[:]).Scan(&state); err != nil || state != 1 {
		t.Fatal("publication did not commit before cleanup failure", state, err)
	}
	if _, err := env.local.files.PutFile(context.Background(), env.ownerID, &bucket.RootFileID, "a", edit.SizeBytes, *edit.ContentID); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.db.ExecContext(context.Background(), "DROP TRIGGER `"+trigger+"`"); err != nil {
		t.Fatal(err)
	}
	restartSyncService(env)
	env.svc.InstallPublisher()
	env.local.drain(t)
	node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "a")
	if !ok || node.ContentID == nil || *node.ContentID != *edit.ContentID {
		t.Fatal("replayed publication overwrote edit")
	}
}

func TestChangedScopeCancelsQueuedPublication(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "scope")
	target := env.createTarget(t, bucket.ID)
	env.putRemoteObject(t, "a", []byte("old-scope"))
	if _, err := env.runSync(t, target.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.Update(context.Background(), env.ownerID, target.ID, UpdateTargetInput{Endpoint: target.Endpoint, RemoteBucket: "new-scope", AccessKeyID: target.AccessKeyID}); err != nil {
		t.Fatal(err)
	}
	env.local.drain(t)
	if _, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "a"); ok {
		t.Fatal("canceled old-scope task published")
	}
}

func TestNextDownloadFailureKeepsLastPublishedBaseline(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "successive")
	target := env.createTarget(t, bucket.ID)
	env.putRemoteObject(t, "a", []byte("v1"))
	if _, err := env.runSync(t, target.ID); err != nil {
		t.Fatal(err)
	}
	env.local.drain(t)
	// 未经额外空跑，下一次下载立即替换回执；必须先保留上一份成功发布的基线。
	env.putRemoteObject(t, "a", []byte("v2"))
	if r, err := env.runSync(t, target.ID); err != nil || r.Downloaded != 1 {
		t.Fatalf("second download: %+v %v", r, err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte("v2")))
	if err := os.Remove(env.local.uploadCache.Path(sum, env.ownerID)); err != nil {
		t.Fatal(err)
	}
	env.local.drain(t)
	restartSyncService(env)
	r, err := env.runSync(t, target.ID)
	if err != nil || r.Downloaded != 1 || r.Uploaded != 0 || len(r.Conflicts) != 0 {
		t.Fatalf("lost previous publication evidence: %+v %v", r, err)
	}
}

// 从真实同步下载入口触发回执写入失败，队列、回执、物理缓存和配额必须一起回滚。
func TestDownloadReceiptInsertFailureRollsBackOwnership(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "enqueue-rollback")
	target := env.createTarget(t, bucket.ID)
	env.putRemoteObject(t, "a", []byte("remote-bytes"))
	cfg := mustResolve(t, env.svc)
	table := cfg.publicationsTable()
	trigger := table + "_reject_insert"
	if _, err := cfg.db.ExecContext(context.Background(), fmt.Sprintf("CREATE TRIGGER `%s` AFTER INSERT ON `%s` BEGIN SELECT RAISE(FAIL,'receipt enqueue failure'); END", trigger, table)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = cfg.db.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS `"+trigger+"`") })
	before := env.local.uploadCache.Remaining()
	result, err := env.runSync(t, target.ID)
	if err != nil || len(result.Failed) != 1 || result.Downloaded != 0 {
		t.Fatalf("download failure: %+v %v", result, err)
	}
	count, _, qerr := env.local.uploadCache.QueueStats(context.Background())
	if qerr != nil || count != 0 {
		t.Fatal("orphan task", count, qerr)
	}
	var receipts int
	if err := cfg.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM `"+table+"`").Scan(&receipts); err != nil || receipts != 0 {
		t.Fatal("orphan receipt", receipts, err)
	}
	entries, e := os.ReadDir(env.local.uploadCache.Dir)
	if e != nil || len(entries) != 0 {
		t.Fatal("orphan cache", entries, e)
	}
	if got := env.local.uploadCache.Remaining(); got != before {
		t.Fatal("quota leaked", got, before)
	}
	if data, ok := env.getRemoteObject(t, "a"); !ok || string(data) != "remote-bytes" {
		t.Fatal("remote changed", string(data), ok)
	}
	if _, err := cfg.db.ExecContext(context.Background(), "DROP TRIGGER `"+trigger+"`"); err != nil {
		t.Fatal(err)
	}
	result, err = env.runSync(t, target.ID)
	if err != nil || result.Downloaded != 1 {
		t.Fatalf("retry: %+v %v", result, err)
	}
	env.local.drain(t)
	node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "a")
	if !ok || node.ContentID == nil {
		t.Fatal("retry did not publish")
	}
	if got := string(readLocalContent(t, env.local.zoneWrite, *node.ContentID)); got != "remote-bytes" {
		t.Fatal(got)
	}
	if got := env.local.uploadCache.Remaining(); got != before {
		t.Fatal("successful cleanup quota", got, before)
	}
}
