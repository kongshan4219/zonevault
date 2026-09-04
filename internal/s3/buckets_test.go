package s3

import (
	"context"
	"testing"
)

func TestValidateBucketNameAcceptsValidNames(t *testing.T) {
	for _, name := range []string{"abc", "backup-nas", "media.archive", "a1b2c3", "x23"} {
		if err := validateBucketName(name); err != nil {
			t.Errorf("validateBucketName(%q) = %v, want nil", name, err)
		}
	}
}

func TestValidateBucketNameRejectsInvalidNames(t *testing.T) {
	cases := map[string]string{
		"ab":             "太短",
		"":               "空",
		"-leading":       "以连字符开头",
		"trailing-":      "以连字符结尾",
		".leading":       "以点开头",
		"Has-Upper":      "含大写字母",
		"has_underscore": "含下划线",
		"192.168.1.1":    "形如 IP 地址",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": "超长",
	}
	for name, why := range cases {
		if err := validateBucketName(name); err == nil || err.Code != CodeInvalidBucketName {
			t.Errorf("validateBucketName(%q) [%s] = %v, want CodeInvalidBucketName", name, why, err)
		}
	}
}

func TestPathsConflictDetectsContainment(t *testing.T) {
	cases := []struct {
		a, b   string
		expect bool
	}{
		{"/a", "/a", true},
		{"/a", "/a/b", true},
		{"/a/b", "/a", true},
		{"/", "/a", true},
		{"/a", "/", true},
		{"/a", "/b", false},
		{"/ab", "/a", false},
		{"/项目文档", "/项目文档/2026-Q3", true},
		{"/归档日志", "/备份", false},
	}
	for _, c := range cases {
		if got := pathsConflict(c.a, c.b); got != c.expect {
			t.Errorf("pathsConflict(%q, %q) = %v, want %v", c.a, c.b, got, c.expect)
		}
	}
}

func TestCreateBucketBindsExistingFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s.Files, 1, nil, "备份")

	b, err := s.CreateBucket(context.Background(), 1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if b.Name != "backup-nas" || b.OwnerID != 1 || b.RootFileID != folder.ID {
		t.Fatalf("bucket = %+v, want name=backup-nas owner=1 root=%d", b, folder.ID)
	}
}

func TestCreateBucketRejectsInvalidName(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s.Files, 1, nil, "备份")
	if _, err := s.CreateBucket(context.Background(), 1, "AB", folder.ID); err == nil || err.Code != CodeInvalidBucketName {
		t.Fatalf("err = %v, want CodeInvalidBucketName", err)
	}
}

func TestCreateBucketRejectsMissingFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	if _, err := s.CreateBucket(context.Background(), 1, "backup-nas", 999999); err == nil || err.Code != CodeFolderNotFound {
		t.Fatalf("err = %v, want CodeFolderNotFound", err)
	}
}

func TestCreateBucketRejectsFileAsRoot(t *testing.T) {
	s := newTestService(t, testEpoch)
	file := mustFile(t, s.Files, 1, nil, "readme.txt", 10)
	if _, err := s.CreateBucket(context.Background(), 1, "backup-nas", file.ID); err == nil || err.Code != CodeFolderNotFound {
		t.Fatalf("err = %v, want CodeFolderNotFound", err)
	}
}

func TestCreateBucketRejectsFolderOwnedByAnotherUser(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s.Files, 2, nil, "备份")
	if _, err := s.CreateBucket(context.Background(), 1, "backup-nas", folder.ID); err == nil || err.Code != CodeFolderNotFound {
		t.Fatalf("err = %v, want CodeFolderNotFound", err)
	}
}

func TestCreateBucketRejectsDuplicateName(t *testing.T) {
	s := newTestService(t, testEpoch)
	folderA := mustFolder(t, s.Files, 1, nil, "备份")
	folderB := mustFolder(t, s.Files, 1, nil, "归档")
	if _, err := s.CreateBucket(context.Background(), 1, "backup-nas", folderA.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), 1, "backup-nas", folderB.ID); err == nil || err.Code != CodeBucketNameTaken {
		t.Fatalf("err = %v, want CodeBucketNameTaken", err)
	}
}

func TestCreateBucketRejectsAlreadyBoundFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s.Files, 1, nil, "备份")
	if _, err := s.CreateBucket(context.Background(), 1, "backup-nas", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), 1, "backup-nas-2", folder.ID); err == nil || err.Code != CodeFolderAlreadyBound {
		t.Fatalf("err = %v, want CodeFolderAlreadyBound", err)
	}
}

func TestCreateBucketRejectsNestedConflictWhenNewIsInsideExisting(t *testing.T) {
	s := newTestService(t, testEpoch)
	docs := mustFolder(t, s.Files, 1, nil, "项目文档")
	if _, err := s.CreateBucket(context.Background(), 1, "docs-sync", docs.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	q3 := mustFolder(t, s.Files, 1, &docs.ID, "2026-Q3")
	if _, err := s.CreateBucket(context.Background(), 1, "docs-q3", q3.ID); err == nil || err.Code != CodeFolderNestedConflict {
		t.Fatalf("err = %v, want CodeFolderNestedConflict", err)
	}
}

func TestCreateBucketRejectsNestedConflictWhenNewContainsExisting(t *testing.T) {
	s := newTestService(t, testEpoch)
	docs := mustFolder(t, s.Files, 1, nil, "项目文档")
	q3 := mustFolder(t, s.Files, 1, &docs.ID, "2026-Q3")
	if _, err := s.CreateBucket(context.Background(), 1, "docs-q3", q3.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), 1, "docs-sync", docs.ID); err == nil || err.Code != CodeFolderNestedConflict {
		t.Fatalf("err = %v, want CodeFolderNestedConflict", err)
	}
}

func TestCreateBucketAllowsUnrelatedFolders(t *testing.T) {
	s := newTestService(t, testEpoch)
	backup := mustFolder(t, s.Files, 1, nil, "备份")
	archive := mustFolder(t, s.Files, 1, nil, "归档日志")
	if _, err := s.CreateBucket(context.Background(), 1, "backup-nas", backup.ID); err != nil {
		t.Fatalf("CreateBucket(backup): %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), 1, "media-archive", archive.ID); err != nil {
		t.Fatalf("CreateBucket(archive): %v", err)
	}
}

func TestCreateBucketAllowsSameNestedPathAcrossDifferentOwners(t *testing.T) {
	s := newTestService(t, testEpoch)
	docsOwner1 := mustFolder(t, s.Files, 1, nil, "项目文档")
	q3Owner2 := mustFolder(t, s.Files, 2, nil, "项目文档")
	q3Owner2Child := mustFolder(t, s.Files, 2, &q3Owner2.ID, "2026-Q3")
	if _, err := s.CreateBucket(context.Background(), 1, "docs-sync", docsOwner1.ID); err != nil {
		t.Fatalf("CreateBucket(owner1): %v", err)
	}
	// owner2 的嵌套关系只应该跟 owner2 自己的桶比较,不该被 owner1 的桶影响。
	if _, err := s.CreateBucket(context.Background(), 2, "docs-q3", q3Owner2Child.ID); err != nil {
		t.Fatalf("CreateBucket(owner2 nested under owner2's own unbound folder): %v", err)
	}
}

func TestListBucketsComputesLivePathAfterMove(t *testing.T) {
	s := newTestService(t, testEpoch)
	archive := mustFolder(t, s.Files, 1, nil, "归档")
	if _, err := s.CreateBucket(context.Background(), 1, "media-archive", archive.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	items, err := s.ListBuckets(context.Background(), 1)
	if err != nil {
		t.Fatalf("ListBuckets: %v", err)
	}
	if len(items) != 1 || items[0].RootPath != "/归档" {
		t.Fatalf("items = %+v, want RootPath=/归档", items)
	}

	parent := mustFolder(t, s.Files, 1, nil, "父目录")
	if _, ferr := s.Files.Move(context.Background(), 1, archive.ID, "归档", &parent.ID); ferr != nil {
		t.Fatalf("Move: %v", ferr)
	}

	items, err = s.ListBuckets(context.Background(), 1)
	if err != nil {
		t.Fatalf("ListBuckets after move: %v", err)
	}
	if len(items) != 1 || items[0].RootPath != "/父目录/归档" {
		t.Fatalf("items after move = %+v, want RootPath=/父目录/归档", items)
	}
}

func TestListBucketsOnlyReturnsOwnUser(t *testing.T) {
	s := newTestService(t, testEpoch)
	f1 := mustFolder(t, s.Files, 1, nil, "备份")
	f2 := mustFolder(t, s.Files, 2, nil, "备份")
	if _, err := s.CreateBucket(context.Background(), 1, "bucket-one", f1.ID); err != nil {
		t.Fatalf("CreateBucket(1): %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), 2, "bucket-two", f2.ID); err != nil {
		t.Fatalf("CreateBucket(2): %v", err)
	}
	items, err := s.ListBuckets(context.Background(), 1)
	if err != nil {
		t.Fatalf("ListBuckets: %v", err)
	}
	if len(items) != 1 || items[0].Name != "bucket-one" {
		t.Fatalf("items = %+v, want only bucket-one", items)
	}
}

func TestDeleteBucketUnbindsWithoutRequiringEmpty(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s.Files, 1, nil, "备份")
	mustFile(t, s.Files, 1, &folder.ID, "a.txt", 10)
	b, err := s.CreateBucket(context.Background(), 1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := s.DeleteBucket(context.Background(), 1, b.ID); err != nil {
		t.Fatalf("DeleteBucket: %v", err)
	}
	items, lerr := s.ListBuckets(context.Background(), 1)
	if lerr != nil {
		t.Fatalf("ListBuckets: %v", lerr)
	}
	if len(items) != 0 {
		t.Fatalf("items = %+v, want empty after unbind", items)
	}
	// 目录和文件必须原样保留。
	if _, ferr := s.Files.GetNode(context.Background(), 1, folder.ID); ferr != nil {
		t.Fatalf("GetNode(folder) after unbind: %v, want folder to survive", ferr)
	}
}

func TestDeleteBucketRejectsOtherOwner(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s.Files, 1, nil, "备份")
	b, err := s.CreateBucket(context.Background(), 1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := s.DeleteBucket(context.Background(), 2, b.ID); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestDeleteBucketRequireEmptyRejectsNonEmptyDirectory(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s.Files, 1, nil, "备份")
	mustFile(t, s.Files, 1, &folder.ID, "a.txt", 10)
	b, err := s.CreateBucket(context.Background(), 1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := s.DeleteBucketRequireEmpty(context.Background(), 1, b.ID); err == nil || err.Code != CodeBucketNotEmpty {
		t.Fatalf("err = %v, want CodeBucketNotEmpty", err)
	}
}

func TestDeleteBucketRequireEmptySucceedsOnEmptyDirectory(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s.Files, 1, nil, "归档")
	b, err := s.CreateBucket(context.Background(), 1, "media-archive", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := s.DeleteBucketRequireEmpty(context.Background(), 1, b.ID); err != nil {
		t.Fatalf("DeleteBucketRequireEmpty: %v", err)
	}
	items, lerr := s.ListBuckets(context.Background(), 1)
	if lerr != nil {
		t.Fatalf("ListBuckets: %v", lerr)
	}
	if len(items) != 0 {
		t.Fatalf("items = %+v, want empty after DeleteBucketRequireEmpty", items)
	}
}

func TestGetBucketByNameFindsGlobally(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s.Files, 1, nil, "备份")
	if _, err := s.CreateBucket(context.Background(), 1, "backup-nas", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	b, found, err := s.GetBucketByName(context.Background(), "backup-nas")
	if err != nil {
		t.Fatalf("GetBucketByName: %v", err)
	}
	if !found || b.OwnerID != 1 {
		t.Fatalf("GetBucketByName = (%+v, %v), want owner 1's bucket", b, found)
	}
}

func TestGetBucketByNameMissingReturnsNotFoundWithoutError(t *testing.T) {
	s := newTestService(t, testEpoch)
	_, found, err := s.GetBucketByName(context.Background(), "no-such-bucket")
	if err != nil {
		t.Fatalf("GetBucketByName: %v", err)
	}
	if found {
		t.Fatalf("found = true, want false")
	}
}

func TestBucketRootFileIDsReturnsAllBoundRoots(t *testing.T) {
	s := newTestService(t, testEpoch)
	f1 := mustFolder(t, s.Files, 1, nil, "备份")
	f2 := mustFolder(t, s.Files, 2, nil, "归档")
	if _, err := s.CreateBucket(context.Background(), 1, "backup-nas", f1.ID); err != nil {
		t.Fatalf("CreateBucket(1): %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), 2, "media-archive", f2.ID); err != nil {
		t.Fatalf("CreateBucket(2): %v", err)
	}
	roots, err := s.BucketRootFileIDs(context.Background())
	if err != nil {
		t.Fatalf("BucketRootFileIDs: %v", err)
	}
	if _, ok := roots[f1.ID]; !ok {
		t.Errorf("roots %v missing f1.ID=%d", roots, f1.ID)
	}
	if _, ok := roots[f2.ID]; !ok {
		t.Errorf("roots %v missing f2.ID=%d", roots, f2.ID)
	}
	if len(roots) != 2 {
		t.Errorf("len(roots) = %d, want 2", len(roots))
	}
}

func TestCreateBucketForProtocolCreatesNewFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	b, created, err := s.CreateBucketForProtocol(context.Background(), 1, "new-bucket")
	if err != nil {
		t.Fatalf("CreateBucketForProtocol: %v", err)
	}
	if !created {
		t.Fatalf("created = false, want true for a brand new bucket")
	}
	node, ferr := s.Files.GetNode(context.Background(), 1, b.RootFileID)
	if ferr != nil {
		t.Fatalf("GetNode(root): %v", ferr)
	}
	if node.Name != "new-bucket" || node.ParentID != nil {
		t.Fatalf("root node = %+v, want a top-level folder named new-bucket", node)
	}
}

func TestCreateBucketForProtocolIsIdempotentForSameOwner(t *testing.T) {
	s := newTestService(t, testEpoch)
	first, created1, err := s.CreateBucketForProtocol(context.Background(), 1, "new-bucket")
	if err != nil {
		t.Fatalf("CreateBucketForProtocol (first): %v", err)
	}
	if !created1 {
		t.Fatalf("created1 = false, want true")
	}
	second, created2, err := s.CreateBucketForProtocol(context.Background(), 1, "new-bucket")
	if err != nil {
		t.Fatalf("CreateBucketForProtocol (second): %v", err)
	}
	if created2 {
		t.Fatalf("created2 = true, want false (idempotent repeat)")
	}
	if second.ID != first.ID || second.RootFileID != first.RootFileID {
		t.Fatalf("second = %+v, want same bucket as first %+v", second, first)
	}
}

func TestCreateBucketForProtocolRejectsOtherOwnersName(t *testing.T) {
	s := newTestService(t, testEpoch)
	if _, _, err := s.CreateBucketForProtocol(context.Background(), 1, "new-bucket"); err != nil {
		t.Fatalf("CreateBucketForProtocol(owner 1): %v", err)
	}
	if _, _, err := s.CreateBucketForProtocol(context.Background(), 2, "new-bucket"); err == nil || err.Code != CodeBucketNameTaken {
		t.Fatalf("err = %v, want CodeBucketNameTaken", err)
	}
}

func TestCreateBucketForProtocolRejectsExistingPlainFolderWithSameName(t *testing.T) {
	s := newTestService(t, testEpoch)
	mustFolder(t, s.Files, 1, nil, "existing-folder")
	if _, _, err := s.CreateBucketForProtocol(context.Background(), 1, "existing-folder"); err == nil || err.Code != CodeBucketNameTaken {
		t.Fatalf("err = %v, want CodeBucketNameTaken", err)
	}
}

func TestCreateBucketForProtocolRejectsInvalidName(t *testing.T) {
	s := newTestService(t, testEpoch)
	if _, _, err := s.CreateBucketForProtocol(context.Background(), 1, "AB"); err == nil || err.Code != CodeInvalidBucketName {
		t.Fatalf("err = %v, want CodeInvalidBucketName", err)
	}
}
