package s3

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"zonevault/internal/database"
)

// docs/slices/50-bucket-unbind-sync-cascade.md §4/§5:两条删桶入口都在同一个
// 事务里调用 OnDeleteBucket,钩子失败整体回滚。这组测试只验证 internal/s3 这
// 一侧的契约(钩子何时被调、拿到的 tx 里桶已经删了、失败会回滚);钩子接上
// internal/s3sync 之后真的删掉同步目标,由 internal/s3sync 的测试覆盖。

// hookRecorder 记录 OnDeleteBucket 的调用,并在钩子里用传进来的 tx 查一次
// 这个桶还在不在——在同一个事务里,删除应该已经可见。
type hookRecorder struct {
	calls        []uuid.UUID
	rowsSeenInTx int
	returnErr    error
	bucketsTable string
}

func (h *hookRecorder) hook(ctx context.Context, tx *database.Tx, bucketID uuid.UUID) error {
	h.calls = append(h.calls, bucketID)
	if err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM `%s` WHERE id = ?", h.bucketsTable), bucketID[:]).Scan(&h.rowsSeenInTx); err != nil {
		return err
	}
	return h.returnErr
}

func newHookRecorder(t *testing.T, s *Service) *hookRecorder {
	t.Helper()
	cfg, err := s.resolve()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	h := &hookRecorder{bucketsTable: cfg.bucketsTable, rowsSeenInTx: -1}
	s.OnDeleteBucket = h.hook
	return h
}

func TestDeleteBucketCallsOnDeleteBucketInsideTheSameTransaction(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "备份")
	b, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	h := newHookRecorder(t, s)

	if serr := s.DeleteBucket(context.Background(), owner1, b.ID); serr != nil {
		t.Fatalf("DeleteBucket: %v", serr)
	}
	if len(h.calls) != 1 || h.calls[0] != b.ID {
		t.Fatalf("hook calls = %v, want exactly [%s]", h.calls, b.ID)
	}
	if h.rowsSeenInTx != 0 {
		t.Fatalf("bucket rows seen inside hook tx = %d, want 0 (hook must run after the delete, in the same tx)", h.rowsSeenInTx)
	}
}

func TestDeleteBucketRollsBackWhenOnDeleteBucketFails(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "备份")
	b, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	h := newHookRecorder(t, s)
	h.returnErr = errors.New("simulated dependent-delete failure")

	serr := s.DeleteBucket(context.Background(), owner1, b.ID)
	if serr == nil || serr.Code != CodeInternal {
		t.Fatalf("DeleteBucket = %v, want CodeInternal", serr)
	}
	items, lerr := s.ListBuckets(context.Background(), owner1)
	if lerr != nil {
		t.Fatalf("ListBuckets: %v", lerr)
	}
	if len(items) != 1 || items[0].ID != b.ID {
		t.Fatalf("items = %+v, want the bucket to survive a failed cascade (rolled back)", items)
	}
}

func TestDeleteBucketNotFoundDoesNotCallOnDeleteBucket(t *testing.T) {
	s := newTestService(t, testEpoch)
	h := newHookRecorder(t, s)

	if serr := s.DeleteBucket(context.Background(), uuid.New(), uuid.New()); serr == nil || serr.Code != CodeNotFound {
		t.Fatalf("DeleteBucket(missing) = %v, want CodeNotFound", serr)
	}
	if len(h.calls) != 0 {
		t.Fatalf("hook calls = %v, want none when nothing was deleted", h.calls)
	}
}

func TestDeleteBucketRequireEmptyCallsOnDeleteBucket(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "归档")
	b, err := s.CreateBucket(context.Background(), owner1, "media-archive", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	h := newHookRecorder(t, s)

	if serr := s.DeleteBucketRequireEmpty(context.Background(), owner1, b.ID); serr != nil {
		t.Fatalf("DeleteBucketRequireEmpty: %v", serr)
	}
	if len(h.calls) != 1 || h.calls[0] != b.ID || h.rowsSeenInTx != 0 {
		t.Fatalf("hook calls = %v, rowsSeenInTx = %d, want one call after the delete in the same tx", h.calls, h.rowsSeenInTx)
	}
}

func TestDeleteBucketRequireEmptyNonEmptyDoesNotCallOnDeleteBucket(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "备份")
	mustFile(t, s.Files, owner1, &folder.ID, "a.txt", 10)
	b, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	h := newHookRecorder(t, s)

	if serr := s.DeleteBucketRequireEmpty(context.Background(), owner1, b.ID); serr == nil || serr.Code != CodeBucketNotEmpty {
		t.Fatalf("DeleteBucketRequireEmpty = %v, want CodeBucketNotEmpty", serr)
	}
	if len(h.calls) != 0 {
		t.Fatalf("hook calls = %v, want none when the bucket is kept", h.calls)
	}
}

func TestBucketIDsReturnsAllBuckets(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1, owner2 := uuid.New(), uuid.New()
	f1 := mustFolder(t, s.Files, owner1, nil, "备份")
	f2 := mustFolder(t, s.Files, owner2, nil, "归档")
	b1, err := s.CreateBucket(context.Background(), owner1, "backup-nas", f1.ID)
	if err != nil {
		t.Fatalf("CreateBucket(1): %v", err)
	}
	b2, err := s.CreateBucket(context.Background(), owner2, "media-archive", f2.ID)
	if err != nil {
		t.Fatalf("CreateBucket(2): %v", err)
	}
	ids, ierr := s.BucketIDs(context.Background())
	if ierr != nil {
		t.Fatalf("BucketIDs: %v", ierr)
	}
	if _, ok := ids[b1.ID]; !ok {
		t.Errorf("ids %v missing b1", ids)
	}
	if _, ok := ids[b2.ID]; !ok {
		t.Errorf("ids %v missing b2", ids)
	}
	if len(ids) != 2 {
		t.Errorf("len(ids) = %d, want 2", len(ids))
	}
}
