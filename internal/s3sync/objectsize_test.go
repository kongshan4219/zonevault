// objectsize_test.go 覆盖 docs/slices/51-sync-large-object-pull.md:从外部桶
// 拉取单个对象的大小边界。三条路径各一个用例——配置了显式上限时超限对象
// 计入 failed、没有配置上限时同一个对象正常落地、上传缓存配额放不下时失败
// 原因要点名是缓存配额而不是笼统的"空间不足"。
package s3sync

import (
	"context"
	"strings"
	"testing"
)

// oversizedContent 是三个用例共用的"大对象":内容本身只有几百字节,大小
// 边界靠把配置上限/缓存配额调到比它还小来制造——真的搬几 GiB 字节对单元
// 测试没有额外覆盖价值,拉取路径本来就是流式的,对大小不敏感。
func oversizedContent() []byte {
	return []byte(strings.Repeat("大对象内容", 64))
}

func TestRunDownloadRejectsObjectOverConfiguredLimit(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	env.svc.MaxObjectBytes = 16
	bucket := env.newLocalBucket(t, "backup-nas")
	env.putRemoteObject(t, "big.bin", oversizedContent())
	target := env.createTarget(t, bucket.ID)

	result, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("Run: %v", ferr)
	}
	if result.Downloaded != 0 {
		t.Fatalf("result.Downloaded = %d, want 0", result.Downloaded)
	}
	if len(result.Failed) != 1 || result.Failed[0].Key != "big.bin" {
		t.Fatalf("result.Failed = %+v, want the single oversized key", result.Failed)
	}
	if !strings.Contains(result.Failed[0].Reason, "超出配置的同步上限") {
		t.Errorf("result.Failed[0].Reason = %q, want it to name the configured limit", result.Failed[0].Reason)
	}

	env.local.drain(t)
	if node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "big.bin"); ok {
		t.Fatalf("local big.bin = %+v, want nothing landed after a rejected download", node)
	}
}

func TestRunDownloadsOversizedObjectWhenNoLimitConfigured(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	// MaxObjectBytes 保持零值:不设独立上限,能不能拉只看上传缓存配额,
	// 而 newStack 给的配额(1 GiB)远大于这个对象。
	bucket := env.newLocalBucket(t, "backup-nas")
	content := oversizedContent()
	env.putRemoteObject(t, "big.bin", content)
	target := env.createTarget(t, bucket.ID)

	result, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("Run: %v", ferr)
	}
	if result.Downloaded != 1 || len(result.Failed) != 0 {
		t.Fatalf("result = %+v, want downloaded=1 and no failures", result)
	}

	env.local.drain(t)
	node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "big.bin")
	if !ok || node.Type != "file" {
		t.Fatalf("local big.bin not landed: ok=%v node=%+v", ok, node)
	}
	if node.SizeBytes != int64(len(content)) {
		t.Errorf("local big.bin size = %d, want %d", node.SizeBytes, len(content))
	}
}

func TestRunDownloadFailureNamesCacheQuota(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	env.putRemoteObject(t, "big.bin", oversizedContent())
	target := env.createTarget(t, bucket.ID)
	// 远端对象已经就位之后再调小本地缓存配额:预置数据自己也要走
	// StageFile/Reserve,不能被这个配额挡住。
	env.local.uploadCache.MaxBytes = 8

	result, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("Run: %v", ferr)
	}
	if len(result.Failed) != 1 || result.Failed[0].Key != "big.bin" {
		t.Fatalf("result.Failed = %+v, want the single key that does not fit the cache", result.Failed)
	}
	reason := result.Failed[0].Reason
	if !strings.Contains(reason, "放不进上传缓存") || !strings.Contains(reason, "共 8 B") {
		t.Errorf("result.Failed[0].Reason = %q, want it to name the cache quota and its size", reason)
	}
}

// TestRunDownloadsEmptyObject 是切片 51 把 StageFile 的 limit 从"全局上限"
// 改成"本次声明大小"之后新出现的边界:空对象的声明大小是 0,limit 也就是 0。
// 本包此前没有任何空对象同步用例,这里补上——远端出现 0 字节对象(不少工具
// 会用它占位目录)不能因为这次改动变成同步失败。
//
// 预置这个对象绕开了 putRemoteObject(走真实 S3 PutObject):假外部端点就是
// ZoneVault 自己的 internal/s3api,而它现在会拒收 0 字节 PutObject
// (declaredObjectSize 把 Content-Length: 0 当成"没带这个头",返回 400
// InvalidArgument)。那是切片 26 遗留的独立缺陷,不是本切片引入的,也不影响
// 这里要验证的拉取路径——真实外部 S3/MinIO 存得下空对象,所以这里直接把
// 空文件写进远端那套技术栈的文件树,再让同步去拉。
func TestRunDownloadsEmptyObject(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	env.putRemoteFileDirect(t, "placeholder", []byte{})
	target := env.createTarget(t, bucket.ID)

	result, ferr := env.runSync(t, target.ID)
	if ferr != nil {
		t.Fatalf("Run: %v", ferr)
	}
	if result.Downloaded != 1 || len(result.Failed) != 0 {
		t.Fatalf("result = %+v, want downloaded=1 and no failures", result)
	}

	env.local.drain(t)
	node, ok := env.local.files.FindChild(context.Background(), env.ownerID, &bucket.RootFileID, "placeholder")
	if !ok || node.Type != "file" {
		t.Fatalf("local placeholder not landed: ok=%v node=%+v", ok, node)
	}
	if node.SizeBytes != 0 {
		t.Errorf("local placeholder size = %d, want 0", node.SizeBytes)
	}
}
