package s3sync

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
)

func TestPendingDownloadDoesNotDeleteSource(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "pending")
	env.putRemoteObject(t, "source.txt", []byte("source"))
	target := env.createTarget(t, bucket.ID)
	first, ferr := env.runSync(t, target.ID)
	if ferr != nil || first.Downloaded != 1 {
		t.Fatalf("first: %+v %v", first, ferr)
	}
	for i := 0; i < 2; i++ {
		result, ferr := env.runSync(t, target.ID)
		if ferr != nil || result.DeletedRemote != 0 {
			t.Fatalf("pending: %+v %v", result, ferr)
		}
	}
	if _, ok := env.getRemoteObject(t, "source.txt"); !ok {
		t.Fatal("source deleted")
	}
	env.local.drain(t)
	if _, ferr := env.runSync(t, target.ID); ferr != nil {
		t.Fatal(ferr)
	}
	node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "source.txt")
	if !ok {
		t.Fatal("not published")
	}
	if ferr := env.local.files.Delete(context.Background(), env.ownerID, node.ID); ferr != nil {
		t.Fatal(ferr)
	}
	result, ferr := env.runSync(t, target.ID)
	if ferr != nil || result.DeletedRemote != 1 {
		t.Fatalf("published deletion: %+v %v", result, ferr)
	}
}

func TestChangingRemoteBucketStartsUnion(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%v", partial), func(t *testing.T) { testChangedBucketUnion(t, partial) })
	}
}

func testChangedBucketUnion(t *testing.T, partial bool) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "local")
	env.putLocalFile(t, bucket.RootFileID, "keep.txt", []byte("keep"))
	target := env.createTarget(t, bucket.ID)
	if _, ferr := env.runSync(t, target.ID); ferr != nil {
		t.Fatal(ferr)
	}
	folder, folderErr := env.remote.files.CreateFolder(context.Background(), env.ownerID, nil, "new-remote")
	if folderErr != nil {
		t.Fatal(folderErr)
	}
	if _, err := env.remote.s3.CreateBucket(context.Background(), env.ownerID, "new-remote", folder.ID); err != nil {
		t.Fatal(err)
	}
	if partial {
		env.putLocalFile(t, bucket.RootFileID, "shared.txt", []byte("shared"))
		if _, err := env.runSync(t, target.ID); err != nil {
			t.Fatal(err)
		}
		mustPutObject(t, env.remoteServer.URL, env.accessKeyID, env.secretKey, "new-remote", "shared.txt", []byte("shared"))
		env.remote.drain(t)
	}
	_, ferr := env.svc.Update(context.Background(), env.ownerID, target.ID, UpdateTargetInput{Endpoint: target.Endpoint, RemoteBucket: "new-remote", AccessKeyID: target.AccessKeyID})
	if ferr != nil {
		t.Fatal(ferr)
	}
	result, ferr := env.runSync(t, target.ID)
	if ferr != nil || result.DeletedLocal != 0 || result.Uploaded != 1 {
		t.Fatalf("changed scope: %+v %v", result, ferr)
	}
}

// 合成缓存损坏使真实 worker 走失败清理；下一轮仍应从远端重试。
func TestDownloadPublicationMatrix(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		for _, state := range []string{"pending", "failed", "published"} {
			t.Run(fmt.Sprintf("overwrite=%v/%s", overwrite, state), func(t *testing.T) {
				env := newSyncTestEnv(t, testEpoch)
				bucket := env.newLocalBucket(t, "matrix")
				target := env.createTarget(t, bucket.ID)
				if overwrite {
					env.putLocalFile(t, bucket.RootFileID, "source.txt", []byte("old"))
					if _, err := env.runSync(t, target.ID); err != nil {
						t.Fatal(err)
					}
				}
				env.putRemoteObject(t, "source.txt", []byte("new"))
				result, err := env.runSync(t, target.ID)
				if err != nil || result.Downloaded != 1 {
					t.Fatalf("download: %+v %v", result, err)
				}
				switch state {
				case "failed":
					sum := fmt.Sprintf("%x", sha256.Sum256([]byte("new")))
					if err := os.Remove(env.local.uploadCache.Path(sum, env.ownerID)); err != nil {
						t.Fatal(err)
					}
					env.local.drain(t)
				case "published":
					env.local.drain(t)
				}
				// 定时执行也必须遵守同一保护；随后再手动运行验证不会重复入队。
				env.svc.runScheduledOnce(context.Background(), target)
				result, err = env.runSync(t, target.ID)
				if err != nil || result.DeletedRemote != 0 || result.DeletedLocal != 0 || result.Uploaded != 0 {
					t.Fatalf("rerun: %+v %v", result, err)
				}
				if data, ok := env.getRemoteObject(t, "source.txt"); !ok || string(data) != "new" {
					t.Fatalf("source changed: %q %v", data, ok)
				}
				count, _, qerr := env.local.uploadCache.QueueStats(context.Background())
				if qerr != nil {
					t.Fatal(qerr)
				}
				want := uint64(1)
				if state == "published" {
					want = 0
				}
				if uint64(count) != want {
					t.Fatalf("queue=%d want %d", count, want)
				}
				preview, perr := env.svc.Preview(context.Background(), env.ownerID, target.ID)
				if perr != nil || preview.DeletedRemote != 0 || preview.DeletedLocal != 0 {
					t.Fatalf("preview: %+v %v", preview, perr)
				}
			})
		}
	}
}

func TestUpdateScopeMatrix(t *testing.T) {
	for _, field := range []string{"bucket", "endpoint", "credentials", "region", "schedule", "trailing-slash"} {
		t.Run(field, func(t *testing.T) {
			svc, owner, bucket := newCRUDTestEnv(t)
			target, err := svc.Create(context.Background(), owner, validCreateInput(bucket))
			if err != nil {
				t.Fatal(err)
			}
			cfg := mustResolve(t, svc)
			state := &execState{baselineUpserts: map[string]baselineRow{"a": {localMD5: strPtr("md5"), remoteETag: strPtr("etag")}}}
			if err := svc.commitRun(context.Background(), cfg, target.ID, state, testEpoch); err != nil {
				t.Fatal(err)
			}
			in := UpdateTargetInput{Endpoint: target.Endpoint, RemoteBucket: target.RemoteBucket, AccessKeyID: target.AccessKeyID}
			reset := false
			switch field {
			case "bucket":
				in.RemoteBucket = "other"
				reset = true
			case "endpoint":
				in.Endpoint = "https://other.example.com"
				reset = true
			case "credentials":
				in.AccessKeyID = "rotated"
				in.SecretAccessKey = "rotated"
			case "region":
				in.Region = "eu-west-1"
			case "schedule":
				in.ScheduleEnabled = true
				in.ScheduleIntervalMinutes = 60
			case "trailing-slash":
				in.Endpoint += "/"
			}
			updated, err := svc.Update(context.Background(), owner, target.ID, in)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := svc.loadBaseline(context.Background(), cfg, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if (len(rows) == 0) != reset || (updated.LastSyncAt == nil) != reset {
				t.Fatalf("reset=%v rows=%v target=%+v", reset, rows, updated)
			}
			if !svc.tryAcquire(target.ID) {
				t.Fatal("lock")
			}
			defer svc.releaseRunning(target.ID)
			if _, err := svc.Update(context.Background(), owner, target.ID, in); err == nil || err.Code != CodeSyncAlreadyRunning {
				t.Fatalf("concurrent update: %v", err)
			}
		})
	}
}

func TestScopeResetRollsBackWithUpdateFailure(t *testing.T) {
	svc, owner, bucket := newCRUDTestEnv(t)
	target, err := svc.Create(context.Background(), owner, validCreateInput(bucket))
	if err != nil {
		t.Fatal(err)
	}
	cfg := mustResolve(t, svc)
	state := &execState{baselineUpserts: map[string]baselineRow{"a": {localMD5: strPtr("md5"), remoteETag: strPtr("etag")}}}
	if err := svc.commitRun(context.Background(), cfg, target.ID, state, testEpoch); err != nil {
		t.Fatal(err)
	}
	trigger := cfg.targetsTable + "_reject_update"
	if _, err := cfg.db.ExecContext(context.Background(), fmt.Sprintf("CREATE TRIGGER `%s` BEFORE UPDATE OF endpoint ON `%s` BEGIN SELECT RAISE(ABORT, 'synthetic failure'); END", trigger, cfg.targetsTable)); err != nil {
		t.Fatal(err)
	}
	defer cfg.db.ExecContext(context.Background(), "DROP TRIGGER `"+trigger+"`")
	_, err = svc.Update(context.Background(), owner, target.ID, UpdateTargetInput{Endpoint: target.Endpoint, RemoteBucket: "other", AccessKeyID: target.AccessKeyID})
	if err == nil {
		t.Fatal("expected failure")
	}
	rows, err := svc.loadBaseline(context.Background(), cfg, target.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("baseline lost: %v %v", rows, err)
	}
	got, err := svc.getOwnedTarget(context.Background(), cfg, owner, target.ID)
	if err != nil || got.RemoteBucket != target.RemoteBucket || got.LastSyncAt == nil {
		t.Fatalf("target changed: %+v %v", got, err)
	}
}

func TestFinalCommitErrorDoesNotRollbackRemoteUpload(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "commit-error")
	env.putLocalFile(t, bucket.RootFileID, "uploaded.txt", []byte("uploaded"))
	target := env.createTarget(t, bucket.ID)
	cfg := mustResolve(t, env.svc)
	trigger := cfg.baselineTable + "_reject_insert"
	if _, err := cfg.db.ExecContext(context.Background(), fmt.Sprintf("CREATE TRIGGER `%s` BEFORE INSERT ON `%s` BEGIN SELECT RAISE(ABORT, 'synthetic failure'); END", trigger, cfg.baselineTable)); err != nil {
		t.Fatal(err)
	}
	defer cfg.db.ExecContext(context.Background(), "DROP TRIGGER `"+trigger+"`")
	_, err := env.runSync(t, target.ID)
	if err == nil || err.Code != CodeInternal {
		t.Fatalf("expected final error: %v", err)
	}
	if data, ok := env.getRemoteObject(t, "uploaded.txt"); !ok || string(data) != "uploaded" {
		t.Fatalf("expected completed upload: %q %v", data, ok)
	}
}
