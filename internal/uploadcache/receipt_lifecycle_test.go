package uploadcache

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"zonevault/internal/database"
	"zonevault/internal/testdb"
)

// 使用真实回执 schema，复原提交成功但调用者尚未确认所有权交接的恢复状态。
func receiptFixture(t *testing.T, s *Service) (string, func(*database.Tx, uuid.UUID) error) {
	t.Helper()
	table := sharedPrefix + "s3_sync_publications"
	testdb.Create(t, s.DB, sharedPrefix, "s3_sync_publications")
	t.Cleanup(func() { _, _ = s.DB.ExecContext(context.Background(), "DROP TABLE `"+table+"`") })
	target := uuid.New()
	return table, func(tx *database.Tx, id uuid.UUID) error {
		_, err := tx.ExecContext(testCtx(t), "INSERT INTO `"+table+"` (task_id,target_id,object_key,local_md5,remote_etag) VALUES(?,?,'a',?,?)", id[:], target[:], strings.Repeat("a", 32), "etag")
		return err
	}
}

func TestReceiptFailureRollsBackQueueAndCache(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "new", true: "dedup"}[shared], func(t *testing.T) {
			s := newFixture(t, 100)
			table, receipt := receiptFixture(t, s)
			task := Task{UserID: uuid.New(), SHA256: strings.Repeat("c", 64), SizeBytes: 6, Path: "/a"}
			wantCount := 0
			wantBudget := uint64(100)
			if shared {
				if err := stageOwned(t, s, "shared").Commit(testCtx(t), task); err != nil {
					t.Fatal(err)
				}
				wantCount = 1
				wantBudget = 94
			}
			u := stageOwned(t, s, "shared")
			fault := errors.New("synthetic receipt failure")
			err := u.CommitWithReceipt(testCtx(t), task, func(tx *database.Tx, id uuid.UUID) error {
				if err := receipt(tx, id); err != nil {
					return err
				}
				return fault
			})
			if !errors.Is(err, fault) {
				t.Fatal(err)
			}
			u.Close()
			count, _, err := s.QueueStats(testCtx(t))
			if err != nil || count != wantCount {
				t.Fatal("queue", count, err)
			}
			var n int
			if err := s.DB.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+table+"`").Scan(&n); err != nil || n != 0 {
				t.Fatal("receipt", n, err)
			}
			if s.Exists(task.SHA256, task.UserID) != shared {
				t.Fatal("cache ownership lost")
			}
			assertBudget(t, s, wantBudget)
		})
	}
}

func TestCommittedReceiptRecoveryOrdering(t *testing.T) {
	for _, workerFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "cleanup_first", true: "worker_first"}[workerFirst], func(t *testing.T) {
			s := newFixture(t, 100)
			table, receipt := receiptFixture(t, s)
			task := Task{UserID: uuid.New(), SHA256: strings.Repeat("e", 64), SizeBytes: 6, Path: "/a"}
			if err := os.WriteFile(s.Path(task.SHA256, task.UserID), []byte("shared"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := s.InsertTaskWithReceipt(testCtx(t), task, receipt); err != nil {
				t.Fatal(err)
			}
			id := onlyTaskID(t, s)
			s.filesMu.Lock()
			s.retainCleanupLocked(s.Path(task.SHA256, task.UserID), 6, task.SHA256, task.UserID)
			s.filesMu.Unlock()
			release, ok := s.Reserve(10)
			if !ok {
				t.Fatal("reserve")
			}
			defer release(0)
			if !workerFirst {
				if err := s.RetryCleanup(testCtx(t)); err != nil {
					t.Fatal(err)
				}
				if !s.Exists(task.SHA256, task.UserID) {
					t.Fatal("cleanup removed accepted source")
				}
				assertBudget(t, s, 84)
			}
			if err := s.FinishTask(testCtx(t), id, task); err != nil {
				t.Fatal(err)
			}
			if err := s.RetryCleanup(testCtx(t)); err != nil {
				t.Fatal(err)
			}
			assertBudget(t, s, 90)
			var n int
			if err := s.DB.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+table+"` WHERE task_id=?", id[:]).Scan(&n); err != nil || n != 1 {
				t.Fatal("cleanup consumed publication receipt", n, err)
			}
		})
	}
}

func TestReceiptCommitBlocksCleanupUntilQueueCommit(t *testing.T) {
	s := newFixture(t, 100)
	_, receipt := receiptFixture(t, s)
	task := Task{UserID: uuid.New(), SHA256: strings.Repeat("b", 64), SizeBytes: 6, Path: "/old"}
	if err := stageOwned(t, s, "shared").Commit(testCtx(t), task); err != nil {
		t.Fatal(err)
	}
	old := onlyTaskID(t, s)
	u := stageOwned(t, s, "shared")
	task.Path = "/new"
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	commitDone := make(chan error, 1)
	go func() {
		commitDone <- u.CommitWithReceipt(testCtx(t), task, func(tx *database.Tx, id uuid.UUID) error {
			if err := receipt(tx, id); err != nil {
				return err
			}
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	cleanupDone := make(chan error, 1)
	go func() { cleanupDone <- s.FinishTask(testCtx(t), old, task) }()
	select {
	case err := <-cleanupDone:
		t.Fatal("cleanup crossed pending receipt transaction", err)
	case <-time.After(30 * time.Millisecond):
	}
	release <- struct{}{}
	if err := <-commitDone; err != nil {
		t.Fatal(err)
	}
	if err := <-cleanupDone; err != nil {
		t.Fatal(err)
	}
	if !s.Exists(task.SHA256, task.UserID) {
		t.Fatal("committed receipt lost source")
	}
	assertBudget(t, s, 94)
}
