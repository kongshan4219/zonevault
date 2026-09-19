// cascade_test.go 覆盖 docs/slices/50-bucket-unbind-sync-cascade.md §5:删除桶
// 时经 s3.Service.OnDeleteBucket 在同一个事务里连带删除同步目标和基线
// (DeleteForBucketTx),以及启动时清理孤儿同步目标和悬空基线行(PurgeOrphans)。
// 钩子由各测试自己接上,和 cmd/zonevaultd 的组装方式一致。
package s3sync

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"zonevault/internal/idgen"
)

// insertBaselineRow 直接写一行基线,不走一次真实同步——这里只关心基线行会不会
// 被连带删除/清理,不关心内容。
func insertBaselineRow(t *testing.T, env *syncTestEnv, targetID uuid.UUID, key string) {
	t.Helper()
	id := idgen.New()
	if _, err := testDB(t).ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%s` (id, target_id, object_key, local_md5, remote_etag, updated_at) VALUES (?, ?, ?, NULL, NULL, ?)",
		env.svc.BaselineTable), id[:], targetID[:], key, env.now); err != nil {
		t.Fatalf("insert baseline row: %v", err)
	}
}

func targetExists(t *testing.T, env *syncTestEnv, targetID uuid.UUID) bool {
	t.Helper()
	var n int
	if err := testDB(t).QueryRowContext(testCtx(t), fmt.Sprintf(
		"SELECT COUNT(*) FROM `%s` WHERE id = ?", env.svc.TargetsTable), targetID[:]).Scan(&n); err != nil {
		t.Fatalf("count target: %v", err)
	}
	return n == 1
}

func TestDeleteBucketCascadesToItsSyncTargetOnly(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	env.local.s3.OnDeleteBucket = env.svc.DeleteForBucketTx

	doomed := env.newLocalBucket(t, "backup-nas")
	doomedTarget := env.createTarget(t, doomed.ID)
	insertBaselineRow(t, env, doomedTarget.ID, "a.txt")
	insertBaselineRow(t, env, doomedTarget.ID, "b.txt")

	kept := env.newLocalBucket(t, "docs-sync")
	keptTarget := env.createTarget(t, kept.ID)
	insertBaselineRow(t, env, keptTarget.ID, "c.txt")

	if serr := env.local.s3.DeleteBucket(context.Background(), env.ownerID, doomed.ID); serr != nil {
		t.Fatalf("DeleteBucket: %v", serr)
	}

	if targetExists(t, env, doomedTarget.ID) {
		t.Fatalf("sync target of the deleted bucket still exists, want it deleted with the bucket")
	}
	if n := baselineRowCount(t, env, doomedTarget.ID); n != 0 {
		t.Fatalf("baseline rows of the deleted target = %d, want 0", n)
	}
	if !targetExists(t, env, keptTarget.ID) {
		t.Fatalf("sync target of another bucket was deleted, want it untouched")
	}
	if n := baselineRowCount(t, env, keptTarget.ID); n != 1 {
		t.Fatalf("baseline rows of the kept target = %d, want 1", n)
	}
}

// 原生 S3 DeleteBucket(DeleteBucketRequireEmpty)走同一个钩子。
func TestDeleteBucketRequireEmptyCascadesToSyncTarget(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	env.local.s3.OnDeleteBucket = env.svc.DeleteForBucketTx

	bucket := env.newLocalBucket(t, "media-archive")
	target := env.createTarget(t, bucket.ID)
	insertBaselineRow(t, env, target.ID, "gone.txt")

	if serr := env.local.s3.DeleteBucketRequireEmpty(context.Background(), env.ownerID, bucket.ID); serr != nil {
		t.Fatalf("DeleteBucketRequireEmpty: %v", serr)
	}
	if targetExists(t, env, target.ID) {
		t.Fatalf("sync target still exists after native DeleteBucket, want it deleted")
	}
	if n := baselineRowCount(t, env, target.ID); n != 0 {
		t.Fatalf("baseline rows = %d, want 0", n)
	}
}

// 没配同步目标的桶:DeleteForBucketTx 查不到目标就什么也不做,删桶照常成功。
func TestDeleteBucketWithoutSyncTargetStillSucceeds(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	env.local.s3.OnDeleteBucket = env.svc.DeleteForBucketTx

	bucket := env.newLocalBucket(t, "no-sync")
	if serr := env.local.s3.DeleteBucket(context.Background(), env.ownerID, bucket.ID); serr != nil {
		t.Fatalf("DeleteBucket: %v", serr)
	}
	buckets, lerr := env.local.s3.ListBuckets(context.Background(), env.ownerID)
	if lerr != nil {
		t.Fatalf("ListBuckets: %v", lerr)
	}
	if len(buckets) != 0 {
		t.Fatalf("buckets = %+v, want empty", buckets)
	}
}

// 切片 50 之前解绑桶不会连带删除同步目标:这里不接钩子直接删桶来造出这种
// 孤儿,再造一行指向不存在目标的悬空基线,PurgeOrphans 应该只清掉这两类。
func TestPurgeOrphansRemovesOrphanedTargetsAndDanglingBaseline(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)

	live := env.newLocalBucket(t, "docs-sync")
	liveTarget := env.createTarget(t, live.ID)
	insertBaselineRow(t, env, liveTarget.ID, "keep.txt")

	unbound := env.newLocalBucket(t, "backup-nas")
	orphanTarget := env.createTarget(t, unbound.ID)
	insertBaselineRow(t, env, orphanTarget.ID, "orphan.txt")
	if serr := env.local.s3.DeleteBucket(context.Background(), env.ownerID, unbound.ID); serr != nil {
		t.Fatalf("DeleteBucket (no hook): %v", serr)
	}

	danglingTargetID := uuid.New()
	insertBaselineRow(t, env, danglingTargetID, "dangling.txt")

	removed, err := env.svc.PurgeOrphans(context.Background())
	if err != nil {
		t.Fatalf("PurgeOrphans: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1 orphaned target", removed)
	}
	if targetExists(t, env, orphanTarget.ID) {
		t.Fatalf("orphaned target still exists")
	}
	if n := baselineRowCount(t, env, orphanTarget.ID); n != 0 {
		t.Fatalf("baseline rows of the orphaned target = %d, want 0", n)
	}
	if n := baselineRowCount(t, env, danglingTargetID); n != 0 {
		t.Fatalf("dangling baseline rows = %d, want 0", n)
	}
	if !targetExists(t, env, liveTarget.ID) {
		t.Fatalf("live target was removed, want it untouched")
	}
	if n := baselineRowCount(t, env, liveTarget.ID); n != 1 {
		t.Fatalf("baseline rows of the live target = %d, want 1", n)
	}
}

func TestPurgeOrphansWithNothingToCleanIsANoOp(t *testing.T) {
	env := newSyncTestEnv(t, testEpoch)
	bucket := env.newLocalBucket(t, "docs-sync")
	target := env.createTarget(t, bucket.ID)

	removed, err := env.svc.PurgeOrphans(context.Background())
	if err != nil {
		t.Fatalf("PurgeOrphans: %v", err)
	}
	if removed != 0 {
		t.Fatalf("removed = %d, want 0", removed)
	}
	if !targetExists(t, env, target.ID) {
		t.Fatalf("target was removed by a no-op purge")
	}
}
