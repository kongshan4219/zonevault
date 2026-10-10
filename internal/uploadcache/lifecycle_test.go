package uploadcache

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"os"
	"strings"
	"testing"
	"time"
)

func stageOwned(t *testing.T, s *Service, body string) *Upload {
	t.Helper()
	u, ok := s.BeginUpload(uint64(len(body)))
	if !ok {
		t.Fatal("reserve")
	}
	t.Cleanup(u.Close)
	if _, _, _, err := u.Stage(strings.NewReader(body), uint64(len(body))); err != nil {
		t.Fatal(err)
	}
	return u
}
func onlyTaskID(t *testing.T, s *Service) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := s.DB.QueryRowContext(testCtx(t), "SELECT id FROM "+s.TasksTable+" LIMIT 1").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
func assertBudget(t *testing.T, s *Service, want uint64) {
	t.Helper()
	if got := s.Remaining(); got != want {
		t.Fatalf("remaining=%d want=%d", got, want)
	}
}

func TestLifecycleCommitAndCleanupAreAtomic(t *testing.T) {
	s := newFixture(t, 100)
	user := uuid.New()
	task := Task{UserID: user, SHA256: strings.Repeat("a", 64), SizeBytes: 6, Path: "/old"}
	if err := stageOwned(t, s, "shared").Commit(testCtx(t), task); err != nil {
		t.Fatal(err)
	}
	oldID := onlyTaskID(t, s)
	u := stageOwned(t, s, "shared")
	task.Path = "/new"
	tx, err := s.DB.BeginTx(testCtx(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	commitDone := make(chan error, 1)
	go func() { commitDone <- u.Commit(context.Background(), task) }()
	// 写连接由 fixture 事务占住；确认 Commit 已进入所有权锁后再启动旧引用清理。
	deadline := time.After(2 * time.Second)
	for s.filesMu.TryLock() {
		s.filesMu.Unlock()
		select {
		case <-deadline:
			t.Fatal("Commit did not acquire ownership lock")
		case <-time.After(time.Millisecond):
		}
	}
	cleanupDone := make(chan error, 1)
	go func() { cleanupDone <- s.FinishTask(context.Background(), oldID, task) }()
	select {
	case err := <-cleanupDone:
		t.Fatalf("cleanup crossed pending enqueue: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-commitDone; err != nil {
		t.Fatal(err)
	}
	if err := <-cleanupDone; err != nil {
		t.Fatal(err)
	}
	if !s.Exists(task.SHA256, user) {
		t.Fatal("accepted upload lost backing file")
	}
	assertBudget(t, s, 94)
	id := onlyTaskID(t, s)
	if id == oldID {
		t.Fatal("old task retained")
	}
	if err := s.FinishTask(testCtx(t), id, task); err != nil {
		t.Fatal(err)
	}
	assertBudget(t, s, 100)
}

func TestLifecycleRollbackAndCleanupRetry(t *testing.T) {
	for _, mode := range []string{"unlink_failure", "query_failure", "shared_reference", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			s := newFixture(t, 100)
			task := Task{UserID: uuid.New(), SHA256: strings.Repeat("b", 64), SizeBytes: 6, Path: "/one"}
			if mode == "shared_reference" {
				if err := stageOwned(t, s, "shared").Commit(testCtx(t), task); err != nil {
					t.Fatal(err)
				}
			}
			u := stageOwned(t, s, "shared")
			if _, err := s.DB.ExecContext(testCtx(t), "CREATE TRIGGER reject_lifecycle BEFORE INSERT ON "+s.TasksTable+" BEGIN SELECT RAISE(FAIL,'synthetic'); END"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.DB.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS reject_lifecycle") })
			release, ok := s.Reserve(10)
			if !ok {
				t.Fatal("reserve")
			}
			defer release(0)
			ctx := testCtx(t)
			if mode == "canceled" {
				c, cancel := context.WithCancel(ctx)
				cancel()
				ctx = c
			}
			if mode == "unlink_failure" {
				if err := os.Chmod(s.Dir, 0500); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(s.Dir, 0700)
			}
			originalTable := s.TasksTable
			if mode == "query_failure" {
				s.TasksTable = "missing_lifecycle_table"
			}
			err := u.Commit(ctx, task)
			if err == nil {
				t.Fatal("enqueue should fail")
			}
			u.Close()
			u.Close()
			if mode == "unlink_failure" || mode == "query_failure" || mode == "shared_reference" {
				assertBudget(t, s, 84)
			} else {
				assertBudget(t, s, 90)
			}
			s.TasksTable = originalTable
			if err := os.Chmod(s.Dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := s.RetryCleanup(testCtx(t)); err != nil {
				t.Fatal(err)
			}
			if err := s.RetryCleanup(testCtx(t)); err != nil {
				t.Fatal(err)
			}
			if mode == "shared_reference" {
				if !s.Exists(task.SHA256, task.UserID) {
					t.Fatal("removed old owner")
				}
				assertBudget(t, s, 84)
			} else {
				assertBudget(t, s, 90)
			}
		})
	}
}

func TestLifecycleDeleteTaskFailureAndDuplicateCleanup(t *testing.T) {
	s := newFixture(t, 100)
	task := Task{UserID: uuid.New(), SHA256: strings.Repeat("c", 64), SizeBytes: 6, Path: "/one"}
	if err := stageOwned(t, s, "shared").Commit(testCtx(t), task); err != nil {
		t.Fatal(err)
	}
	id := onlyTaskID(t, s)
	release, ok := s.Reserve(10)
	if !ok {
		t.Fatal("reserve")
	}
	defer release(0)
	if _, err := s.DB.ExecContext(testCtx(t), "CREATE TRIGGER reject_delete BEFORE DELETE ON "+s.TasksTable+" BEGIN SELECT RAISE(FAIL,'synthetic'); END"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS reject_delete") })
	if err := s.FinishTask(testCtx(t), id, task); err == nil {
		t.Fatal("expected delete failure")
	}
	assertBudget(t, s, 90)
	if _, err := s.DB.ExecContext(testCtx(t), "DROP TRIGGER reject_delete"); err != nil {
		t.Fatal(err)
	}
	if err := s.RetryCleanup(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	// 已删除的任务不能回头释放新请求的同哈希暂存所有权。
	if err := stageOwned(t, s, "shared").Commit(testCtx(t), task); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTask(testCtx(t), id, task); err != nil {
		t.Fatal(err)
	}
	assertBudget(t, s, 84)
	if !s.Exists(task.SHA256, task.UserID) {
		t.Fatal("duplicate cleanup deleted new file")
	}
}

func TestLifecycleFastCommitRechecksExistence(t *testing.T) {
	s := newFixture(t, 100)
	task := Task{UserID: uuid.New(), SHA256: strings.Repeat("d", 64), SizeBytes: 6, Path: "/one"}
	if err := stageOwned(t, s, "shared").Commit(testCtx(t), task); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTask(testCtx(t), onlyTaskID(t, s), task); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueCached(testCtx(t), task); !errors.Is(err, ErrCacheMiss) {
		t.Fatal(err)
	}
	count, _, err := s.QueueStats(testCtx(t))
	if err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

// failureDuringStage 在已写入部分字节后拒绝目录删除并中止输入。
type failureDuringStage struct {
	dir  string
	read bool
}

func (r *failureDuringStage) Read(p []byte) (int, error) {
	if r.read {
		if err := os.Chmod(r.dir, 0500); err != nil {
			return 0, err
		}
		return 0, context.Canceled
	}
	r.read = true
	return copy(p, "abc"), nil
}
func TestLifecyclePartialStageFailureIsAccountedAndRetryable(t *testing.T) {
	s := newFixture(t, 100)
	if err := os.MkdirAll(s.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	u, ok := s.BeginUpload(6)
	if !ok {
		t.Fatal("reserve")
	}
	defer u.Close()
	defer os.Chmod(s.Dir, 0700)
	if _, _, _, err := u.Stage(&failureDuringStage{dir: s.Dir}, 6); err == nil {
		t.Fatal("expected stage failure")
	}
	u.Close()
	u.Close()
	assertBudget(t, s, 97)
	if len(s.cleanupFiles) != 1 {
		t.Fatal("missing cleanup owner")
	}
	if err := os.Chmod(s.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.RetryCleanup(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	assertBudget(t, s, 100)
}

func TestLifecycleRenamedRollbackCanBeAdopted(t *testing.T) {
	s := newFixture(t, 100)
	task := Task{UserID: uuid.New(), SHA256: strings.Repeat("e", 64), SizeBytes: 6, Path: "/one"}
	u := stageOwned(t, s, "shared")
	if _, err := s.DB.ExecContext(testCtx(t), "CREATE TRIGGER reject_renamed BEFORE INSERT ON "+s.TasksTable+" BEGIN SELECT RAISE(FAIL,'synthetic'); END"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS reject_renamed") })
	tx, err := s.DB.BeginTx(testCtx(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	done := make(chan error, 1)
	go func() { done <- u.Commit(context.Background(), task) }()
	deadline := time.After(2 * time.Second)
	for !s.Exists(task.SHA256, task.UserID) {
		select {
		case <-deadline:
			t.Fatal("rename did not happen")
		case <-time.After(time.Millisecond):
		}
	}
	// rename 已成功，而 INSERT 仍等写连接：此时使回滚删除失败。
	if err := os.Chmod(s.Dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(s.Dir, 0700)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("enqueue should fail")
	}
	u.Close()
	assertBudget(t, s, 94)
	if len(s.cleanupFiles) != 1 {
		t.Fatal("missing renamed cleanup owner")
	}
	if err := os.Chmod(s.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(testCtx(t), "DROP TRIGGER reject_renamed"); err != nil {
		t.Fatal(err)
	}
	// 在后台清理前，新上传可接管同一物理缓存及原计费，不能释放后又多计一次。
	if err := stageOwned(t, s, "shared").Commit(testCtx(t), task); err != nil {
		t.Fatal(err)
	}
	assertBudget(t, s, 94)
	if len(s.cleanupFiles) != 0 {
		t.Fatal("cleanup owner not transferred")
	}
	if err := s.RetryCleanup(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	if !s.Exists(task.SHA256, task.UserID) {
		t.Fatal("adopted file removed")
	}
	if err := s.FinishTask(testCtx(t), onlyTaskID(t, s), task); err != nil {
		t.Fatal(err)
	}
	assertBudget(t, s, 100)
}

func TestLifecycleRestartRecoversPendingCleanup(t *testing.T) {
	s := newFixture(t, 100)
	u := stageOwned(t, s, "shared")
	if err := os.Chmod(s.Dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(s.Dir, 0700)
	u.Close()
	assertBudget(t, s, 94)
	fresh := &Service{DB: s.DB, TasksTable: s.TasksTable, Dir: s.Dir, MaxBytes: 100}
	if err := fresh.Reconcile(testCtx(t)); err == nil {
		t.Fatal("startup must fail closed while orphan removal fails")
	}
	if err := os.Chmod(s.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := fresh.Reconcile(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	assertBudget(t, fresh, 100)
	entries, err := os.ReadDir(s.Dir)
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestLifecycleInsertErrorWithCommittedReferenceKeepsSource(t *testing.T) {
	s := newFixture(t, 100)
	task := Task{UserID: uuid.New(), SHA256: strings.Repeat("f", 64), SizeBytes: 6, Path: "/one"}
	// SQLite AFTER 触发器的 FAIL 保留已插入行，却让语句返回错误，模拟提交结果未知。
	if _, err := s.DB.ExecContext(testCtx(t), "CREATE TRIGGER uncertain_insert AFTER INSERT ON "+s.TasksTable+" BEGIN SELECT RAISE(FAIL,'synthetic uncertain result'); END"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS uncertain_insert") })
	u := stageOwned(t, s, "shared")
	if err := u.Commit(testCtx(t), task); err == nil {
		t.Fatal("expected uncertain insert result")
	}
	u.Close()
	count, _, err := s.QueueStats(testCtx(t))
	if err != nil || count != 1 {
		t.Fatal("fixture did not retain INSERT", count, err)
	}
	if !s.Exists(task.SHA256, task.UserID) {
		t.Fatal("rollback deleted a committed task's source")
	}
	assertBudget(t, s, 94)
	if err := s.FinishTask(testCtx(t), onlyTaskID(t, s), task); err != nil {
		t.Fatal(err)
	}
	assertBudget(t, s, 100)
}

func TestLifecycleWorkerWinsUncertainRollbackAccounting(t *testing.T) {
	s := newFixture(t, 100)
	task := Task{UserID: uuid.New(), SHA256: strings.Repeat("a", 64), SizeBytes: 6, Path: "/one"}
	// 重建合法中间态：INSERT 已接受，错误路径已登记保守计费，回滚查询尚未执行。
	if err := os.WriteFile(s.Path(task.SHA256, task.UserID), []byte("shared"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertTask(testCtx(t), task); err != nil {
		t.Fatal(err)
	}
	s.filesMu.Lock()
	s.retainCleanupLocked(s.Path(task.SHA256, task.UserID), 6, task.SHA256, task.UserID)
	s.filesMu.Unlock()
	release, ok := s.Reserve(10)
	if !ok {
		t.Fatal("reserve")
	}
	defer release(0)
	if err := s.FinishTask(testCtx(t), onlyTaskID(t, s), task); err != nil {
		t.Fatal(err)
	}
	if err := s.RetryCleanup(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	assertBudget(t, s, 90)
}

func TestLifecycleDedupDiscardFailureRetainsOnlyExtraPhysicalCharge(t *testing.T) {
	s := newFixture(t, 100)
	task := Task{UserID: uuid.New(), SHA256: strings.Repeat("b", 64), SizeBytes: 6, Path: "/one"}
	if err := stageOwned(t, s, "shared").Commit(testCtx(t), task); err != nil {
		t.Fatal(err)
	}
	u := stageOwned(t, s, "shared")
	task.Path = "/two"
	if err := os.Chmod(s.Dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(s.Dir, 0700)
	if err := u.Commit(testCtx(t), task); err != nil {
		t.Fatal(err)
	}
	u.Close()
	assertBudget(t, s, 88)
	count, _, err := s.QueueStats(testCtx(t))
	if err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if err := os.Chmod(s.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.RetryCleanup(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	assertBudget(t, s, 94)
	for i := 0; i < 2; i++ {
		if err := s.FinishTask(testCtx(t), onlyTaskID(t, s), task); err != nil {
			t.Fatal(err)
		}
	}
	assertBudget(t, s, 100)
}
