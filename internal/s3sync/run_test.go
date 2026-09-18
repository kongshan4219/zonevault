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
	if ferr := deleteRemoteObject(context.Background(), buildClient(env.remoteServer.URL, env.accessKeyID, env.secretKey, ""), env.remoteBucket, "remote-deletes-me.txt"); ferr != nil {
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

// TestRunUnreachableEndpointMakesNoDataChanges:连接阶段失败走"同步未能开始"
// (docs/slices/36-s3-bucket-sync.md §2),不上传、不下载、不删除、不写基线。
// 这条断言原来还要求 last_sync_at 保持 NULL;切片 37 §7 的修复记录把 §2 的
// "不产生任何改动"收窄为"不改动任何文件、对象和基线"——失败的这次尝试要记进
// last_sync_at/last_sync_failed,否则 isDue 每一轮 60 秒扫描都判定到期(用户
// 2026-09-19 确认这次收窄)。
func TestRunUnreachableEndpointMakesNoDataChanges(t *testing.T) {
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
	if reloaded.LastSyncAt == nil {
		t.Fatalf("reloaded.LastSyncAt = nil, want 这次失败的尝试也要落库(切片 37 §7)")
	}
	if !reloaded.LastSyncFailed {
		t.Fatalf("reloaded.LastSyncFailed = false, want true(列表页“上次失败”标签置位)")
	}

	var count int
	if err := testDB(t).QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+env.svc.BaselineTable+"` WHERE target_id = ?", target.ID[:]).Scan(&count); err != nil {
		t.Fatalf("count baseline rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("baseline row count = %d, want 0 after failed connection attempt", count)
	}
}

// baselineRowCount 是 Preview 系列测试反复要用到的小工具:确认 Preview
// 没有落任何基线行(它是纯读操作,不写库)。
func baselineRowCount(t *testing.T, env *syncTestEnv, targetID uuid.UUID) int {
	t.Helper()
	var count int
	if err := testDB(t).QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+env.svc.BaselineTable+"` WHERE target_id = ?", targetID[:]).Scan(&count); err != nil {
		t.Fatalf("count baseline rows: %v", err)
	}
	return count
}

// TestPreviewFirstSyncMatchesRunCounts 覆盖 docs/slices/36-s3-bucket-sync.md
// §4.4 用户已确认补上的只读预览接口:首次同步场景下,Preview 算出来的
// 计数应该和随后真正执行的 Run 一致,且 Preview 本身不产生任何改动
// (不落基线、不更新 last_sync_at、不触碰本地/远端内容)。
func TestPreviewFirstSyncMatchesRunCounts(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	env.putLocalFile(t, bucket.RootFileID, "local-only.txt", []byte("local content"))
	env.putRemoteObject(t, "remote-only.txt", []byte("remote content"))
	target := env.createTarget(t, bucket.ID)

	preview, ferr := env.svc.Preview(context.Background(), env.ownerID, target.ID)
	if ferr != nil {
		t.Fatalf("Preview: %v", ferr)
	}
	if !preview.IsFirstSync {
		t.Fatalf("preview.IsFirstSync = false, want true")
	}
	if preview.Uploaded != 1 || preview.Downloaded != 1 || preview.DeletedLocal != 0 || preview.DeletedRemote != 0 {
		t.Fatalf("preview = %+v, want uploaded=1 downloaded=1 deleted*=0", preview)
	}
	if len(preview.Conflicts) != 0 {
		t.Fatalf("preview.Conflicts = %+v, want none", preview.Conflicts)
	}

	// Preview 不应该产生任何改动:remote-only.txt 不应该被拉到本地,基线
	// 表仍然是空的,target 仍然是"从未同步过"。
	if _, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "remote-only.txt"); ok {
		t.Fatalf("remote-only.txt landed locally after Preview, want no side effect")
	}
	if n := baselineRowCount(t, env, target.ID); n != 0 {
		t.Fatalf("baseline row count after Preview = %d, want 0", n)
	}
	reloaded, ferr := env.svc.getOwnedTarget(context.Background(), mustResolve(t, env.svc), env.ownerID, target.ID)
	if ferr != nil {
		t.Fatalf("getOwnedTarget: %v", ferr)
	}
	if reloaded.LastSyncAt != nil {
		t.Fatalf("reloaded.LastSyncAt = %v, want nil after Preview only", reloaded.LastSyncAt)
	}

	// 真正执行一次 Run,结果应该和 Preview 算出来的数字一致。
	result, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("Run: %v", ferr)
	}
	if result.Uploaded != preview.Uploaded || result.Downloaded != preview.Downloaded ||
		result.DeletedLocal != preview.DeletedLocal || result.DeletedRemote != preview.DeletedRemote {
		t.Fatalf("Run result = %+v, want counts matching preview %+v", result, preview)
	}
}

// TestPreviewSecondSyncMatchesRunCounts 覆盖非首次同步场景(镜像删除),
// 和 TestRunSecondSyncMirrorsDeletes 是同一个场景,只是先用 Preview 确认
// 计数、再真正执行,验证两者一致且 Preview 阶段没有提前把删除做掉。
func TestPreviewSecondSyncMatchesRunCounts(t *testing.T) {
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

	node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "local-deletes-me.txt")
	if !ok {
		t.Fatalf("local-deletes-me.txt missing before delete")
	}
	if ferr := env.local.files.Delete(context.Background(), env.ownerID, node.ID); ferr != nil {
		t.Fatalf("Delete local-deletes-me.txt: %v", ferr)
	}
	if ferr := deleteRemoteObject(context.Background(), buildClient(env.remoteServer.URL, env.accessKeyID, env.secretKey, ""), env.remoteBucket, "remote-deletes-me.txt"); ferr != nil {
		t.Fatalf("delete remote-deletes-me.txt: %v", ferr)
	}

	baselineBefore := baselineRowCount(t, env, target.ID)

	preview, ferr := env.svc.Preview(context.Background(), env.ownerID, target.ID)
	if ferr != nil {
		t.Fatalf("Preview: %v", ferr)
	}
	if preview.IsFirstSync {
		t.Fatalf("preview.IsFirstSync = true, want false on second sync")
	}
	if preview.DeletedLocal != 1 || preview.DeletedRemote != 1 || preview.Uploaded != 0 || preview.Downloaded != 0 {
		t.Fatalf("preview = %+v, want deletedLocal=1 deletedRemote=1 no transfers", preview)
	}

	// Preview 之后,remote-deletes-me.txt 应该还在本地(没被真的删掉),
	// 基线行数也不应该变化。
	if _, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "remote-deletes-me.txt"); !ok {
		t.Fatalf("remote-deletes-me.txt was removed by Preview, want no side effect")
	}
	if n := baselineRowCount(t, env, target.ID); n != baselineBefore {
		t.Fatalf("baseline row count changed by Preview: before=%d after=%d", baselineBefore, n)
	}

	result, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("second Run: %v", ferr)
	}
	if result.DeletedLocal != preview.DeletedLocal || result.DeletedRemote != preview.DeletedRemote ||
		result.Uploaded != preview.Uploaded || result.Downloaded != preview.Downloaded {
		t.Fatalf("Run result = %+v, want counts matching preview %+v", result, preview)
	}
}

// TestPreviewConflictMatchesRunConflictCopyKey 验证 Preview 对真冲突场景
// 算出来的 conflictCopyKey 和随后 Run 真正生成的冲突副本 key 完全一致
// (两者用同一个固定的测试时钟 testEpoch,conflictCopyKey 是纯函数),同时
// 确认 Preview 阶段没有真的生成这个冲突副本文件。
func TestPreviewConflictMatchesRunConflictCopyKey(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	env.putLocalFile(t, bucket.RootFileID, "shared.txt", []byte("v1"))
	env.putRemoteObject(t, "shared.txt", []byte("v1"))
	target := env.createTarget(t, bucket.ID)

	if _, ferr := env.runSync(t, target.ID); ferr != nil {
		t.Fatalf("first Run: %v", ferr)
	}
	env.local.drain(t)

	env.putLocalFile(t, bucket.RootFileID, "shared.txt", []byte("local edit"))
	env.putRemoteObject(t, "shared.txt", []byte("remote edit"))

	preview, ferr := env.svc.Preview(context.Background(), env.ownerID, target.ID)
	if ferr != nil {
		t.Fatalf("Preview: %v", ferr)
	}
	if len(preview.Conflicts) != 1 || preview.Conflicts[0].Key != "shared.txt" {
		t.Fatalf("preview.Conflicts = %+v, want one entry for shared.txt", preview.Conflicts)
	}
	predictedCopyKey := preview.Conflicts[0].ConflictCopyKey
	if predictedCopyKey == "" {
		t.Fatalf("predicted conflict copy key is empty")
	}
	if _, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, predictedCopyKey); ok {
		t.Fatalf("conflict copy %q already landed locally after Preview, want no side effect", predictedCopyKey)
	}

	result, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("second Run: %v", ferr)
	}
	if len(result.Conflicts) != 1 || result.Conflicts[0].ConflictCopyKey != predictedCopyKey {
		t.Fatalf("Run conflict copy key = %+v, want matching preview prediction %q", result.Conflicts, predictedCopyKey)
	}
}

// TestPreviewUnreachableEndpointReturnsError 覆盖比对阶段就失败的场景:
// Preview 应该直接返回 UPSTREAM_UNREACHABLE,不落任何改动(和 Run 的
// "同步未能开始"是同一个错误码分类)。
func TestPreviewUnreachableEndpointReturnsError(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")

	target, ferr := env.svc.Create(context.Background(), env.ownerID, CreateTargetInput{
		BucketID: bucket.ID, Endpoint: "http://127.0.0.1:1", RemoteBucket: "whatever",
		AccessKeyID: "AKID", SecretAccessKey: "secret",
	})
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	_, ferr = env.svc.Preview(context.Background(), env.ownerID, target.ID)
	if ferr == nil || ferr.Code != CodeUpstreamUnreachable {
		t.Fatalf("Preview(unreachable) error = %v, want %s", ferr, CodeUpstreamUnreachable)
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

// TestRunOnUnboundBucketMarksFailure:桶在 Web 端被解绑、同步目标还留着时,
// Run 在 resolveBucketRoot 就失败(BUCKET_NOT_FOUND),这条前置失败路径同样要
// 把这次尝试落库——否则定时扫描会每一轮都判定到期(见 scheduler_test.go 的
// TestScanOnceFailureRecordsAttemptAndStopsRetryingEveryScan),列表页的
// “上次失败”标签也不会置位(docs/slices/37-s3-scheduled-sync.md §3.2)。
func TestRunOnUnboundBucketMarksFailure(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	target := env.createTarget(t, bucket.ID)

	if serr := env.local.s3.DeleteBucket(context.Background(), env.ownerID, bucket.ID); serr != nil {
		t.Fatalf("DeleteBucket: %v", serr)
	}

	_, ferr := env.svc.Run(context.Background(), env.ownerID, target.ID)
	if ferr == nil || ferr.Code != CodeBucketNotFound {
		t.Fatalf("Run after unbind = %v, want %s", ferr, CodeBucketNotFound)
	}

	cfg := mustResolve(t, env.svc)
	reloaded, gerr := env.svc.getOwnedTarget(context.Background(), cfg, env.ownerID, target.ID)
	if gerr != nil {
		t.Fatalf("getOwnedTarget: %v", gerr)
	}
	if reloaded.LastSyncAt == nil {
		t.Fatalf("reloaded.LastSyncAt = nil, want 失败的这次尝试也要落库")
	}
	if !reloaded.LastSyncFailed {
		t.Fatalf("reloaded.LastSyncFailed = false, want true")
	}
}
