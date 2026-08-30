package files

import (
	"context"
	"testing"
	"time"
)

func newTestService(now time.Time) *Service {
	return &Service{Now: func() time.Time { return now }}
}

var testEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func mustFolder(t *testing.T, s *Service, ownerID uint64, parentID *uint64, name string) Node {
	t.Helper()
	n, err := s.CreateFolder(context.Background(), ownerID, parentID, name)
	if err != nil {
		t.Fatalf("CreateFolder(%q): %v", name, err)
	}
	return n
}

func mustFile(t *testing.T, s *Service, ownerID uint64, parentID *uint64, name string, size int64) Node {
	t.Helper()
	n, err := s.CreateFile(context.Background(), ownerID, parentID, name, size, "test-sha256")
	if err != nil {
		t.Fatalf("CreateFile(%q): %v", name, err)
	}
	return n
}

func TestListChildrenRootStartsEmpty(t *testing.T) {
	s := newTestService(testEpoch)
	folder, items, err := s.ListChildren(context.Background(), 1, nil)
	if err != nil {
		t.Fatalf("ListChildren: %v", err)
	}
	if folder != nil {
		t.Errorf("folder = %+v, want nil for root", folder)
	}
	if len(items) != 0 {
		t.Errorf("items = %v, want empty", items)
	}
}

func TestCreateFolderThenListsUnderRoot(t *testing.T) {
	s := newTestService(testEpoch)
	created := mustFolder(t, s, 1, nil, "项目文档")

	_, items, err := s.ListChildren(context.Background(), 1, nil)
	if err != nil {
		t.Fatalf("ListChildren: %v", err)
	}
	if len(items) != 1 || items[0].ID != created.ID || items[0].Type != TypeFolder {
		t.Fatalf("items = %+v, want single folder %+v", items, created)
	}
}

func TestCreateFolderRejectsEmptyName(t *testing.T) {
	s := newTestService(testEpoch)
	if _, err := s.CreateFolder(context.Background(), 1, nil, "   "); err == nil || err.Code != CodeInvalidRequest {
		t.Fatalf("err = %v, want CodeInvalidRequest", err)
	}
}

func TestCreateFolderRejectsDuplicateNameInSameParent(t *testing.T) {
	s := newTestService(testEpoch)
	mustFolder(t, s, 1, nil, "项目文档")
	if _, err := s.CreateFolder(context.Background(), 1, nil, "项目文档"); err == nil || err.Code != CodeDuplicateName {
		t.Fatalf("err = %v, want CodeDuplicateName", err)
	}
}

func TestCreateFolderAllowsSameNameForDifferentOwners(t *testing.T) {
	s := newTestService(testEpoch)
	mustFolder(t, s, 1, nil, "项目文档")
	if _, err := s.CreateFolder(context.Background(), 2, nil, "项目文档"); err != nil {
		t.Fatalf("owner 2 CreateFolder: %v, want success (per-owner isolation)", err)
	}
}

func TestCreateFolderRejectsMissingParent(t *testing.T) {
	s := newTestService(testEpoch)
	bogus := uint64(999)
	if _, err := s.CreateFolder(context.Background(), 1, &bogus, "子目录"); err == nil || err.Code != CodeParentNotFound {
		t.Fatalf("err = %v, want CodeParentNotFound", err)
	}
}

func TestCreateFolderRejectsParentBelongingToAnotherOwner(t *testing.T) {
	s := newTestService(testEpoch)
	other := mustFolder(t, s, 2, nil, "别人的目录")
	if _, err := s.CreateFolder(context.Background(), 1, &other.ID, "子目录"); err == nil || err.Code != CodeParentNotFound {
		t.Fatalf("err = %v, want CodeParentNotFound", err)
	}
}

func TestCreateFolderRejectsFileAsParent(t *testing.T) {
	s := newTestService(testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if _, err := s.CreateFolder(context.Background(), 1, &f.ID, "子目录"); err == nil || err.Code != CodeParentNotFound {
		t.Fatalf("err = %v, want CodeParentNotFound", err)
	}
}

func TestCreateFileRecordsSizeAndModifiedAt(t *testing.T) {
	s := newTestService(testEpoch)
	n := mustFile(t, s, 1, nil, "部署手册.pdf", 2048)
	if n.SizeBytes != 2048 || n.Type != TypeFile || !n.ModifiedAt.Equal(testEpoch) {
		t.Fatalf("node = %+v, want size=2048 type=file modifiedAt=%v", n, testEpoch)
	}
}

func TestGetRejectsFolder(t *testing.T) {
	s := newTestService(testEpoch)
	folder := mustFolder(t, s, 1, nil, "项目文档")
	if _, err := s.Get(context.Background(), 1, folder.ID); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound for a folder", err)
	}
}

func TestGetRejectsOtherOwnersFile(t *testing.T) {
	s := newTestService(testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if _, err := s.Get(context.Background(), 2, f.ID); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound across owners", err)
	}
}

func TestMoveRenameInPlace(t *testing.T) {
	s := newTestService(testEpoch)
	f := mustFile(t, s, 1, nil, "旧名.txt", 10)
	moved := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return moved }
	updated, err := s.Move(context.Background(), 1, f.ID, "新名.txt", nil)
	if err != nil {
		t.Fatalf("Move: %v", err)
	}
	if updated.Name != "新名.txt" || updated.ParentID != nil || !updated.ModifiedAt.Equal(moved) {
		t.Fatalf("updated = %+v", updated)
	}
}

func TestMoveIntoAnotherFolder(t *testing.T) {
	s := newTestService(testEpoch)
	dest := mustFolder(t, s, 1, nil, "备份")
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)

	updated, err := s.Move(context.Background(), 1, f.ID, "笔记.txt", &dest.ID)
	if err != nil {
		t.Fatalf("Move: %v", err)
	}
	if updated.ParentID == nil || *updated.ParentID != dest.ID {
		t.Fatalf("parentId = %v, want %d", updated.ParentID, dest.ID)
	}
	_, items, _ := s.ListChildren(context.Background(), 1, &dest.ID)
	if len(items) != 1 || items[0].ID != f.ID {
		t.Fatalf("items under dest = %+v, want just the moved file", items)
	}
}

func TestMoveRejectsDuplicateNameAtTarget(t *testing.T) {
	s := newTestService(testEpoch)
	dest := mustFolder(t, s, 1, nil, "备份")
	mustFile(t, s, 1, &dest.ID, "笔记.txt", 5)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)

	if _, err := s.Move(context.Background(), 1, f.ID, "笔记.txt", &dest.ID); err == nil || err.Code != CodeDuplicateName {
		t.Fatalf("err = %v, want CodeDuplicateName", err)
	}
}

func TestMoveAllowsNoOpRename(t *testing.T) {
	// 改成和自己一样的名字、留在原目录,不应该被自己的重名检测拦下来
	// (nameTaken 排除 excludeID)。
	s := newTestService(testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if _, err := s.Move(context.Background(), 1, f.ID, "笔记.txt", nil); err != nil {
		t.Fatalf("no-op rename: %v", err)
	}
}

func TestMoveRejectsIntoSelf(t *testing.T) {
	s := newTestService(testEpoch)
	folder := mustFolder(t, s, 1, nil, "项目文档")
	if _, err := s.Move(context.Background(), 1, folder.ID, "项目文档", &folder.ID); err == nil || err.Code != CodeCannotMoveIntoDescendant {
		t.Fatalf("err = %v, want CodeCannotMoveIntoDescendant", err)
	}
}

func TestMoveRejectsIntoOwnDescendant(t *testing.T) {
	s := newTestService(testEpoch)
	parent := mustFolder(t, s, 1, nil, "项目文档")
	child := mustFolder(t, s, 1, &parent.ID, "2026-Q3")
	if _, err := s.Move(context.Background(), 1, parent.ID, "项目文档", &child.ID); err == nil || err.Code != CodeCannotMoveIntoDescendant {
		t.Fatalf("err = %v, want CodeCannotMoveIntoDescendant", err)
	}
}

func TestMoveRejectsMissingTargetParent(t *testing.T) {
	s := newTestService(testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	bogus := uint64(999)
	if _, err := s.Move(context.Background(), 1, f.ID, "笔记.txt", &bogus); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestMoveRejectsMissingNode(t *testing.T) {
	s := newTestService(testEpoch)
	if _, err := s.Move(context.Background(), 1, 999, "新名字", nil); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestDeleteFileRemovesIt(t *testing.T) {
	s := newTestService(testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if err := s.Delete(context.Background(), 1, f.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	_, items, _ := s.ListChildren(context.Background(), 1, nil)
	if len(items) != 0 {
		t.Fatalf("items = %v, want empty after delete", items)
	}
}

func TestDeleteFolderRecursivelyRemovesDescendants(t *testing.T) {
	s := newTestService(testEpoch)
	parent := mustFolder(t, s, 1, nil, "项目文档")
	child := mustFolder(t, s, 1, &parent.ID, "2026-Q3")
	leaf := mustFile(t, s, 1, &child.ID, "会议纪要.docx", 88)

	if err := s.Delete(context.Background(), 1, parent.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, id := range []uint64{parent.ID, child.ID, leaf.ID} {
		if _, err := s.Get(context.Background(), 1, id); err == nil {
			t.Errorf("node %d still gettable as file after recursive delete", id)
		}
	}
	_, rootItems, _ := s.ListChildren(context.Background(), 1, nil)
	if len(rootItems) != 0 {
		t.Fatalf("root items = %v, want empty after deleting the only folder", rootItems)
	}
}

func TestDeleteRejectsMissingOrOtherOwnerNode(t *testing.T) {
	s := newTestService(testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if err := s.Delete(context.Background(), 2, f.ID); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound across owners", err)
	}
	if err := s.Delete(context.Background(), 1, 999); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound for missing id", err)
	}
}

func TestCacheRefReturnsWhatWasStoredAtCreateFile(t *testing.T) {
	s := newTestService(testEpoch)
	n, err := s.CreateFile(context.Background(), 1, nil, "合同.pdf", 100, "abc123")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	sha, userID, ferr := s.CacheRef(context.Background(), 1, n.ID)
	if ferr != nil {
		t.Fatalf("CacheRef: %v", ferr)
	}
	if sha != "abc123" || userID != 1 {
		t.Errorf("CacheRef = (%q, %d), want (%q, %d)", sha, userID, "abc123", uint64(1))
	}
}

func TestCacheRefRejectsFolderMissingAndOtherOwner(t *testing.T) {
	s := newTestService(testEpoch)
	folder := mustFolder(t, s, 1, nil, "项目文档")
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)

	if _, _, ferr := s.CacheRef(context.Background(), 1, folder.ID); ferr == nil || ferr.Code != CodeNotFound {
		t.Errorf("CacheRef(folder) = %v, want CodeNotFound", ferr)
	}
	if _, _, ferr := s.CacheRef(context.Background(), 2, f.ID); ferr == nil || ferr.Code != CodeNotFound {
		t.Errorf("CacheRef(other owner) = %v, want CodeNotFound", ferr)
	}
	if _, _, ferr := s.CacheRef(context.Background(), 1, 999); ferr == nil || ferr.Code != CodeNotFound {
		t.Errorf("CacheRef(missing) = %v, want CodeNotFound", ferr)
	}
}

func TestCacheRefForgottenAfterDelete(t *testing.T) {
	s := newTestService(testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if err := s.Delete(context.Background(), 1, f.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, ferr := s.CacheRef(context.Background(), 1, f.ID); ferr == nil || ferr.Code != CodeNotFound {
		t.Errorf("CacheRef after delete = %v, want CodeNotFound", ferr)
	}
}

func TestVirtualPathBuildsFromRootToLeaf(t *testing.T) {
	s := newTestService(testEpoch)
	docs := mustFolder(t, s, 1, nil, "文档")
	receipts := mustFolder(t, s, 1, &docs.ID, "收据")

	got, ferr := s.VirtualPath(context.Background(), 1, &receipts.ID, "9月.pdf")
	if ferr != nil {
		t.Fatalf("VirtualPath: %v", ferr)
	}
	if want := "/文档/收据/9月.pdf"; got != want {
		t.Errorf("VirtualPath = %q, want %q", got, want)
	}
}

func TestVirtualPathAtRoot(t *testing.T) {
	s := newTestService(testEpoch)
	got, ferr := s.VirtualPath(context.Background(), 1, nil, "笔记.txt")
	if ferr != nil {
		t.Fatalf("VirtualPath: %v", ferr)
	}
	if want := "/笔记.txt"; got != want {
		t.Errorf("VirtualPath = %q, want %q", got, want)
	}
}

func TestVirtualPathRejectsMissingOrOtherOwnerParent(t *testing.T) {
	s := newTestService(testEpoch)
	other := mustFolder(t, s, 2, nil, "别人的文件夹")

	if _, ferr := s.VirtualPath(context.Background(), 1, &other.ID, "x.txt"); ferr == nil || ferr.Code != CodeParentNotFound {
		t.Errorf("VirtualPath(other owner's folder) = %v, want CodeParentNotFound", ferr)
	}
	missing := other.ID + 999
	if _, ferr := s.VirtualPath(context.Background(), 1, &missing, "x.txt"); ferr == nil || ferr.Code != CodeParentNotFound {
		t.Errorf("VirtualPath(missing folder) = %v, want CodeParentNotFound", ferr)
	}
}
