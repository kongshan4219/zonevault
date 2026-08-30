// 这套 DB fixture 工具是特意从 internal/uploadcache/uploadcache_test.go 复制
// 过来的(AGENTS.md §6:各包 fixture 刻意不共用):只连一次 config.json 里的
// MySQL,每个 fixture 用自己专属的 zvtest_<pid>_<n>_ 表名前缀隔离,用前用后
// 都删掉。
package files

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"zonevault/internal/config"
	"zonevault/internal/migrate"
)

var (
	testDBOnce   sync.Once
	testDBHandle *sql.DB
	testDBSkip   string
	testDBErr    error
	prefixSeq    atomic.Uint64
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	testDBOnce.Do(func() {
		path := os.Getenv("ZONEVAULT_TEST_CONFIG")
		if path == "" {
			path = filepath.Join("..", "..", "config.json")
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the files tests", path)
			return
		}
		cfg, err := config.Load(path)
		if err != nil {
			testDBErr = err
			return
		}
		db, err := sql.Open("mysql", cfg.MySQL.DSN(true))
		if err != nil {
			testDBErr = fmt.Errorf("open mysql: %w", err)
			return
		}
		db.SetMaxOpenConns(8)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			db.Close()
			testDBErr = fmt.Errorf("connect to %s:%d/%s: %w", cfg.MySQL.Host, cfg.MySQL.Port, cfg.MySQL.Database, err)
			return
		}
		testDBHandle = db
	})
	switch {
	case testDBSkip != "":
		t.Skip(testDBSkip)
	case testDBErr != nil:
		t.Fatal(testDBErr)
	}
	return testDBHandle
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func dropPrefixed(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	ctx := testCtx(t)
	rows, err := db.QueryContext(ctx,
		"SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var doomed []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("list tables: %v", err)
		}
		if strings.HasPrefix(name, prefix) {
			doomed = append(doomed, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	for _, name := range doomed {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
}

func createFilesTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == "files" {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", "files")
	}
	ddl := strings.ReplaceAll(m.SQL, "`files`", "`"+prefix+"files`")
	if !strings.Contains(ddl, "`"+prefix+"files`") {
		t.Fatalf("could not point the files migration at %sfiles", prefix)
	}
	// CHECK 约束的名字是整个 schema 级别唯一的,不是表级别的(和
	// internal/httpapi/auth_handlers_test.go 对 chk_users_state 的处理是
	// 同一个原因),不重命名会和另一个前缀的 fixture 撞名。
	ddl = strings.ReplaceAll(ddl, "`chk_files_type`", "`"+prefix+"chk_files_type`")
	ddl = strings.ReplaceAll(ddl, "`chk_files_status`", "`"+prefix+"chk_files_status`")
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("apply files migration against %sfiles: %v", prefix, err)
	}
}

// newTestService 建好一张专属的 files 表,返回一个可直接使用的 Service。
func newTestService(t *testing.T, now time.Time) *Service {
	t.Helper()
	db := testDB(t)
	prefix := fmt.Sprintf("zvtest_%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)
	createFilesTable(t, db, prefix)
	t.Cleanup(func() { dropPrefixed(t, db, prefix) })

	return &Service{
		DB:         db,
		FilesTable: prefix + "files",
		Now:        func() time.Time { return now },
	}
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
	n, err := s.CreateFile(context.Background(), ownerID, parentID, name, size)
	if err != nil {
		t.Fatalf("CreateFile(%q): %v", name, err)
	}
	return n
}

func TestListChildrenRootStartsEmpty(t *testing.T) {
	s := newTestService(t, testEpoch)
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
	s := newTestService(t, testEpoch)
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
	s := newTestService(t, testEpoch)
	if _, err := s.CreateFolder(context.Background(), 1, nil, "   "); err == nil || err.Code != CodeInvalidRequest {
		t.Fatalf("err = %v, want CodeInvalidRequest", err)
	}
}

func TestCreateFolderRejectsDuplicateNameInSameParent(t *testing.T) {
	s := newTestService(t, testEpoch)
	mustFolder(t, s, 1, nil, "项目文档")
	if _, err := s.CreateFolder(context.Background(), 1, nil, "项目文档"); err == nil || err.Code != CodeDuplicateName {
		t.Fatalf("err = %v, want CodeDuplicateName", err)
	}
}

// TestCreateFolderRejectsDuplicateNameAtRoot 专门覆盖根目录哨兵值 0 的唯一性:
// 两个根目录下的重名文件夹必须被拦下,不能因为 DB 层用哨兵值 0 代替 NULL
// 而在唯一索引层面失效(docs/slices/10-zone-write.md §3.2)。
func TestCreateFolderRejectsDuplicateNameAtRoot(t *testing.T) {
	s := newTestService(t, testEpoch)
	mustFolder(t, s, 7, nil, "根目录同名")
	if _, err := s.CreateFolder(context.Background(), 7, nil, "根目录同名"); err == nil || err.Code != CodeDuplicateName {
		t.Fatalf("err = %v, want CodeDuplicateName at root", err)
	}
}

func TestCreateFolderAllowsSameNameForDifferentOwners(t *testing.T) {
	s := newTestService(t, testEpoch)
	mustFolder(t, s, 1, nil, "项目文档")
	if _, err := s.CreateFolder(context.Background(), 2, nil, "项目文档"); err != nil {
		t.Fatalf("owner 2 CreateFolder: %v, want success (per-owner isolation)", err)
	}
}

func TestCreateFolderRejectsMissingParent(t *testing.T) {
	s := newTestService(t, testEpoch)
	bogus := uint64(999)
	if _, err := s.CreateFolder(context.Background(), 1, &bogus, "子目录"); err == nil || err.Code != CodeParentNotFound {
		t.Fatalf("err = %v, want CodeParentNotFound", err)
	}
}

func TestCreateFolderRejectsParentBelongingToAnotherOwner(t *testing.T) {
	s := newTestService(t, testEpoch)
	other := mustFolder(t, s, 2, nil, "别人的目录")
	if _, err := s.CreateFolder(context.Background(), 1, &other.ID, "子目录"); err == nil || err.Code != CodeParentNotFound {
		t.Fatalf("err = %v, want CodeParentNotFound", err)
	}
}

func TestCreateFolderRejectsFileAsParent(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if _, err := s.CreateFolder(context.Background(), 1, &f.ID, "子目录"); err == nil || err.Code != CodeParentNotFound {
		t.Fatalf("err = %v, want CodeParentNotFound", err)
	}
}

func TestCreateFileRecordsSizeStatusAndModifiedAt(t *testing.T) {
	s := newTestService(t, testEpoch)
	n := mustFile(t, s, 1, nil, "部署手册.pdf", 2048)
	if n.SizeBytes != 2048 || n.Type != TypeFile || !n.ModifiedAt.Equal(testEpoch) {
		t.Fatalf("node = %+v, want size=2048 type=file modifiedAt=%v", n, testEpoch)
	}
	if n.Status != StatusPending {
		t.Errorf("status = %q, want pending at creation", n.Status)
	}
	if n.ContentID != nil {
		t.Errorf("contentID = %v, want nil at creation", n.ContentID)
	}
}

func TestGetRejectsFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "项目文档")
	if _, err := s.Get(context.Background(), 1, folder.ID); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound for a folder", err)
	}
}

func TestGetRejectsOtherOwnersFile(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if _, err := s.Get(context.Background(), 2, f.ID); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound across owners", err)
	}
}

func TestMoveRenameInPlace(t *testing.T) {
	s := newTestService(t, testEpoch)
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
	s := newTestService(t, testEpoch)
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

// TestMoveFolderDoesNotRewriteDescendantRows 是节点表设计要修的 bug
// (docs/slices/10-zone-write.md §3.1):移动一个非空文件夹只应该改这一行
// 自己的 parent_id,子孙节点的 id/parent_id 不应该发生任何变化。
func TestMoveFolderDoesNotRewriteDescendantRows(t *testing.T) {
	s := newTestService(t, testEpoch)
	src := mustFolder(t, s, 1, nil, "旧位置")
	dest := mustFolder(t, s, 1, nil, "新位置")
	leaf := mustFile(t, s, 1, &src.ID, "笔记.txt", 10)

	if _, err := s.Move(context.Background(), 1, src.ID, "旧位置", &dest.ID); err != nil {
		t.Fatalf("Move folder: %v", err)
	}
	got, err := s.Get(context.Background(), 1, leaf.ID)
	if err != nil {
		t.Fatalf("Get leaf after parent move: %v", err)
	}
	if got.ID != leaf.ID || got.ParentID == nil || *got.ParentID != src.ID {
		t.Fatalf("leaf = %+v, want id=%d parentId=%d unchanged", got, leaf.ID, src.ID)
	}
}

func TestMoveRejectsDuplicateNameAtTarget(t *testing.T) {
	s := newTestService(t, testEpoch)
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
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if _, err := s.Move(context.Background(), 1, f.ID, "笔记.txt", nil); err != nil {
		t.Fatalf("no-op rename: %v", err)
	}
}

func TestMoveRejectsIntoSelf(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "项目文档")
	if _, err := s.Move(context.Background(), 1, folder.ID, "项目文档", &folder.ID); err == nil || err.Code != CodeCannotMoveIntoDescendant {
		t.Fatalf("err = %v, want CodeCannotMoveIntoDescendant", err)
	}
}

func TestMoveRejectsIntoOwnDescendant(t *testing.T) {
	s := newTestService(t, testEpoch)
	parent := mustFolder(t, s, 1, nil, "项目文档")
	child := mustFolder(t, s, 1, &parent.ID, "2026-Q3")
	if _, err := s.Move(context.Background(), 1, parent.ID, "项目文档", &child.ID); err == nil || err.Code != CodeCannotMoveIntoDescendant {
		t.Fatalf("err = %v, want CodeCannotMoveIntoDescendant", err)
	}
}

func TestMoveRejectsMissingTargetParent(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	bogus := uint64(999)
	if _, err := s.Move(context.Background(), 1, f.ID, "笔记.txt", &bogus); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestMoveRejectsMissingNode(t *testing.T) {
	s := newTestService(t, testEpoch)
	if _, err := s.Move(context.Background(), 1, 999, "新名字", nil); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestDeleteFileRemovesIt(t *testing.T) {
	s := newTestService(t, testEpoch)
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
	s := newTestService(t, testEpoch)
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
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if err := s.Delete(context.Background(), 2, f.ID); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound across owners", err)
	}
	if err := s.Delete(context.Background(), 1, 999); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound for missing id", err)
	}
}

func TestMarkCommittedUpdatesStatusAndContentID(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "合同.pdf", 100)
	if err := s.MarkCommitted(context.Background(), f.ID, 42); err != nil {
		t.Fatalf("MarkCommitted: %v", err)
	}
	got, err := s.Get(context.Background(), 1, f.ID)
	if err != nil {
		t.Fatalf("Get after MarkCommitted: %v", err)
	}
	if got.Status != StatusCommitted || got.ContentID == nil || *got.ContentID != 42 {
		t.Fatalf("node = %+v, want status=committed contentID=42", got)
	}
}

func TestMarkCommittedRejectsMissingNode(t *testing.T) {
	s := newTestService(t, testEpoch)
	if err := s.MarkCommitted(context.Background(), 999, 1); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestDiscardRemovesPendingNode(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "失败文件.zip", 10)
	if err := s.Discard(context.Background(), f.ID); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if _, err := s.Get(context.Background(), 1, f.ID); err == nil {
		t.Fatalf("node still gettable after Discard")
	}
}

func TestDiscardIsSilentOnMissingNode(t *testing.T) {
	s := newTestService(t, testEpoch)
	if err := s.Discard(context.Background(), 999); err != nil {
		t.Fatalf("Discard on missing node = %v, want nil (silent)", err)
	}
}

// TestLoadAllRebuildsTreeAcrossServiceInstances 验证节点表的核心承诺:
// 一个全新的 Service(模拟重启后的新进程)对同一张 files 表跑 LoadAll,能
// 拿回完全一致的树,包括文件夹(docs/slices/10-zone-write.md §3.1)。
func TestLoadAllRebuildsTreeAcrossServiceInstances(t *testing.T) {
	s1 := newTestService(t, testEpoch)
	folder := mustFolder(t, s1, 1, nil, "项目文档")
	leaf := mustFile(t, s1, 1, &folder.ID, "会议纪要.docx", 88)
	if err := s1.MarkCommitted(context.Background(), leaf.ID, 7); err != nil {
		t.Fatalf("MarkCommitted: %v", err)
	}
	emptyFolder := mustFolder(t, s1, 1, nil, "空文件夹")

	s2 := &Service{DB: s1.DB, FilesTable: s1.FilesTable, Now: s1.Now}
	if err := s2.LoadAll(context.Background()); err != nil {
		t.Fatalf("LoadAll: %v", err)
	}

	gotFolder, err := s2.Get(context.Background(), 1, folder.ID)
	if err == nil {
		t.Fatalf("Get(folder) via Get() unexpectedly succeeded: %+v (Get only returns files)", gotFolder)
	}
	_, items, ferr := s2.ListChildren(context.Background(), 1, &folder.ID)
	if ferr != nil {
		t.Fatalf("ListChildren after LoadAll: %v", ferr)
	}
	if len(items) != 1 || items[0].ID != leaf.ID || items[0].Status != StatusCommitted || items[0].ContentID == nil || *items[0].ContentID != 7 {
		t.Fatalf("items = %+v, want the committed leaf with contentID=7", items)
	}
	_, rootItems, ferr := s2.ListChildren(context.Background(), 1, nil)
	if ferr != nil {
		t.Fatalf("ListChildren(root) after LoadAll: %v", ferr)
	}
	foundEmpty := false
	for _, it := range rootItems {
		if it.ID == emptyFolder.ID {
			foundEmpty = true
		}
	}
	if !foundEmpty {
		t.Fatalf("root items = %+v, want to include the empty folder %d (folders persist too)", rootItems, emptyFolder.ID)
	}
}

func TestVirtualPathBuildsFromRootToLeaf(t *testing.T) {
	s := newTestService(t, testEpoch)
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
	s := newTestService(t, testEpoch)
	got, ferr := s.VirtualPath(context.Background(), 1, nil, "笔记.txt")
	if ferr != nil {
		t.Fatalf("VirtualPath: %v", ferr)
	}
	if want := "/笔记.txt"; got != want {
		t.Errorf("VirtualPath = %q, want %q", got, want)
	}
}

func TestVirtualPathRejectsMissingOrOtherOwnerParent(t *testing.T) {
	s := newTestService(t, testEpoch)
	other := mustFolder(t, s, 2, nil, "别人的文件夹")

	if _, ferr := s.VirtualPath(context.Background(), 1, &other.ID, "x.txt"); ferr == nil || ferr.Code != CodeParentNotFound {
		t.Errorf("VirtualPath(other owner's folder) = %v, want CodeParentNotFound", ferr)
	}
	missing := other.ID + 999
	if _, ferr := s.VirtualPath(context.Background(), 1, &missing, "x.txt"); ferr == nil || ferr.Code != CodeParentNotFound {
		t.Errorf("VirtualPath(missing folder) = %v, want CodeParentNotFound", ferr)
	}
}

func TestStatsCountsFilesByStatusIgnoringFolders(t *testing.T) {
	s := newTestService(t, testEpoch)
	mustFolder(t, s, 1, nil, "文件夹") // 文件夹不计入 Stats

	committed := mustFile(t, s, 1, nil, "已写入.pdf", 100)
	if err := s.MarkCommitted(context.Background(), committed.ID, 1); err != nil {
		t.Fatalf("MarkCommitted: %v", err)
	}
	mustFile(t, s, 1, nil, "待写入.pdf", 40)       // 保持 pending
	mustFile(t, s, 2, nil, "另一个用户的待写入.pdf", 10) // 跨用户也要计入,Stats 是全局聚合

	st := s.Stats(context.Background())
	if st.Total != 3 || st.Committed != 1 || st.Pending != 2 {
		t.Fatalf("Stats = %+v, want Total=3 Committed=1 Pending=2", st)
	}
	if st.LogicalBytes != 100 {
		t.Fatalf("LogicalBytes = %d, want 100 (only the committed file counts)", st.LogicalBytes)
	}
}

func TestStatsOnEmptyService(t *testing.T) {
	s := newTestService(t, testEpoch)
	st := s.Stats(context.Background())
	if st.Total != 0 || st.Committed != 0 || st.Pending != 0 || st.LogicalBytes != 0 {
		t.Fatalf("Stats on empty service = %+v, want all zero", st)
	}
}
