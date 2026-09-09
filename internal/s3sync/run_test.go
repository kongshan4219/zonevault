package s3sync

import (
	"context"
	"io"
	"testing"

	"github.com/google/uuid"

	"zonevault/internal/zonewrite"
)

func TestRunFirstSyncIsZeroDeleteUnion(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	env.putLocalFile(t, bucket.RootFileID, "local-only.txt", []byte("local content"))
	env.putRemoteObject(t, "remote-only.txt", []byte("remote content"))
	target := env.createTarget(t, bucket.ID)

	result, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("Run: %v", ferr)
	}
	if !result.IsFirstSync {
		t.Fatalf("result.IsFirstSync = false, want true")
	}
	if result.Uploaded != 1 || result.Downloaded != 1 || result.DeletedLocal != 0 || result.DeletedRemote != 0 {
		t.Fatalf("result = %+v, want uploaded=1 downloaded=1 deleted*=0 (zero-delete-union)", result)
	}
	if len(result.Conflicts) != 0 || len(result.Failed) != 0 {
		t.Fatalf("result = %+v, want no conflicts/failures", result)
	}

	if data, ok := env.getRemoteObject(t, "local-only.txt"); !ok || string(data) != "local content" {
		t.Fatalf("remote local-only.txt = (%q, %v), want (\"local content\", true)", data, ok)
	}
	env.local.drain(t) // 落地远端下载到本地的 remote-only.txt(异步入队)
	if node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "remote-only.txt"); !ok || node.Type != "file" {
		t.Fatalf("local remote-only.txt not landed: ok=%v node=%+v", ok, node)
	}

	updated, ferr := env.svc.getOwnedTarget(context.Background(), mustResolve(t, env.svc), env.ownerID, target.ID)
	if ferr != nil {
		t.Fatalf("getOwnedTarget: %v", ferr)
	}
	if updated.LastSyncAt == nil || updated.LastSyncFailed {
		t.Fatalf("updated target = %+v, want LastSyncAt set and LastSyncFailed=false", updated)
	}
}

func mustResolve(t *testing.T, svc *Service) *resolved {
	t.Helper()
	cfg, err := svc.resolve()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	return cfg
}

func TestRunSecondSyncMirrorsDeletes(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	env.putLocalFile(t, bucket.RootFileID, "stays.txt", []byte("stays"))
	env.putLocalFile(t, bucket.RootFileID, "local-deletes-me.txt", []byte("will be deleted locally"))
	env.putRemoteObject(t, "remote-deletes-me.txt", []byte("will be deleted remotely"))
	target := env.createTarget(t, bucket.ID)

	if _, ferr := env.runSync(t, target.ID); ferr != nil {
		t.Fatalf("first Run: %v", ferr)
	}
	env.local.drain(t)

	// 本地删除 local-deletes-me.txt(下次同步应该镜像删远端的同名对象)。
	node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "local-deletes-me.txt")
	if !ok {
		t.Fatalf("local-deletes-me.txt missing before delete")
	}
	if ferr := env.local.files.Delete(context.Background(), env.ownerID, node.ID); ferr != nil {
		t.Fatalf("Delete local-deletes-me.txt: %v", ferr)
	}
	// 远端删除 remote-deletes-me.txt(下次同步应该镜像删本地的同名对象)。
	if ferr := deleteRemoteObject(context.Background(), buildClient(env.remoteServer.URL, env.accessKeyID, env.secretKey), env.remoteBucket, "remote-deletes-me.txt"); ferr != nil {
		t.Fatalf("delete remote-deletes-me.txt: %v", ferr)
	}

	result, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("second Run: %v", ferr)
	}
	if result.IsFirstSync {
		t.Fatalf("result.IsFirstSync = true, want false on second sync")
	}
	if result.DeletedLocal != 1 || result.DeletedRemote != 1 {
		t.Fatalf("result = %+v, want deletedLocal=1 deletedRemote=1", result)
	}
	if result.Uploaded != 0 || result.Downloaded != 0 {
		t.Fatalf("result = %+v, want no new transfers", result)
	}

	if _, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "remote-deletes-me.txt"); ok {
		t.Fatalf("remote-deletes-me.txt still present locally after mirror-delete")
	}
	if data, ok := env.getRemoteObject(t, "local-deletes-me.txt"); ok {
		t.Fatalf("local-deletes-me.txt still present remotely after mirror-delete: %q", data)
	}
	if _, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "stays.txt"); !ok {
		t.Fatalf("stays.txt was unexpectedly removed")
	}
}

func TestRunDetectsTrueConflictAndKeepsBothCopies(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	env.putLocalFile(t, bucket.RootFileID, "shared.txt", []byte("v1"))
	env.putRemoteObject(t, "shared.txt", []byte("v1"))
	target := env.createTarget(t, bucket.ID)

	if _, ferr := env.runSync(t, target.ID); ferr != nil {
		t.Fatalf("first Run: %v", ferr)
	}
	env.local.drain(t)

	// 两侧各自独立修改同一个 key,内容不一致——真冲突。
	env.putLocalFile(t, bucket.RootFileID, "shared.txt", []byte("local edit"))
	env.putRemoteObject(t, "shared.txt", []byte("remote edit"))

	result, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("second Run: %v", ferr)
	}
	if len(result.Conflicts) != 1 || result.Conflicts[0].Key != "shared.txt" {
		t.Fatalf("result.Conflicts = %+v, want one entry for shared.txt", result.Conflicts)
	}
	copyKey := result.Conflicts[0].ConflictCopyKey
	if copyKey == "" {
		t.Fatalf("conflict copy key is empty")
	}
	env.local.drain(t)

	// 原 key 本地内容应该保持本地那份没被覆盖。
	local, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "shared.txt")
	if !ok {
		t.Fatalf("shared.txt missing locally after conflict")
	}
	if content := readLocalContent(t, env.local.zoneWrite, *local.ContentID); string(content) != "local edit" {
		t.Fatalf("local shared.txt content = %q, want unchanged %q", content, "local edit")
	}

	// 冲突副本应该是远端那份内容("remote edit")。
	copyNode, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, copyKey)
	if !ok {
		t.Fatalf("conflict copy %q not landed locally", copyKey)
	}
	if content := readLocalContent(t, env.local.zoneWrite, *copyNode.ContentID); string(content) != "remote edit" {
		t.Fatalf("conflict copy content = %q, want %q", content, "remote edit")
	}

	// 远端原 key 应该保持不变("remote edit"),没有被本地覆盖。
	if data, ok := env.getRemoteObject(t, "shared.txt"); !ok || string(data) != "remote edit" {
		t.Fatalf("remote shared.txt = (%q, %v), want (\"remote edit\", true) unchanged", data, ok)
	}

	// 再跑一次同步:两侧相对基线都没有再变化,不应该重复上报冲突。
	result2, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("third Run: %v", ferr)
	}
	if len(result2.Conflicts) != 0 {
		t.Fatalf("result2.Conflicts = %+v, want no repeated conflict report", result2.Conflicts)
	}
}

func TestRunRejectsConcurrentRunsOnSameTarget(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	target := env.createTarget(t, bucket.ID)

	if !env.svc.tryAcquire(target.ID) {
		t.Fatalf("tryAcquire: want true on first call")
	}
	defer env.svc.releaseRunning(target.ID)

	_, ferr := env.svc.Run(context.Background(), env.ownerID, target.ID)
	if ferr == nil || ferr.Code != CodeSyncAlreadyRunning {
		t.Fatalf("Run while locked error = %v, want %s", ferr, CodeSyncAlreadyRunning)
	}
}

func TestRunUnreachableEndpointMakesNoChanges(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	env.putLocalFile(t, bucket.RootFileID, "a.txt", []byte("a"))

	target, ferr := env.svc.Create(context.Background(), env.ownerID, CreateTargetInput{
		BucketID: bucket.ID, Endpoint: "http://127.0.0.1:1", RemoteBucket: "whatever",
		AccessKeyID: "AKID", SecretAccessKey: "secret",
	})
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	_, runErr := env.svc.Run(context.Background(), env.ownerID, target.ID)
	if runErr == nil || runErr.Code != CodeUpstreamUnreachable {
		t.Fatalf("Run(unreachable) error = %v, want %s", runErr, CodeUpstreamUnreachable)
	}

	reloaded, ferr := env.svc.getOwnedTarget(context.Background(), mustResolve(t, env.svc), env.ownerID, target.ID)
	if ferr != nil {
		t.Fatalf("getOwnedTarget: %v", ferr)
	}
	if reloaded.LastSyncAt != nil {
		t.Fatalf("reloaded.LastSyncAt = %v, want nil (\"同步未能开始\"不应该产生任何改动)", reloaded.LastSyncAt)
	}

	var count int
	if err := testDB(t).QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+env.svc.BaselineTable+"` WHERE target_id = ?", target.ID[:]).Scan(&count); err != nil {
		t.Fatalf("count baseline rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("baseline row count = %d, want 0 after failed connection attempt", count)
	}
}

// readLocalContent 读出 contentID 对应的完整本地内容,供测试校验落地字节
// 和预期是否一致。
func readLocalContent(t *testing.T, zw *zonewrite.Service, contentID uuid.UUID) []byte {
	t.Helper()
	loc, found, avail, err := zw.ResolveContent(context.Background(), contentID)
	if err != nil || !found || !avail {
		t.Fatalf("ResolveContent(%s): found=%v avail=%v err=%v", contentID, found, avail, err)
	}
	segReader := zonewrite.NewSegmentReader(loc.MountPoint, loc.Segments, loc.TotalLength)
	defer segReader.Close()
	data, err := io.ReadAll(segReader)
	if err != nil {
		t.Fatalf("read content %s: %v", contentID, err)
	}
	return data
}
