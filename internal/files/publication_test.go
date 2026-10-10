package files

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"zonevault/internal/database"
)

// 还原会创建新节点；旧下载不能凭同名、同内容越过版本条件，也不能复用另一 owner 的目录。
func TestConditionalPublicationAfterRestoreKeepsOwnerAndVersion(t *testing.T) {
	s := newTestService(t, testEpoch)
	ctx := context.Background()
	a := mustFolder(t, s, testOwnerID, nil, "docs")
	old := mustFile(t, s, testOwnerID, &a.ID, "a", 6)
	b := mustFolder(t, s, testOwnerID2, nil, "docs")
	foreign := mustFile(t, s, testOwnerID2, &b.ID, "a", 9)
	if err := s.Delete(ctx, testOwnerID, old.ID); err != nil {
		t.Fatal(err)
	}
	restored, err := s.Restore(ctx, testOwnerID, []uuid.UUID{old.ID})
	if err != nil || len(restored) != 1 {
		t.Fatal(restored, err)
	}
	if restored[0].ID == old.ID {
		t.Fatal("fixture did not change node version")
	}
	called := false
	receipt := func(*database.Tx) error { called = true; return nil }
	if _, err := s.PublishConditional(ctx, testOwnerID, &a.ID, "a", 7, uuid.New(), &old.ID, old.ContentID, receipt); err == nil || called {
		t.Fatal("stale download passed restore version boundary", err)
	}
	if _, err := s.PublishConditional(ctx, testOwnerID, &b.ID, "new", 7, uuid.New(), nil, nil, receipt); err == nil || called {
		t.Fatal("foreign parent accepted", err)
	}
	if err := s.InspectTree(testOwnerID, a.ID, func(nodes map[string]Node) error {
		if len(nodes) != 1 || nodes["a"].ID != restored[0].ID {
			t.Fatal(nodes)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadAll(ctx); err != nil {
		t.Fatal(err)
	}
	got, ok := s.FindChild(ctx, testOwnerID, &a.ID, "a")
	if !ok || got.ID != restored[0].ID || *got.ContentID != *old.ContentID {
		t.Fatal("restored bytes changed", got)
	}
	got, ok = s.FindChild(ctx, testOwnerID2, &b.ID, "a")
	if !ok || got.ID != foreign.ID || got.SizeBytes != 9 {
		t.Fatal("foreign file changed", got)
	}
}
