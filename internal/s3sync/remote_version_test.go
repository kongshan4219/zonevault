package s3sync

import (
	"context"
	"crypto/md5"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// 列举后远端发生改变时，回执必须描述实际 GET 字节对应的版本。
func TestDownloadReceiptUsesGetVersion(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "versions")
	env.putRemoteObject(t, "a", []byte("version-one"))
	var changed atomic.Bool
	var actualETag atomic.Value
	wrapRemote(t, env, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" && r.URL.Query().Get("list-type") == "" && changed.CompareAndSwap(false, true) {
				actualETag.Store(env.putRemoteObject(t, "a", []byte("version-two")))
			}
			next.ServeHTTP(w, r)
		})
	})
	target := env.createTarget(t, bucket.ID)
	r, err := env.runSync(t, target.ID)
	if err != nil || r.Downloaded != 1 || len(r.Failed) != 0 {
		t.Fatalf("download: %+v %v", r, err)
	}
	cfg := mustResolve(t, env.svc)
	var gotMD5, gotETag string
	if err := cfg.db.QueryRowContext(context.Background(), "SELECT local_md5,remote_etag FROM `"+cfg.publicationsTable()+"` WHERE target_id=?", target.ID[:]).Scan(&gotMD5, &gotETag); err != nil {
		t.Fatal(err)
	}
	if gotETag != actualETag.Load() || gotMD5 != fmt.Sprintf("%x", md5.Sum([]byte("version-two"))) {
		t.Fatalf("receipt does not identify GET version: md5=%s etag=%s actual=%v", gotMD5, gotETag, actualETag.Load())
	}
	env.local.drain(t)
}

// 副本路径不同于原 key；发布前及发布后清理失败时都必须保护原 key。
func TestConflictReceiptProtectsOriginalUntilCleanup(t *testing.T) {
	for _, baseline := range []bool{false, true} {
		t.Run(fmt.Sprintf("baseline=%v", baseline), func(t *testing.T) {
			env := newSyncTestEnv(t, testEpoch)
			bucket := env.newLocalBucket(t, "conflict-pending")
			target := env.createTarget(t, bucket.ID)
			if baseline {
				env.putLocalFile(t, bucket.RootFileID, "a", []byte("base"))
				env.putRemoteObject(t, "a", []byte("base"))
				if _, err := env.runSync(t, target.ID); err != nil {
					t.Fatal(err)
				}
			}
			env.putLocalFile(t, bucket.RootFileID, "a", []byte("local"))
			env.putRemoteObject(t, "a", []byte("remote"))
			r, err := env.runSync(t, target.ID)
			if err != nil || len(r.Conflicts) != 1 {
				t.Fatalf("initial: %+v %v", r, err)
			}
			copyKey := r.Conflicts[0].ConflictCopyKey
			assertSkipped := func() {
				t.Helper()
				r, err := env.runSync(t, target.ID)
				if err != nil || r.Uploaded+r.Downloaded+r.DeletedLocal+r.DeletedRemote+len(r.Conflicts)+len(r.Failed) != 0 {
					t.Fatalf("pending original not skipped: %+v %v", r, err)
				}
			}
			restartSyncService(env)
			assertSkipped()
			cfg := mustResolve(t, env.svc)
			trigger := env.local.prefix + "retain_conflict_task"
			if _, err := cfg.db.ExecContext(context.Background(), fmt.Sprintf("CREATE TRIGGER `%s` BEFORE DELETE ON `%supload_tasks` BEGIN SELECT RAISE(ABORT,'synthetic conflict cleanup failure'); END", trigger, env.local.prefix)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = cfg.db.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS `"+trigger+"`") })
			if processed, err := env.local.zoneWrite.ConsumeOne(context.Background()); err == nil || !processed {
				t.Fatalf("expected cleanup failure: %v %v", processed, err)
			}
			assertSkipped()
			var state int
			if err := cfg.db.QueryRowContext(context.Background(), "SELECT state FROM `"+cfg.publicationsTable()+"` WHERE target_id=? AND object_key='a'", target.ID[:]).Scan(&state); err != nil || state != 1 {
				t.Fatalf("published receipt lost before cleanup: state=%d err=%v", state, err)
			}
			if _, err := cfg.db.ExecContext(context.Background(), "DROP TRIGGER `"+trigger+"`"); err != nil {
				t.Fatal(err)
			}
			env.local.drain(t)
			env.svc.Now = func() time.Time { return testEpoch.Add(time.Second) }
			r, err = env.runSync(t, target.ID)
			if err != nil || r.Uploaded != 1 || r.Downloaded != 0 || len(r.Conflicts)+len(r.Failed) != 0 {
				t.Fatalf("copy propagation: %+v %v", r, err)
			}
			env.remote.drain(t)
			if data, exists := env.getRemoteObject(t, copyKey); !exists || string(data) != "remote" {
				t.Fatal("conflict copy not preserved")
			}
			assertSkipped()
		})
	}
}

// 冲突副本发布失败后，两份原内容还在，但不能因此丢掉再次生成副本的机会。
func TestConflictCopyPublicationFailureRemainsRetryable(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "conflict-retry")
	env.putLocalFile(t, bucket.RootFileID, "a", []byte("v1"))
	env.putRemoteObject(t, "a", []byte("v1"))
	target := env.createTarget(t, bucket.ID)
	if _, err := env.runSync(t, target.ID); err != nil {
		t.Fatal(err)
	}
	env.putLocalFile(t, bucket.RootFileID, "a", []byte("local edit"))
	env.putRemoteObject(t, "a", []byte("remote edit"))
	r, err := env.runSync(t, target.ID)
	if err != nil || len(r.Conflicts) != 1 {
		t.Fatalf("conflict: %+v %v", r, err)
	}
	copyKey := r.Conflicts[0].ConflictCopyKey
	db := env.svc.DB
	trigger := env.local.prefix + "reject_conflict"
	if _, err := db.ExecContext(context.Background(), fmt.Sprintf("CREATE TRIGGER `%s` BEFORE INSERT ON `%sfiles` WHEN NEW.name = '%s' BEGIN SELECT RAISE(ABORT,'synthetic conflict publication failure'); END", trigger, env.local.prefix, copyKey)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS `"+trigger+"`") })
	env.local.drain(t)
	if _, exists := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, copyKey); exists {
		t.Fatal("copy unexpectedly published")
	}
	if _, err := db.ExecContext(context.Background(), "DROP TRIGGER `"+trigger+"`"); err != nil {
		t.Fatal(err)
	}
	r, err = env.runSync(t, target.ID)
	if err != nil || len(r.Conflicts) != 1 {
		t.Fatalf("conflict disappeared after failed publication: %+v %v", r, err)
	}
	env.local.drain(t)
}

// 两侧都主动删除原 key 后，成功回执仍须参与本轮确认，不能成为永久孤儿。
func TestPublishedReceiptReconcilesWhenOriginalIsGone(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict=%v", conflict), func(t *testing.T) {
			env := newSyncTestEnv(t, testEpoch)
			bucket := env.newLocalBucket(t, "receipt-gone")
			if conflict {
				env.putLocalFile(t, bucket.RootFileID, "a", []byte("local"))
			}
			env.putRemoteObject(t, "a", []byte("remote"))
			target := env.createTarget(t, bucket.ID)
			if r, err := env.runSync(t, target.ID); err != nil || r.Downloaded+len(r.Conflicts) != 1 {
				t.Fatalf("initial publication: %+v %v", r, err)
			}
			env.local.drain(t)
			node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "a")
			if !ok {
				t.Fatal("original missing")
			}
			if err := env.local.files.Delete(context.Background(), env.ownerID, node.ID); err != nil {
				t.Fatal(err)
			}
			if err := deleteRemoteObject(context.Background(), buildClient(env.remoteServer.URL, env.accessKeyID, env.secretKey, ""), env.remoteBucket, "a"); err != nil {
				t.Fatal(err)
			}
			restartSyncService(env)
			if r, err := env.runSync(t, target.ID); err != nil || len(r.Failed)+len(r.Conflicts)+r.Downloaded+r.DeletedLocal+r.DeletedRemote != 0 {
				t.Fatalf("reconcile: %+v %v", r, err)
			}
			cfg := mustResolve(t, env.svc)
			for _, table := range []string{cfg.publicationsTable(), cfg.baselineTable} {
				var count int
				if err := cfg.db.QueryRowContext(context.Background(), "SELECT count(*) FROM `"+table+"` WHERE target_id=? AND object_key='a'", target.ID[:]).Scan(&count); err != nil || count != 0 {
					t.Fatalf("original receipt/baseline orphan: table=%s count=%d err=%v", table, count, err)
				}
			}
		})
	}
}
