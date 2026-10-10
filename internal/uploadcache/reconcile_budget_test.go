package uploadcache

import (
	"github.com/google/uuid"
	"os"
	"strings"
	"testing"
)

func TestReconcileCountsSharedPhysicalFilesOncePerUser(t *testing.T) {
	s := newFixture(t, 100)
	for _, user := range []uuid.UUID{uuid.New(), uuid.New()} {
		tmp, sha, _, size, err := s.StageFile(strings.NewReader("shared"), 6)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CommitStaged(tmp, sha, user); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/one", "/two"} {
			if err := s.InsertTask(testCtx(t), Task{UserID: user, SHA256: sha, Path: path, SizeBytes: size}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.Reconcile(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	if got := s.Remaining(); got != 88 {
		t.Fatalf("remaining=%d want=88", got)
	}
	count, _, err := s.QueueStats(testCtx(t))
	if err != nil || count != 4 {
		t.Fatal(count, err)
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil || len(entries) != 2 {
		t.Fatal(entries, err)
	}
}

func TestReconcileQueryFailurePreservesCounter(t *testing.T) {
	s := newFixture(t, 100)
	release, ok := s.Reserve(10)
	if !ok {
		t.Fatal("reserve")
	}
	release(10)
	s.TasksTable = "missing_table"
	if err := s.Reconcile(testCtx(t)); err == nil {
		t.Fatal("expected query error")
	}
	if got := s.Remaining(); got != 90 {
		t.Fatal(got)
	}
}
