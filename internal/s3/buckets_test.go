package s3

import (
	"context"
	"testing"

	"github.com/google/uuid"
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
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "备份")

	b, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if b.Name != "backup-nas" || b.OwnerID != owner1 || b.RootFileID != folder.ID {
		t.Fatalf("bucket = %+v, want name=backup-nas owner=%s root=%s", b, owner1, folder.ID)
	}
}

func TestCreateBucketRejectsInvalidName(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "备份")
	if _, err := s.CreateBucket(context.Background(), owner1, "AB", folder.ID); err == nil || err.Code != CodeInvalidBucketName {
		t.Fatalf("err = %v, want CodeInvalidBucketName", err)
	}
}

func TestCreateBucketRejectsMissingFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	if _, err := s.CreateBucket(context.Background(), uuid.New(), "backup-nas", uuid.New()); err == nil || err.Code != CodeFolderNotFound {
		t.Fatalf("err = %v, want CodeFolderNotFound", err)
	}
}

func TestCreateBucketRejectsFileAsRoot(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	file := mustFile(t, s.Files, owner1, nil, "readme.txt", 10)
	if _, err := s.CreateBucket(context.Background(), owner1, "backup-nas", file.ID); err == nil || err.Code != CodeFolderNotFound {
		t.Fatalf("err = %v, want CodeFolderNotFound", err)
	}
}

func TestCreateBucketRejectsFolderOwnedByAnotherUser(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1, owner2 := uuid.New(), uuid.New()
	folder := mustFolder(t, s.Files, owner2, nil, "备份")
	if _, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folder.ID); err == nil || err.Code != CodeFolderNotFound {
		t.Fatalf("err = %v, want CodeFolderNotFound", err)
	}
}

func TestCreateBucketRejectsDuplicateName(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folderA := mustFolder(t, s.Files, owner1, nil, "备份")
	folderB := mustFolder(t, s.Files, owner1, nil, "归档")
	if _, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folderA.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folderB.ID); err == nil || err.Code != CodeBucketNameTaken {
		t.Fatalf("err = %v, want CodeBucketNameTaken", err)
	}
}

func TestCreateBucketRejectsAlreadyBoundFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "备份")
	if _, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), owner1, "backup-nas-2", folder.ID); err == nil || err.Code != CodeFolderAlreadyBound {
		t.Fatalf("err = %v, want CodeFolderAlreadyBound", err)
	}
}

func TestCreateBucketRejectsNestedConflictWhenNewIsInsideExisting(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	docs := mustFolder(t, s.Files, owner1, nil, "项目文档")
	if _, err := s.CreateBucket(context.Background(), owner1, "docs-sync", docs.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	q3 := mustFolder(t, s.Files, owner1, &docs.ID, "2026-Q3")
	if _, err := s.CreateBucket(context.Background(), owner1, "docs-q3", q3.ID); err == nil || err.Code != CodeFolderNestedConflict {
		t.Fatalf("err = %v, want CodeFolderNestedConflict", err)
	}
}

func TestCreateBucketRejectsNestedConflictWhenNewContainsExisting(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	docs := mustFolder(t, s.Files, owner1, nil, "项目文档")
	q3 := mustFolder(t, s.Files, owner1, &docs.ID, "2026-Q3")
	if _, err := s.CreateBucket(context.Background(), owner1, "docs-q3", q3.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), owner1, "docs-sync", docs.ID); err == nil || err.Code != CodeFolderNestedConflict {
		t.Fatalf("err = %v, want CodeFolderNestedConflict", err)
	}
}

func TestCreateBucketAllowsUnrelatedFolders(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	backup := mustFolder(t, s.Files, owner1, nil, "备份")
	archive := mustFolder(t, s.Files, owner1, nil, "归档日志")
	if _, err := s.CreateBucket(context.Background(), owner1, "backup-nas", backup.ID); err != nil {
		t.Fatalf("CreateBucket(backup): %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), owner1, "media-archive", archive.ID); err != nil {
		t.Fatalf("CreateBucket(archive): %v", err)
	}
}

func TestCreateBucketAllowsSameNestedPathAcrossDifferentOwners(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1, owner2 := uuid.New(), uuid.New()
	docsOwner1 := mustFolder(t, s.Files, owner1, nil, "项目文档")
	q3Owner2 := mustFolder(t, s.Files, owner2, nil, "项目文档")
	q3Owner2Child := mustFolder(t, s.Files, owner2, &q3Owner2.ID, "2026-Q3")
	if _, err := s.CreateBucket(context.Background(), owner1, "docs-sync", docsOwner1.ID); err != nil {
		t.Fatalf("CreateBucket(owner1): %v", err)
	}
	// owner2 的嵌套关系只应该跟 owner2 自己的桶比较,不该被 owner1 的桶影响。
	if _, err := s.CreateBucket(context.Background(), owner2, "docs-q3", q3Owner2Child.ID); err != nil {
		t.Fatalf("CreateBucket(owner2 nested under owner2's own unbound folder): %v", err)
	}
}

func TestListBucketsComputesLivePathAfterMove(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	archive := mustFolder(t, s.Files, owner1, nil, "归档")
	if _, err := s.CreateBucket(context.Background(), owner1, "media-archive", archive.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	items, err := s.ListBuckets(context.Background(), owner1)
	if err != nil {
		t.Fatalf("ListBuckets: %v", err)
	}
	if len(items) != 1 || items[0].RootPath != "/归档" {
		t.Fatalf("items = %+v, want RootPath=/归档", items)
	}

	parent := mustFolder(t, s.Files, owner1, nil, "父目录")
	if _, ferr := s.Files.Move(context.Background(), owner1, archive.ID, "归档", &parent.ID); ferr != nil {
		t.Fatalf("Move: %v", ferr)
	}

	items, err = s.ListBuckets(context.Background(), owner1)
	if err != nil {
		t.Fatalf("ListBuckets after move: %v", err)
	}
	if len(items) != 1 || items[0].RootPath != "/父目录/归档" {
		t.Fatalf("items after move = %+v, want RootPath=/父目录/归档", items)
	}
}

func TestListBucketsOnlyReturnsOwnUser(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1, owner2 := uuid.New(), uuid.New()
	f1 := mustFolder(t, s.Files, owner1, nil, "备份")
	f2 := mustFolder(t, s.Files, owner2, nil, "备份")
	if _, err := s.CreateBucket(context.Background(), owner1, "bucket-one", f1.ID); err != nil {
		t.Fatalf("CreateBucket(1): %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), owner2, "bucket-two", f2.ID); err != nil {
		t.Fatalf("CreateBucket(2): %v", err)
	}
	items, err := s.ListBuckets(context.Background(), owner1)
	if err != nil {
		t.Fatalf("ListBuckets: %v", err)
	}
	if len(items) != 1 || items[0].Name != "bucket-one" {
		t.Fatalf("items = %+v, want only bucket-one", items)
	}
}

func TestDeleteBucketUnbindsWithoutRequiringEmpty(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "备份")
	mustFile(t, s.Files, owner1, &folder.ID, "a.txt", 10)
	b, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := s.DeleteBucket(context.Background(), owner1, b.ID); err != nil {
		t.Fatalf("DeleteBucket: %v", err)
	}
	items, lerr := s.ListBuckets(context.Background(), owner1)
	if lerr != nil {
		t.Fatalf("ListBuckets: %v", lerr)
	}
	if len(items) != 0 {
		t.Fatalf("items = %+v, want empty after unbind", items)
	}
	// 目录和文件必须原样保留。
	if _, ferr := s.Files.GetNode(context.Background(), owner1, folder.ID); ferr != nil {
		t.Fatalf("GetNode(folder) after unbind: %v, want folder to survive", ferr)
	}
}

func TestDeleteBucketRejectsOtherOwner(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "备份")
	b, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := s.DeleteBucket(context.Background(), uuid.New(), b.ID); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestDeleteBucketRequireEmptyRejectsNonEmptyDirectory(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "备份")
	mustFile(t, s.Files, owner1, &folder.ID, "a.txt", 10)
	b, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := s.DeleteBucketRequireEmpty(context.Background(), owner1, b.ID); err == nil || err.Code != CodeBucketNotEmpty {
		t.Fatalf("err = %v, want CodeBucketNotEmpty", err)
	}
}

func TestDeleteBucketRequireEmptySucceedsOnEmptyDirectory(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "归档")
	b, err := s.CreateBucket(context.Background(), owner1, "media-archive", folder.ID)
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := s.DeleteBucketRequireEmpty(context.Background(), owner1, b.ID); err != nil {
		t.Fatalf("DeleteBucketRequireEmpty: %v", err)
	}
	items, lerr := s.ListBuckets(context.Background(), owner1)
	if lerr != nil {
		t.Fatalf("ListBuckets: %v", lerr)
	}
	if len(items) != 0 {
		t.Fatalf("items = %+v, want empty after DeleteBucketRequireEmpty", items)
	}
}

func TestGetBucketByNameFindsGlobally(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	folder := mustFolder(t, s.Files, owner1, nil, "备份")
	if _, err := s.CreateBucket(context.Background(), owner1, "backup-nas", folder.ID); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	b, found, err := s.GetBucketByName(context.Background(), "backup-nas")
	if err != nil {
		t.Fatalf("GetBucketByName: %v", err)
	}
	if !found || b.OwnerID != owner1 {
		t.Fatalf("GetBucketByName = (%+v, %v), want owner1's bucket", b, found)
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
	owner1, owner2 := uuid.New(), uuid.New()
	f1 := mustFolder(t, s.Files, owner1, nil, "备份")
	f2 := mustFolder(t, s.Files, owner2, nil, "归档")
	if _, err := s.CreateBucket(context.Background(), owner1, "backup-nas", f1.ID); err != nil {
		t.Fatalf("CreateBucket(1): %v", err)
	}
	if _, err := s.CreateBucket(context.Background(), owner2, "media-archive", f2.ID); err != nil {
		t.Fatalf("CreateBucket(2): %v", err)
	}
	roots, err := s.BucketRootFileIDs(context.Background())
	if err != nil {
		t.Fatalf("BucketRootFileIDs: %v", err)
	}
	if _, ok := roots[f1.ID]; !ok {
		t.Errorf("roots %v missing f1.ID=%s", roots, f1.ID)
	}
	if _, ok := roots[f2.ID]; !ok {
		t.Errorf("roots %v missing f2.ID=%s", roots, f2.ID)
	}
	if len(roots) != 2 {
		t.Errorf("len(roots) = %d, want 2", len(roots))
	}
}

func TestCreateBucketForProtocolCreatesNewFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	b, created, err := s.CreateBucketForProtocol(context.Background(), owner1, "new-bucket")
	if err != nil {
		t.Fatalf("CreateBucketForProtocol: %v", err)
	}
	if !created {
		t.Fatalf("created = false, want true for a brand new bucket")
	}
	node, ferr := s.Files.GetNode(context.Background(), owner1, b.RootFileID)
	if ferr != nil {
		t.Fatalf("GetNode(root): %v", ferr)
	}
	if node.Name != "new-bucket" || node.ParentID != nil {
		t.Fatalf("root node = %+v, want a top-level folder named new-bucket", node)
	}
}

func TestCreateBucketForProtocolIsIdempotentForSameOwner(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	first, created1, err := s.CreateBucketForProtocol(context.Background(), owner1, "new-bucket")
	if err != nil {
		t.Fatalf("CreateBucketForProtocol (first): %v", err)
	}
	if !created1 {
		t.Fatalf("created1 = false, want true")
	}
	second, created2, err := s.CreateBucketForProtocol(context.Background(), owner1, "new-bucket")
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
	owner1, owner2 := uuid.New(), uuid.New()
	if _, _, err := s.CreateBucketForProtocol(context.Background(), owner1, "new-bucket"); err != nil {
		t.Fatalf("CreateBucketForProtocol(owner 1): %v", err)
	}
	if _, _, err := s.CreateBucketForProtocol(context.Background(), owner2, "new-bucket"); err == nil || err.Code != CodeBucketNameTaken {
		t.Fatalf("err = %v, want CodeBucketNameTaken", err)
	}
}

func TestCreateBucketForProtocolRejectsExistingPlainFolderWithSameName(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	mustFolder(t, s.Files, owner1, nil, "existing-folder")
	if _, _, err := s.CreateBucketForProtocol(context.Background(), owner1, "existing-folder"); err == nil || err.Code != CodeBucketNameTaken {
		t.Fatalf("err = %v, want CodeBucketNameTaken", err)
	}
}

func TestCreateBucketForProtocolRejectsInvalidName(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1 := uuid.New()
	if _, _, err := s.CreateBucketForProtocol(context.Background(), owner1, "AB"); err == nil || err.Code != CodeInvalidBucketName {
		t.Fatalf("err = %v, want CodeInvalidBucketName", err)
	}
}
