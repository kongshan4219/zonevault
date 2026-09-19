// scheduler_test.go 覆盖 docs/slices/37-s3-scheduled-sync.md §1.4/§5.3 的
// 后台定时同步协程:isDue 的纯函数分支单独测,scanOnce 的集成行为(触发/
// 跳过关闭目标/跳过已在跑的目标/失败推送消息)复用 newSyncTestEnv 这套
// "真实 aws-sdk-go-v2 客户端打真实 s3api 服务端"的 fixture。
package s3sync

import (
	"context"
	"testing"
	"time"

	"zonevault/internal/messages"
)

func TestIsDue(t *testing.T) {
	now := testEpoch

	cases := []struct {
		name     string
		lastSync *time.Time
		interval int
		want     bool
	}{
		{"never synced", nil, 120, true},
		{"well within interval", timePtr(now.Add(-10 * time.Minute)), 120, false},
		{"past interval", timePtr(now.Add(-121 * time.Minute)), 120, true},
		{"exactly at boundary", timePtr(now.Add(-120 * time.Minute)), 120, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := Target{LastSyncAt: tc.lastSync, ScheduleIntervalMinutes: tc.interval}
			if got := isDue(target, now); got != tc.want {
				t.Fatalf("isDue(%+v, %v) = %v, want %v", target, now, got, tc.want)
			}
		})
	}
}

func timePtr(t time.Time) *time.Time { return &t }

// TestScanOnceTriggersDueScheduledTarget:从未同步过的目标一旦开启定时同步
// 就立刻到期(§3.2),scanOnce 应该实际执行一次 Run。
func TestScanOnceTriggersDueScheduledTarget(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	env.putLocalFile(t, bucket.RootFileID, "a.txt", []byte("a"))

	target, ferr := env.svc.Create(context.Background(), env.ownerID, CreateTargetInput{
		BucketID: bucket.ID, Endpoint: env.remoteServer.URL, RemoteBucket: env.remoteBucket,
		ScheduleEnabled: true, ScheduleIntervalMinutes: 30,
		AccessKeyID: env.accessKeyID, SecretAccessKey: env.secretKey,
	})
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	cfg := mustResolve(t, env.svc)
	env.svc.scanOnce(context.Background())
	env.remote.drain(t)

	reloaded, ferr := env.svc.getOwnedTarget(context.Background(), cfg, env.ownerID, target.ID)
	if ferr != nil {
		t.Fatalf("getOwnedTarget: %v", ferr)
	}
	if reloaded.LastSyncAt == nil {
		t.Fatalf("reloaded.LastSyncAt = nil, want scanOnce to have executed a Run")
	}

	content, ok := env.getRemoteObject(t, "a.txt")
	if !ok || string(content) != "a" {
		t.Fatalf("remote object a.txt = (%q, %v), want (\"a\", true) after scheduled Run uploaded it", content, ok)
	}
}

// TestScanOnceSkipsDisabledTarget:schedule_enabled=0 的目标(默认状态)不
// 应该被 scanOnce 碰到,即使它从未同步过。
func TestScanOnceSkipsDisabledTarget(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	target := env.createTarget(t, bucket.ID) // 默认 ScheduleEnabled=false

	env.svc.scanOnce(context.Background())

	cfg := mustResolve(t, env.svc)
	reloaded, ferr := env.svc.getOwnedTarget(context.Background(), cfg, env.ownerID, target.ID)
	if ferr != nil {
		t.Fatalf("getOwnedTarget: %v", ferr)
	}
	if reloaded.LastSyncAt != nil {
		t.Fatalf("reloaded.LastSyncAt = %v, want nil (未开启定时同步的目标不该被扫描触发)", reloaded.LastSyncAt)
	}
}

// TestScanOnceSkipsAlreadyRunningTarget:到期但已经在跑(手动或上一轮定时)
// 的目标,scanOnce 应该安静跳过,不重试、不报错。
func TestScanOnceSkipsAlreadyRunningTarget(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	target, ferr := env.svc.Create(context.Background(), env.ownerID, CreateTargetInput{
		BucketID: bucket.ID, Endpoint: env.remoteServer.URL, RemoteBucket: env.remoteBucket,
		ScheduleEnabled: true, ScheduleIntervalMinutes: 30,
		AccessKeyID: env.accessKeyID, SecretAccessKey: env.secretKey,
	})
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	if !env.svc.tryAcquire(target.ID) {
		t.Fatalf("tryAcquire: want true on first call")
	}
	defer env.svc.releaseRunning(target.ID)

	env.svc.scanOnce(context.Background())

	cfg := mustResolve(t, env.svc)
	reloaded, ferr := env.svc.getOwnedTarget(context.Background(), cfg, env.ownerID, target.ID)
	if ferr != nil {
		t.Fatalf("getOwnedTarget: %v", ferr)
	}
	if reloaded.LastSyncAt != nil {
		t.Fatalf("reloaded.LastSyncAt = %v, want nil (已经在跑的目标应该被跳过,不是排队重试)", reloaded.LastSyncAt)
	}
}

// TestScanOnceNotifiesOnFailure:连接失败的定时同步应该推一条 sync_failure
// 消息(§4.3/§5.3),detail 是"本地桶名 ↔ 外部桶名"。
func TestScanOnceNotifiesOnFailure(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	_, ferr := env.svc.Create(context.Background(), env.ownerID, CreateTargetInput{
		BucketID: bucket.ID, Endpoint: "http://127.0.0.1:1", RemoteBucket: "whatever",
		ScheduleEnabled: true, ScheduleIntervalMinutes: 30,
		AccessKeyID: "AKID", SecretAccessKey: "secret",
	})
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	env.svc.scanOnce(context.Background())

	items, _, err := env.messages.List(context.Background(), env.ownerID)
	if err != nil {
		t.Fatalf("messages.List: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("len(items) = %d, want 1 sync_failure message", len(items))
	}
	if items[0].Kind != messages.KindSyncFailure {
		t.Fatalf("items[0].Kind = %q, want %q", items[0].Kind, messages.KindSyncFailure)
	}
	if items[0].Detail != "backup-nas ↔ whatever" {
		t.Fatalf("items[0].Detail = %q, want %q", items[0].Detail, "backup-nas ↔ whatever")
	}
}

// TestScanOnceFailureRecordsAttemptAndStopsRetryingEveryScan 是
// docs/slices/37-s3-scheduled-sync.md §3.2 的回归测试:"不会对一个持续失败的
// 目标(比如密钥已经过期)无限高频重试、反复打外部端点或本地资源"。前置失败
// (端点不可达、密钥失效、桶已解绑)走不到 commitRun,如果失败路径不落库,
// last_sync_at 就永远是 NULL,isDue 每一轮 60 秒扫描都判定到期,于是每 60 秒
// 重试一次、推一条消息。这里用同一把固定时钟连扫两轮:第二轮必须因为"还没到
// 下一个 interval"被跳过。
func TestScanOnceFailureRecordsAttemptAndStopsRetryingEveryScan(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "backup-nas")
	target, ferr := env.svc.Create(context.Background(), env.ownerID, CreateTargetInput{
		BucketID: bucket.ID, Endpoint: "http://127.0.0.1:1", RemoteBucket: "whatever",
		ScheduleEnabled: true, ScheduleIntervalMinutes: 30,
		AccessKeyID: "AKID", SecretAccessKey: "secret",
	})
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	env.svc.scanOnce(context.Background())
	env.svc.scanOnce(context.Background())

	items, _, err := env.messages.List(context.Background(), env.ownerID)
	if err != nil {
		t.Fatalf("messages.List: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("len(items) = %d, want 1 (第二轮扫描时距上次尝试还不到 interval,不该重试)", len(items))
	}

	cfg := mustResolve(t, env.svc)
	reloaded, ferr := env.svc.getOwnedTarget(context.Background(), cfg, env.ownerID, target.ID)
	if ferr != nil {
		t.Fatalf("getOwnedTarget: %v", ferr)
	}
	if reloaded.LastSyncAt == nil {
		t.Fatalf("reloaded.LastSyncAt = nil, want 失败的这次尝试也要落库,否则 isDue 每轮都判定到期")
	}
	if !reloaded.LastSyncFailed {
		t.Fatalf("reloaded.LastSyncFailed = false, want true(§3.2:失败时列表页“上次失败”标签置位)")
	}
}
