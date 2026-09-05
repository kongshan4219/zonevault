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

	// docs/slices/16-defer-file-commit.md §5.2:0011 是紧接着的一条独立
	// ALTER 迁移(删 status 列),同样按前缀改写表名/约束名后原样重放一遍,
	// 保证这个包的 fixture 表形状和正式表完全一致。
	var drop migrate.Migration
	var dropFound bool
	for _, cand := range source {
		if cand.Name == "files_drop_status" {
			drop, dropFound = cand, true
			break
		}
	}
	if !dropFound {
		t.Fatalf("embedded migration %q not found", "files_drop_status")
	}
	dropDDL := strings.ReplaceAll(drop.SQL, "`files`", "`"+prefix+"files`")
	dropDDL = strings.ReplaceAll(dropDDL, "`chk_files_status`", "`"+prefix+"chk_files_status`")
	if _, err := db.ExecContext(ctx, dropDDL); err != nil {
		t.Fatalf("apply files_drop_status migration against %sfiles: %v", prefix, err)
	}

	// docs/slices/23-recycle-bin.md §5:0013 加 deleted_at + active_name 生成列
	// + 唯一键替换,0015 又把这些撤掉换成回收站第二版设计(见
	// createTrashedFilesTable)。两条都按前缀改写后原样重放,保证 fixture
	// 表经历和正式表完全一样的 DDL 序列,不是直接跳过去只建最终形状——这样
	// 才能验证 0015 在一张已经跑过 0013 的表上能正常生效(和真实升级路径
	// 一致)。
	var addDeletedAt migrate.Migration
	var addDeletedAtFound bool
	for _, cand := range source {
		if cand.Name == "files_add_deleted_at" {
			addDeletedAt, addDeletedAtFound = cand, true
			break
		}
	}
	if !addDeletedAtFound {
		t.Fatalf("embedded migration %q not found", "files_add_deleted_at")
	}
	// 唯一键名字是表级别命名空间(和 chk_files_type/chk_files_status 那种
	// schema 级别的 CHECK 约束名不同),不需要按前缀改写。
	addDeletedAtDDL := strings.ReplaceAll(addDeletedAt.SQL, "`files`", "`"+prefix+"files`")
	if _, err := db.ExecContext(ctx, addDeletedAtDDL); err != nil {
		t.Fatalf("apply files_add_deleted_at migration against %sfiles: %v", prefix, err)
	}

	var dropSoftDelete migrate.Migration
	var dropSoftDeleteFound bool
	for _, cand := range source {
		if cand.Name == "files_drop_soft_delete" {
			dropSoftDelete, dropSoftDeleteFound = cand, true
			break
		}
	}
	if !dropSoftDeleteFound {
		t.Fatalf("embedded migration %q not found", "files_drop_soft_delete")
	}
	dropSoftDeleteDDL := strings.ReplaceAll(dropSoftDelete.SQL, "`files`", "`"+prefix+"files`")
	if _, err := db.ExecContext(ctx, dropSoftDeleteDDL); err != nil {
		t.Fatalf("apply files_drop_soft_delete migration against %sfiles: %v", prefix, err)
	}

	// docs/slices/29-public-file-links.md §5:0021 加 is_public 列,同样按前缀
	// 改写后原样重放一遍。
	var addIsPublic migrate.Migration
	var addIsPublicFound bool
	for _, cand := range source {
		if cand.Name == "files_add_is_public" {
			addIsPublic, addIsPublicFound = cand, true
			break
		}
	}
	if !addIsPublicFound {
		t.Fatalf("embedded migration %q not found", "files_add_is_public")
	}
	addIsPublicDDL := strings.ReplaceAll(addIsPublic.SQL, "`files`", "`"+prefix+"files`")
	if _, err := db.ExecContext(ctx, addIsPublicDDL); err != nil {
		t.Fatalf("apply files_add_is_public migration against %sfiles: %v", prefix, err)
	}
}

// createTrashedFilesTable 建好一张专属的 trashed_files 表(docs/slices/
// 23-recycle-bin.md §5 第二版设计),和 createFilesTable 同一套前缀改写思路。
func createTrashedFilesTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == "trashed_files" {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", "trashed_files")
	}
	ddl := strings.ReplaceAll(m.SQL, "`trashed_files`", "`"+prefix+"trashed_files`")
	if !strings.Contains(ddl, "`"+prefix+"trashed_files`") {
		t.Fatalf("could not point the trashed_files migration at %strashed_files", prefix)
	}
	ddl = strings.ReplaceAll(ddl, "`chk_trashed_files_entry_type`", "`"+prefix+"chk_trashed_files_entry_type`")
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("apply trashed_files migration against %strashed_files: %v", prefix, err)
	}
}

// newTestService 建好一张专属的 files 表和 trashed_files 表,返回一个可直接
// 使用的 Service。
func newTestService(t *testing.T, now time.Time) *Service {
	t.Helper()
	db := testDB(t)
	prefix := fmt.Sprintf("zvtest_%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)
	createFilesTable(t, db, prefix)
	createTrashedFilesTable(t, db, prefix)
	t.Cleanup(func() { dropPrefixed(t, db, prefix) })

	return &Service{
		DB:         db,
		FilesTable: prefix + "files",
		TrashTable: prefix + "trashed_files",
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

// mustFile 用一个固定的占位 contentID(1)创建文件节点——大多数测试只关心
// "这个文件存在",不关心具体的内容账本 id,需要特定 contentID 的测试直接调用
// s.CreateFile。
func mustFile(t *testing.T, s *Service, ownerID uint64, parentID *uint64, name string, size int64) Node {
	t.Helper()
	n, err := s.CreateFile(context.Background(), ownerID, parentID, name, size, 1)
	if err != nil {
		t.Fatalf("CreateFile(%q): %v", name, err)
	}
	return n
}

func TestListChildrenRootStartsEmpty(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder, items, _, err := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{})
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

	_, items, _, err := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{})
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

func TestCreateFileRecordsSizeContentIDAndModifiedAt(t *testing.T) {
	s := newTestService(t, testEpoch)
	n, err := s.CreateFile(context.Background(), 1, nil, "部署手册.pdf", 2048, 99)
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if n.SizeBytes != 2048 || n.Type != TypeFile || !n.ModifiedAt.Equal(testEpoch) {
		t.Fatalf("node = %+v, want size=2048 type=file modifiedAt=%v", n, testEpoch)
	}
	if n.ContentID == nil || *n.ContentID != 99 {
		t.Errorf("contentID = %v, want 99 at creation", n.ContentID)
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
	_, items, _, _ := s.ListChildren(context.Background(), 1, &dest.ID, ListChildrenParams{})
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
	_, items, _, _ := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{})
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
	_, rootItems, _, _ := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{})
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

func TestBatchMoveRejectsEmptyIDs(t *testing.T) {
	s := newTestService(t, testEpoch)
	if _, err := s.BatchMove(context.Background(), 1, nil, nil); err == nil || err.Code != CodeInvalidRequest {
		t.Fatalf("err = %v, want CodeInvalidRequest", err)
	}
}

func TestBatchMoveMovesAllIntoSameTarget(t *testing.T) {
	s := newTestService(t, testEpoch)
	dest := mustFolder(t, s, 1, nil, "备份")
	a := mustFile(t, s, 1, nil, "笔记A.txt", 10)
	b := mustFile(t, s, 1, nil, "笔记B.txt", 20)
	moved := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return moved }

	nodes, err := s.BatchMove(context.Background(), 1, []uint64{a.ID, b.ID}, &dest.ID)
	if err != nil {
		t.Fatalf("BatchMove: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("nodes = %+v, want 2", nodes)
	}
	for _, n := range nodes {
		if n.ParentID == nil || *n.ParentID != dest.ID || !n.ModifiedAt.Equal(moved) {
			t.Fatalf("node = %+v, want parentId=%d modifiedAt=%v", n, dest.ID, moved)
		}
	}
	_, items, _, _ := s.ListChildren(context.Background(), 1, &dest.ID, ListChildrenParams{})
	if len(items) != 2 {
		t.Fatalf("items under dest = %+v, want 2", items)
	}
}

// TestBatchMoveIsAllOrNothing 验证 §4.1 的"全部合法才生效"承诺:批次里一项
// 因为重名失败,已经检查通过的其它项也不应该被移动。
func TestBatchMoveIsAllOrNothingOnDuplicateName(t *testing.T) {
	s := newTestService(t, testEpoch)
	dest := mustFolder(t, s, 1, nil, "备份")
	mustFile(t, s, 1, &dest.ID, "笔记B.txt", 5)
	a := mustFile(t, s, 1, nil, "笔记A.txt", 10)
	b := mustFile(t, s, 1, nil, "笔记B.txt", 20)

	_, err := s.BatchMove(context.Background(), 1, []uint64{a.ID, b.ID}, &dest.ID)
	if err == nil || err.Code != CodeDuplicateName {
		t.Fatalf("err = %v, want CodeDuplicateName", err)
	}
	if err.ConflictName != "笔记B.txt" {
		t.Fatalf("ConflictName = %q, want 笔记B.txt", err.ConflictName)
	}
	got, getErr := s.Get(context.Background(), 1, a.ID)
	if getErr != nil {
		t.Fatalf("Get a after failed batch move: %v", getErr)
	}
	if got.ParentID != nil {
		t.Fatalf("a.ParentID = %v, want unchanged nil (batch move must not partially apply)", got.ParentID)
	}
}

func TestBatchMoveRejectsIntoOwnDescendant(t *testing.T) {
	s := newTestService(t, testEpoch)
	parent := mustFolder(t, s, 1, nil, "项目文档")
	child := mustFolder(t, s, 1, &parent.ID, "2026-Q3")
	if _, err := s.BatchMove(context.Background(), 1, []uint64{parent.ID}, &child.ID); err == nil || err.Code != CodeCannotMoveIntoDescendant {
		t.Fatalf("err = %v, want CodeCannotMoveIntoDescendant", err)
	}
}

func TestBatchMoveRejectsMissingNode(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if _, err := s.BatchMove(context.Background(), 1, []uint64{f.ID, 999}, nil); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestBatchMoveRejectsMissingTargetParent(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	bogus := uint64(999)
	if _, err := s.BatchMove(context.Background(), 1, []uint64{f.ID}, &bogus); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestBatchDeleteRejectsEmptyIDs(t *testing.T) {
	s := newTestService(t, testEpoch)
	if err := s.BatchDelete(context.Background(), 1, nil); err == nil || err.Code != CodeInvalidRequest {
		t.Fatalf("err = %v, want CodeInvalidRequest", err)
	}
}

func TestBatchDeleteRemovesEachTargetRecursively(t *testing.T) {
	s := newTestService(t, testEpoch)
	parent := mustFolder(t, s, 1, nil, "项目文档")
	child := mustFile(t, s, 1, &parent.ID, "会议纪要.docx", 88)
	lone := mustFile(t, s, 1, nil, "笔记.txt", 10)

	if err := s.BatchDelete(context.Background(), 1, []uint64{parent.ID, lone.ID}); err != nil {
		t.Fatalf("BatchDelete: %v", err)
	}
	for _, id := range []uint64{parent.ID, child.ID, lone.ID} {
		if _, err := s.Get(context.Background(), 1, id); err == nil {
			t.Errorf("node %d still gettable as file after batch delete", id)
		}
	}
}

// TestBatchDeleteIgnoresMissingAndForeignIDs 验证 §4.2 的幂等承诺:不存在
// 或不属于当前用户的 id 静默跳过,不影响其余合法项被删除。
func TestBatchDeleteIgnoresMissingAndForeignIDs(t *testing.T) {
	s := newTestService(t, testEpoch)
	mine := mustFile(t, s, 1, nil, "笔记.txt", 10)
	other := mustFile(t, s, 2, nil, "别人的.txt", 5)

	if err := s.BatchDelete(context.Background(), 1, []uint64{mine.ID, other.ID, 999}); err != nil {
		t.Fatalf("BatchDelete: %v", err)
	}
	if _, err := s.Get(context.Background(), 1, mine.ID); err == nil {
		t.Fatalf("mine still gettable after batch delete")
	}
	if _, err := s.Get(context.Background(), 2, other.ID); err != nil {
		t.Fatalf("other owner's file should be untouched: %v", err)
	}
}

// TestLoadAllRebuildsTreeAcrossServiceInstances 验证节点表的核心承诺:
// 一个全新的 Service(模拟重启后的新进程)对同一张 files 表跑 LoadAll,能
// 拿回完全一致的树,包括文件夹(docs/slices/10-zone-write.md §3.1)。
func TestLoadAllRebuildsTreeAcrossServiceInstances(t *testing.T) {
	s1 := newTestService(t, testEpoch)
	folder := mustFolder(t, s1, 1, nil, "项目文档")
	leaf, cerr := s1.CreateFile(context.Background(), 1, &folder.ID, "会议纪要.docx", 88, 7)
	if cerr != nil {
		t.Fatalf("CreateFile: %v", cerr)
	}
	emptyFolder := mustFolder(t, s1, 1, nil, "空文件夹")

	s2 := &Service{DB: s1.DB, FilesTable: s1.FilesTable, TrashTable: s1.TrashTable, Now: s1.Now}
	if err := s2.LoadAll(context.Background()); err != nil {
		t.Fatalf("LoadAll: %v", err)
	}

	gotFolder, err := s2.Get(context.Background(), 1, folder.ID)
	if err == nil {
		t.Fatalf("Get(folder) via Get() unexpectedly succeeded: %+v (Get only returns files)", gotFolder)
	}
	_, items, _, ferr := s2.ListChildren(context.Background(), 1, &folder.ID, ListChildrenParams{})
	if ferr != nil {
		t.Fatalf("ListChildren after LoadAll: %v", ferr)
	}
	if len(items) != 1 || items[0].ID != leaf.ID || items[0].ContentID == nil || *items[0].ContentID != 7 {
		t.Fatalf("items = %+v, want the leaf with contentID=7", items)
	}
	_, rootItems, _, ferr := s2.ListChildren(context.Background(), 1, nil, ListChildrenParams{})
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

	got, ferr := s.TargetAvailable(context.Background(), 1, &receipts.ID, "9月.pdf")
	if ferr != nil {
		t.Fatalf("TargetAvailable: %v", ferr)
	}
	if want := "/文档/收据/9月.pdf"; got != want {
		t.Errorf("TargetAvailable = %q, want %q", got, want)
	}
}

func TestVirtualPathAtRoot(t *testing.T) {
	s := newTestService(t, testEpoch)
	got, ferr := s.TargetAvailable(context.Background(), 1, nil, "笔记.txt")
	if ferr != nil {
		t.Fatalf("TargetAvailable: %v", ferr)
	}
	if want := "/笔记.txt"; got != want {
		t.Errorf("TargetAvailable = %q, want %q", got, want)
	}
}

func TestVirtualPathRejectsMissingOrOtherOwnerParent(t *testing.T) {
	s := newTestService(t, testEpoch)
	other := mustFolder(t, s, 2, nil, "别人的文件夹")

	if _, ferr := s.TargetAvailable(context.Background(), 1, &other.ID, "x.txt"); ferr == nil || ferr.Code != CodeParentNotFound {
		t.Errorf("TargetAvailable(other owner's folder) = %v, want CodeParentNotFound", ferr)
	}
	missing := other.ID + 999
	if _, ferr := s.TargetAvailable(context.Background(), 1, &missing, "x.txt"); ferr == nil || ferr.Code != CodeParentNotFound {
		t.Errorf("TargetAvailable(missing folder) = %v, want CodeParentNotFound", ferr)
	}
}

// TestTargetAvailableRejectsExistingName 覆盖 docs/slices/
// 16-defer-file-commit.md §3.2 新增的行为:TargetAvailable 现在自己做同名
// 校验(切片 10 的 VirtualPath 从不做这件事,靠上传时同步的 CreateFile 兜底;
// 现在 CreateFile 挪到了 worker 阶段,前置校验必须自己补上)。
func TestTargetAvailableRejectsExistingName(t *testing.T) {
	s := newTestService(t, testEpoch)
	mustFile(t, s, 1, nil, "笔记.txt", 10)
	if _, ferr := s.TargetAvailable(context.Background(), 1, nil, "笔记.txt"); ferr == nil || ferr.Code != CodeDuplicateName {
		t.Fatalf("err = %v, want CodeDuplicateName", ferr)
	}
}

func TestResolvePathFindsParentAndName(t *testing.T) {
	s := newTestService(t, testEpoch)
	docs := mustFolder(t, s, 1, nil, "文档")
	receipts := mustFolder(t, s, 1, &docs.ID, "收据")

	parentID, name, ferr := s.ResolvePath(context.Background(), 1, "/文档/收据/9月.pdf")
	if ferr != nil {
		t.Fatalf("ResolvePath: %v", ferr)
	}
	if parentID == nil || *parentID != receipts.ID || name != "9月.pdf" {
		t.Fatalf("ResolvePath = (%v, %q), want (%d, \"9月.pdf\")", parentID, name, receipts.ID)
	}
}

func TestResolvePathAtRoot(t *testing.T) {
	s := newTestService(t, testEpoch)
	parentID, name, ferr := s.ResolvePath(context.Background(), 1, "/笔记.txt")
	if ferr != nil {
		t.Fatalf("ResolvePath: %v", ferr)
	}
	if parentID != nil || name != "笔记.txt" {
		t.Fatalf("ResolvePath = (%v, %q), want (nil, \"笔记.txt\")", parentID, name)
	}
}

// TestResolvePathRejectsMissingFolder 覆盖 worker 落地时的真实竞态:用户在
// worker 处理这一行任务之前删除了目标文件夹(docs/slices/
// 16-defer-file-commit.md §3.3)。
func TestResolvePathRejectsMissingFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	if _, _, ferr := s.ResolvePath(context.Background(), 1, "/已删除的文件夹/x.txt"); ferr == nil || ferr.Code != CodeParentNotFound {
		t.Fatalf("err = %v, want CodeParentNotFound", ferr)
	}
}

func TestStatsCountsFilesIgnoringFolders(t *testing.T) {
	s := newTestService(t, testEpoch)
	mustFolder(t, s, 1, nil, "文件夹") // 文件夹不计入 Stats

	mustFile(t, s, 1, nil, "文件一.pdf", 100)
	mustFile(t, s, 1, nil, "文件二.pdf", 40)
	mustFile(t, s, 2, nil, "另一个用户的文件.pdf", 10) // 跨用户也要计入,Stats 是全局聚合

	st := s.Stats(context.Background())
	if st.Total != 3 {
		t.Fatalf("Stats = %+v, want Total=3", st)
	}
	if st.LogicalBytes != 150 {
		t.Fatalf("LogicalBytes = %d, want 150 (100+40+10)", st.LogicalBytes)
	}
}

func TestStatsOnEmptyService(t *testing.T) {
	s := newTestService(t, testEpoch)
	st := s.Stats(context.Background())
	if st.Total != 0 || st.LogicalBytes != 0 {
		t.Fatalf("Stats on empty service = %+v, want all zero", st)
	}
}

// ---- docs/slices/20-file-list-pagination.md §4/§5:ListChildren 分页 ----

func TestListChildrenNoPageSizeReturnsAllUnpaginated(t *testing.T) {
	s := newTestService(t, testEpoch)
	for i := 0; i < 5; i++ {
		mustFile(t, s, 1, nil, fmt.Sprintf("文件-%02d.txt", i), 1)
	}

	_, items, total, ferr := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{})
	if ferr != nil {
		t.Fatalf("ListChildren: %v", ferr)
	}
	if len(items) != 5 || total != 5 {
		t.Fatalf("items = %d, total = %d, want 5/5", len(items), total)
	}

	// Page 单独传、PageSize 仍然缺省(<=0)时也不分页——只有显式传了
	// PageSize 才会分页,这是 uploadLanded 等零改动调用点的兼容前提。
	_, items, total, ferr = s.ListChildren(context.Background(), 1, nil, ListChildrenParams{Page: 3})
	if ferr != nil {
		t.Fatalf("ListChildren: %v", ferr)
	}
	if len(items) != 5 || total != 5 {
		t.Fatalf("items = %d, total = %d, want 5/5 even with Page=3 set", len(items), total)
	}
}

func TestListChildrenPaginatesAndClampsPageSize(t *testing.T) {
	s := newTestService(t, testEpoch)
	for i := 0; i < 5; i++ {
		mustFile(t, s, 1, nil, fmt.Sprintf("文件-%02d.txt", i), 1)
	}

	_, page1, total, ferr := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{Page: 1, PageSize: 2})
	if ferr != nil {
		t.Fatalf("ListChildren page1: %v", ferr)
	}
	if total != 5 || len(page1) != 2 || page1[0].Name != "文件-00.txt" || page1[1].Name != "文件-01.txt" {
		t.Fatalf("page1 = %+v, total = %d, want [文件-00.txt 文件-01.txt]/5", page1, total)
	}

	_, page3, total, ferr := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{Page: 3, PageSize: 2})
	if ferr != nil {
		t.Fatalf("ListChildren page3: %v", ferr)
	}
	if total != 5 || len(page3) != 1 || page3[0].Name != "文件-04.txt" {
		t.Fatalf("page3(最后一页,不满) = %+v, total = %d, want [文件-04.txt]/5", page3, total)
	}

	_, page4, total, ferr := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{Page: 4, PageSize: 2})
	if ferr != nil {
		t.Fatalf("ListChildren page4: %v", ferr)
	}
	if total != 5 || len(page4) != 0 {
		t.Fatalf("page4(超出末页) = %+v, total = %d, want []/5", page4, total)
	}

	// Page <= 0 按 1 处理。
	_, pageZero, _, ferr := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{Page: 0, PageSize: 2})
	if ferr != nil {
		t.Fatalf("ListChildren page0: %v", ferr)
	}
	if len(pageZero) != 2 || pageZero[0].Name != "文件-00.txt" {
		t.Fatalf("page0 = %+v, want same as page1", pageZero)
	}

	// PageSize 超过上限时静默截断到 maxChildrenPageSize,不报错。
	_, allByHugePageSize, total, ferr := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{Page: 1, PageSize: 10_000})
	if ferr != nil {
		t.Fatalf("ListChildren huge pageSize: %v", ferr)
	}
	if total != 5 || len(allByHugePageSize) != 5 {
		t.Fatalf("huge pageSize = %d items, total = %d, want 5/5 (只有 5 条,截断到 200 之后仍然全拿到)", len(allByHugePageSize), total)
	}
}

func TestListChildrenPaginationSortsFoldersFirst(t *testing.T) {
	s := newTestService(t, testEpoch)
	mustFile(t, s, 1, nil, "a-文件.txt", 1)
	mustFolder(t, s, 1, nil, "z-文件夹")

	_, page1, total, ferr := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{Page: 1, PageSize: 1})
	if ferr != nil {
		t.Fatalf("ListChildren: %v", ferr)
	}
	if total != 2 || len(page1) != 1 || page1[0].Type != TypeFolder {
		t.Fatalf("page1 = %+v, total = %d, want 文件夹在前", page1, total)
	}
}

// ---- docs/slices/23-recycle-bin.md §4/§5 第二版设计:trashed_files 独立表、
// 回收站列表、还原、彻底删除 ----

// TestDeleteRemovesFromFilesTableAllowsImmediateSameNameReuse 验证删除的核心
// 承诺:节点从 files 表物理移除,原位置可以立刻新建同名文件,同时旧内容能在
// 回收站里按原 id 当作 batch_id 找到。
func TestDeleteRemovesFromFilesTableAllowsImmediateSameNameReuse(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if err := s.Delete(context.Background(), 1, f.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Get(context.Background(), 1, f.ID); err == nil {
		t.Fatalf("deleted file still gettable")
	}
	if _, ok := s.findOwned(1, f.ID); ok {
		t.Fatalf("deleted file should be physically gone from files table")
	}

	recreated, cerr := s.CreateFile(context.Background(), 1, nil, "笔记.txt", 20, 1)
	if cerr != nil {
		t.Fatalf("recreate same name after delete: %v", cerr)
	}
	if recreated.ID == f.ID {
		t.Fatalf("recreated should be a new row, got same id %d", recreated.ID)
	}

	items, total, ferr := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if ferr != nil {
		t.Fatalf("ListTrash: %v", ferr)
	}
	if total != 1 || len(items) != 1 || items[0].ID != f.ID || items[0].Type != TypeFile {
		t.Fatalf("trash items = %+v, total = %d, want the original file as batch id %d", items, total, f.ID)
	}
}

// TestDeleteEmptyFolderLeavesNoTrashTrace 验证方案第二版接受的代价:递归下来
// 一个文件都没有的文件夹被删除时,files 表里照样物理清空,但不产生任何
// trashed_files 行——回收站里看不到它,也无法还原。
func TestDeleteEmptyFolderLeavesNoTrashTrace(t *testing.T) {
	s := newTestService(t, testEpoch)
	empty := mustFolder(t, s, 1, nil, "空文件夹")
	if err := s.Delete(context.Background(), 1, empty.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := s.findOwned(1, empty.ID); ok {
		t.Fatalf("empty folder should be physically gone from files table")
	}
	_, total, ferr := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if ferr != nil {
		t.Fatalf("ListTrash: %v", ferr)
	}
	if total != 0 {
		t.Fatalf("trash total = %d, want 0 (empty folder leaves no trace)", total)
	}
}

// TestDeleteFolderRecursivelyFlattensFilesIntoOneTrashEntry 验证删除一个非空
// 文件夹时,子树里的文件各自写一行 trashed_files,但共享同一个 batch_id
// (=文件夹原来的 id),前台按 batch_id 分组只会看到一条"文件夹"条目。
func TestDeleteFolderRecursivelyFlattensFilesIntoOneTrashEntry(t *testing.T) {
	s := newTestService(t, testEpoch)
	parent := mustFolder(t, s, 1, nil, "项目文档")
	child := mustFolder(t, s, 1, &parent.ID, "2026-Q3")
	leaf := mustFile(t, s, 1, &child.ID, "会议纪要.docx", 88)

	if err := s.Delete(context.Background(), 1, parent.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, id := range []uint64{parent.ID, child.ID, leaf.ID} {
		if _, ok := s.findOwned(1, id); ok {
			t.Errorf("node %d still present in files table after recursive delete", id)
		}
	}
	items, total, ferr := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if ferr != nil {
		t.Fatalf("ListTrash: %v", ferr)
	}
	if total != 1 || len(items) != 1 {
		t.Fatalf("trash items = %+v, total = %d, want a single merged folder entry", items, total)
	}
	if items[0].ID != parent.ID || items[0].Type != TypeFolder || items[0].Name != "项目文档" || items[0].SizeBytes != 88 {
		t.Fatalf("trash entry = %+v, want batch id %d, folder 项目文档, 88 bytes", items[0], parent.ID)
	}
}

// TestRestoreRecreatesFolderStructureFromFullPath 验证还原按 trashed_files
// 存下来的 full_path 在 files 表里重新建出目录结构,不是复用原来的行——原
// 目录已经被物理清空,新建的节点必然是新 id。
func TestRestoreRecreatesFolderStructureFromFullPath(t *testing.T) {
	s := newTestService(t, testEpoch)
	parent := mustFolder(t, s, 1, nil, "项目文档")
	child := mustFolder(t, s, 1, &parent.ID, "2026-Q3")
	leaf := mustFile(t, s, 1, &child.ID, "会议纪要.docx", 88)
	if err := s.Delete(context.Background(), 1, parent.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	restored := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return restored }
	nodes, rerr := s.Restore(context.Background(), 1, []uint64{parent.ID})
	if rerr != nil {
		t.Fatalf("Restore: %v", rerr)
	}
	if len(nodes) != 1 || nodes[0].Type != TypeFolder || nodes[0].Name != "项目文档" || nodes[0].ParentID != nil {
		t.Fatalf("restored representative = %+v, want a root-level folder named 项目文档", nodes)
	}

	_, rootItems, _, err := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{})
	if err != nil {
		t.Fatalf("ListChildren root: %v", err)
	}
	var newParent *Node
	for i := range rootItems {
		if rootItems[i].Name == "项目文档" {
			newParent = &rootItems[i]
		}
	}
	if newParent == nil {
		t.Fatalf("root items = %+v, want a recreated 项目文档 folder", rootItems)
	}
	if newParent.ID == parent.ID {
		t.Fatalf("recreated folder should be a new row, got the original id %d", parent.ID)
	}
	_, childItems, _, err := s.ListChildren(context.Background(), 1, &newParent.ID, ListChildrenParams{})
	if err != nil {
		t.Fatalf("ListChildren new parent: %v", err)
	}
	if len(childItems) != 1 || childItems[0].Name != "2026-Q3" || childItems[0].Type != TypeFolder {
		t.Fatalf("children of recreated 项目文档 = %+v, want a single 2026-Q3 folder", childItems)
	}
	_, leafItems, _, err := s.ListChildren(context.Background(), 1, &childItems[0].ID, ListChildrenParams{})
	if err != nil {
		t.Fatalf("ListChildren new child: %v", err)
	}
	if len(leafItems) != 1 || leafItems[0].Name != leaf.Name || leafItems[0].SizeBytes != 88 {
		t.Fatalf("children of recreated 2026-Q3 = %+v, want 会议纪要.docx/88 bytes", leafItems)
	}

	_, total, _ := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if total != 0 {
		t.Fatalf("trash total = %d, want 0 after restoring the only item", total)
	}
}

// TestRestoreRecreatesMissingAncestorFoldersAcrossMultipleLevels 验证祖先目录
// 即使已经先于要还原的文件被(空壳)删除、彻底从 files 表消失,还原时依然能
// 从 full_path 逐级重建出多层目录,不要求任何一级祖先当前存活。
func TestRestoreRecreatesMissingAncestorFoldersAcrossMultipleLevels(t *testing.T) {
	s := newTestService(t, testEpoch)
	top := mustFolder(t, s, 1, nil, "顶层目录")
	mid := mustFolder(t, s, 1, &top.ID, "中间目录")
	leaf := mustFile(t, s, 1, &mid.ID, "旧笔记.txt", 10)

	if err := s.Delete(context.Background(), 1, leaf.ID); err != nil {
		t.Fatalf("Delete leaf: %v", err)
	}
	// mid、top 依次删除时都已经不再有任何存活文件,各自不产生 trashed_files
	// 行,直接从 files 表彻底消失——还原 leaf 时不能指望它们还在。
	if err := s.Delete(context.Background(), 1, mid.ID); err != nil {
		t.Fatalf("Delete mid: %v", err)
	}
	if err := s.Delete(context.Background(), 1, top.ID); err != nil {
		t.Fatalf("Delete top: %v", err)
	}
	if _, ok := s.findOwned(1, top.ID); ok {
		t.Fatalf("top should be physically gone before restore")
	}
	if _, ok := s.findOwned(1, mid.ID); ok {
		t.Fatalf("mid should be physically gone before restore")
	}

	nodes, rerr := s.Restore(context.Background(), 1, []uint64{leaf.ID})
	if rerr != nil {
		t.Fatalf("Restore: %v", rerr)
	}
	if len(nodes) != 1 || nodes[0].Type != TypeFile || nodes[0].Name != "旧笔记.txt" {
		t.Fatalf("restored representative = %+v, want the file itself", nodes)
	}

	_, topItems, _, err := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{})
	if err != nil {
		t.Fatalf("ListChildren root: %v", err)
	}
	if len(topItems) != 1 || topItems[0].Name != "顶层目录" || topItems[0].Type != TypeFolder {
		t.Fatalf("root items = %+v, want a single recreated 顶层目录", topItems)
	}
	_, midItems, _, err := s.ListChildren(context.Background(), 1, &topItems[0].ID, ListChildrenParams{})
	if err != nil {
		t.Fatalf("ListChildren 顶层目录: %v", err)
	}
	if len(midItems) != 1 || midItems[0].Name != "中间目录" || midItems[0].Type != TypeFolder {
		t.Fatalf("children of 顶层目录 = %+v, want a single recreated 中间目录", midItems)
	}
	_, leafItems, _, err := s.ListChildren(context.Background(), 1, &midItems[0].ID, ListChildrenParams{})
	if err != nil {
		t.Fatalf("ListChildren 中间目录: %v", err)
	}
	if len(leafItems) != 1 || leafItems[0].Name != "旧笔记.txt" {
		t.Fatalf("children of 中间目录 = %+v, want 旧笔记.txt", leafItems)
	}
}

// TestRestoreReusesSharedAncestorFolderAcrossBatches 验证同一次 Restore 调用
// 里,多个 batch 共享同一段祖先路径时,这段祖先目录只会被创建一次,不会
// 重复建出好几个同名文件夹。
func TestRestoreReusesSharedAncestorFolderAcrossBatches(t *testing.T) {
	s := newTestService(t, testEpoch)
	shared := mustFolder(t, s, 1, nil, "共享目录")
	a := mustFile(t, s, 1, &shared.ID, "A.txt", 5)
	b := mustFile(t, s, 1, &shared.ID, "B.txt", 7)

	if err := s.Delete(context.Background(), 1, a.ID); err != nil {
		t.Fatalf("Delete a: %v", err)
	}
	if err := s.Delete(context.Background(), 1, b.ID); err != nil {
		t.Fatalf("Delete b: %v", err)
	}
	// 两个文件都已独立删除,共享目录现在没有任何存活子节点,顺带删除它本身
	// (不产生 trashed_files 行,直接从 files 表消失)。
	if err := s.Delete(context.Background(), 1, shared.ID); err != nil {
		t.Fatalf("Delete shared: %v", err)
	}

	nodes, rerr := s.Restore(context.Background(), 1, []uint64{a.ID, b.ID})
	if rerr != nil {
		t.Fatalf("Restore: %v", rerr)
	}
	if len(nodes) != 2 {
		t.Fatalf("restored = %+v, want 2 representatives", nodes)
	}

	_, rootItems, _, err := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{})
	if err != nil {
		t.Fatalf("ListChildren root: %v", err)
	}
	if len(rootItems) != 1 || rootItems[0].Name != "共享目录" || rootItems[0].Type != TypeFolder {
		t.Fatalf("root items = %+v, want exactly one recreated 共享目录 folder", rootItems)
	}
	_, children, _, err := s.ListChildren(context.Background(), 1, &rootItems[0].ID, ListChildrenParams{})
	if err != nil {
		t.Fatalf("ListChildren 共享目录: %v", err)
	}
	if len(children) != 2 {
		t.Fatalf("children of 共享目录 = %+v, want both A.txt and B.txt under the single recreated folder", children)
	}
}

// TestRestoreIsAllOrNothingOnDuplicateName 验证还原撞上原位置新建的同名项时
// 整批都不生效(类比 BatchMove),已经在事务里成功插入的行也要跟着回滚。
func TestRestoreIsAllOrNothingOnDuplicateName(t *testing.T) {
	s := newTestService(t, testEpoch)
	a := mustFile(t, s, 1, nil, "笔记A.txt", 10)
	b := mustFile(t, s, 1, nil, "笔记B.txt", 20)
	if err := s.BatchDelete(context.Background(), 1, []uint64{a.ID, b.ID}); err != nil {
		t.Fatalf("BatchDelete: %v", err)
	}
	// 笔记B.txt 删除之后,原位置又冒出一个同名的新文件。
	mustFile(t, s, 1, nil, "笔记B.txt", 99)

	_, rerr := s.Restore(context.Background(), 1, []uint64{a.ID, b.ID})
	if rerr == nil || rerr.Code != CodeDuplicateName {
		t.Fatalf("err = %v, want CodeDuplicateName", rerr)
	}
	if rerr.ConflictName != "笔记B.txt" {
		t.Fatalf("ConflictName = %q, want 笔记B.txt", rerr.ConflictName)
	}

	_, total, _ := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if total != 2 {
		t.Fatalf("trash total = %d, want 2 (restore must not partially apply)", total)
	}
	_, rootItems, _, err := s.ListChildren(context.Background(), 1, nil, ListChildrenParams{})
	if err != nil {
		t.Fatalf("ListChildren root: %v", err)
	}
	if len(rootItems) != 1 || rootItems[0].Name != "笔记B.txt" || rootItems[0].SizeBytes != 99 {
		t.Fatalf("root items = %+v, want only the pre-existing 99-byte 笔记B.txt (笔记A.txt insert must be rolled back)", rootItems)
	}
}

func TestRestoreRejectsMissingForeignOrLiveID(t *testing.T) {
	s := newTestService(t, testEpoch)
	live := mustFile(t, s, 1, nil, "存活.txt", 10)
	other := mustFile(t, s, 2, nil, "别人的.txt", 5)
	if err := s.Delete(context.Background(), 2, other.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, rerr := s.Restore(context.Background(), 1, []uint64{live.ID}); rerr == nil || rerr.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound restoring a live node's id as a batch id", rerr)
	}
	if _, rerr := s.Restore(context.Background(), 1, []uint64{other.ID}); rerr == nil || rerr.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound restoring another owner's trashed batch", rerr)
	}
	if _, rerr := s.Restore(context.Background(), 1, []uint64{999}); rerr == nil || rerr.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound for missing batch id", rerr)
	}
}

func TestPurgeDeletedRemovesRowsPermanently(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "笔记.txt", 10)
	if err := s.Delete(context.Background(), 1, f.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := s.PurgeDeleted(context.Background(), 1, []uint64{f.ID}); err != nil {
		t.Fatalf("PurgeDeleted: %v", err)
	}
	_, total, _ := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if total != 0 {
		t.Fatalf("trash total = %d, want 0 after purge", total)
	}

	// 用一个全新的 Service 重新 LoadAll,确认行是真的物理消失了,不是内存
	// 镜像和 DB 不一致导致的假象。
	s2 := &Service{DB: s.DB, FilesTable: s.FilesTable, TrashTable: s.TrashTable, Now: s.Now}
	if err := s2.LoadAll(context.Background()); err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	if _, ok := s2.findOwned(1, f.ID); ok {
		t.Fatalf("row %d still present in files table after purge", f.ID)
	}
	if _, _, ferr := s2.ListTrash(context.Background(), 1, ListTrashParams{}); ferr != nil {
		t.Fatalf("ListTrash after reload: %v", ferr)
	}
	for _, r := range s2.trash {
		if r.BatchID == f.ID {
			t.Fatalf("trashed_files row %+v still present in DB after purge", r)
		}
	}
}

// TestPurgeDeletedIsIdempotentOnLiveOrMissingIDs 验证幂等承诺:彻底删除一个
// 还存活的(未进回收站的)id,或者不存在/不属于当前用户的 id,都静默跳过。
func TestPurgeDeletedIsIdempotentOnLiveOrMissingIDs(t *testing.T) {
	s := newTestService(t, testEpoch)
	live := mustFile(t, s, 1, nil, "存活.txt", 10)
	other := mustFile(t, s, 2, nil, "别人的.txt", 5)

	if err := s.PurgeDeleted(context.Background(), 1, []uint64{live.ID, other.ID, 999}); err != nil {
		t.Fatalf("PurgeDeleted: %v", err)
	}
	if _, err := s.Get(context.Background(), 1, live.ID); err != nil {
		t.Fatalf("live file should survive purging an id that isn't trashed: %v", err)
	}
	if _, err := s.Get(context.Background(), 2, other.ID); err != nil {
		t.Fatalf("other owner's file should survive: %v", err)
	}
}

// TestPurgeDeletedOnlyAffectsRequestedBatch 验证彻底删除一个 batch 不会波及
// 回收站里其它独立的 batch。
func TestPurgeDeletedOnlyAffectsRequestedBatch(t *testing.T) {
	s := newTestService(t, testEpoch)
	a := mustFile(t, s, 1, nil, "笔记A.txt", 10)
	b := mustFile(t, s, 1, nil, "笔记B.txt", 20)
	if err := s.BatchDelete(context.Background(), 1, []uint64{a.ID, b.ID}); err != nil {
		t.Fatalf("BatchDelete: %v", err)
	}

	if err := s.PurgeDeleted(context.Background(), 1, []uint64{a.ID}); err != nil {
		t.Fatalf("PurgeDeleted a: %v", err)
	}
	items, total, ferr := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if ferr != nil {
		t.Fatalf("ListTrash: %v", ferr)
	}
	if total != 1 || len(items) != 1 || items[0].ID != b.ID {
		t.Fatalf("items = %+v, total = %d, want only b's batch left", items, total)
	}
}

func TestPurgeDeletedRejectsEmptyIDs(t *testing.T) {
	s := newTestService(t, testEpoch)
	if err := s.PurgeDeleted(context.Background(), 1, nil); err == nil || err.Code != CodeInvalidRequest {
		t.Fatalf("err = %v, want CodeInvalidRequest", err)
	}
}

func TestEmptyTrashRemovesAllForOwnerOnly(t *testing.T) {
	s := newTestService(t, testEpoch)
	a := mustFile(t, s, 1, nil, "笔记A.txt", 10)
	b := mustFolder(t, s, 1, nil, "旧文件夹")
	mustFile(t, s, 1, &b.ID, "内部.txt", 5)
	otherTrashed := mustFile(t, s, 2, nil, "别人也删的.txt", 1)
	if err := s.BatchDelete(context.Background(), 1, []uint64{a.ID, b.ID}); err != nil {
		t.Fatalf("BatchDelete: %v", err)
	}
	if err := s.Delete(context.Background(), 2, otherTrashed.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if err := s.EmptyTrash(context.Background(), 1); err != nil {
		t.Fatalf("EmptyTrash: %v", err)
	}
	_, total, _ := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if total != 0 {
		t.Fatalf("owner 1 trash total = %d, want 0 after EmptyTrash", total)
	}
	otherItems, otherTotal, _ := s.ListTrash(context.Background(), 2, ListTrashParams{})
	if otherTotal != 1 || len(otherItems) != 1 || otherItems[0].ID != otherTrashed.ID {
		t.Fatalf("owner 2 trash = %+v/%d, want untouched by owner 1's EmptyTrash", otherItems, otherTotal)
	}

	// EmptyTrash 在回收站本来就是空的时候也一样成功。
	if err := s.EmptyTrash(context.Background(), 1); err != nil {
		t.Fatalf("EmptyTrash on already-empty trash: %v", err)
	}
}

func TestListTrashGroupsFolderDeletesAndShowsOriginParentPath(t *testing.T) {
	s := newTestService(t, testEpoch)
	parent := mustFolder(t, s, 1, nil, "文档")
	child := mustFolder(t, s, 1, &parent.ID, "归档日志")
	rootFile := mustFile(t, s, 1, nil, "根目录笔记.txt", 3)
	nested := mustFile(t, s, 1, &child.ID, "旧合同.pdf", 20)

	if err := s.Delete(context.Background(), 1, nested.ID); err != nil {
		t.Fatalf("Delete nested: %v", err)
	}
	if err := s.Delete(context.Background(), 1, rootFile.ID); err != nil {
		t.Fatalf("Delete rootFile: %v", err)
	}

	items, total, ferr := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if ferr != nil {
		t.Fatalf("ListTrash: %v", ferr)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("items = %+v, total = %d, want 2 top-level entries", items, total)
	}
	byID := map[uint64]TrashEntry{}
	for _, it := range items {
		byID[it.ID] = it
	}
	if got := byID[nested.ID].ParentPath; got != "/文档/归档日志" {
		t.Errorf("nested.ParentPath = %q, want /文档/归档日志", got)
	}
	if got := byID[rootFile.ID].ParentPath; got != "/" {
		t.Errorf("rootFile.ParentPath = %q, want /", got)
	}
}

// TestListTrashKeepsIndependentlyDeletedFileSeparateFromLaterDeletedParent
// 复现并验证最初那个 bug 报告的场景,证明新架构从数据模型上就不会再犯:
// 先单独删除目录里的一个文件,该文件正常单独出现在回收站;之后再删除这个
// 目录本身(目录里还有另一个文件跟着一起被删除,目录本身不是空壳),目录
// 应该作为另一条独立的顶层项出现,不能把之前那条文件记录合并/顶掉。还原
// 目录时也不能把这个独立更早删除的文件一起救回来。
func TestListTrashKeepsIndependentlyDeletedFileSeparateFromLaterDeletedParent(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "项目文档")
	independent := mustFile(t, s, 1, &folder.ID, "旧笔记.txt", 10)
	ordinary := mustFile(t, s, 1, &folder.ID, "在用文件.txt", 20)

	if err := s.Delete(context.Background(), 1, independent.ID); err != nil {
		t.Fatalf("Delete independent: %v", err)
	}

	later := testEpoch.Add(time.Minute)
	s.Now = func() time.Time { return later }
	if err := s.Delete(context.Background(), 1, folder.ID); err != nil {
		t.Fatalf("Delete folder: %v", err)
	}

	items, total, ferr := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if ferr != nil {
		t.Fatalf("ListTrash: %v", ferr)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("items = %+v, total = %d, want file and folder both listed as top-level entries", items, total)
	}
	byID := map[uint64]TrashEntry{}
	for _, it := range items {
		byID[it.ID] = it
	}
	fileEntry, ok := byID[independent.ID]
	if !ok || fileEntry.Type != TypeFile || fileEntry.SizeBytes != 10 {
		t.Fatalf("独立删除的文件条目 = %+v (ok=%v), want a standalone file entry of 10 bytes", fileEntry, ok)
	}
	folderEntry, ok := byID[folder.ID]
	if !ok || folderEntry.Type != TypeFolder || folderEntry.Name != "项目文档" || folderEntry.SizeBytes != ordinary.SizeBytes {
		t.Fatalf("目录条目 = %+v (ok=%v), want a folder entry covering only 在用文件.txt (20 bytes)", folderEntry, ok)
	}

	restored, rerr := s.Restore(context.Background(), 1, []uint64{folder.ID})
	if rerr != nil {
		t.Fatalf("Restore folder: %v", rerr)
	}
	if len(restored) != 1 || restored[0].Type != TypeFolder || restored[0].Name != "项目文档" {
		t.Fatalf("restored = %+v, want the recreated folder", restored)
	}

	_, total, _ = s.ListTrash(context.Background(), 1, ListTrashParams{})
	if total != 1 {
		t.Fatalf("trash total after restoring folder = %d, want 1 (independent file untouched)", total)
	}
	for _, r := range s.trash {
		if r.BatchID != independent.ID {
			t.Fatalf("unexpected trash row left after restoring the folder: %+v", r)
		}
	}

	_, children, _, err := s.ListChildren(context.Background(), 1, &restored[0].ID, ListChildrenParams{})
	if err != nil {
		t.Fatalf("ListChildren restored folder: %v", err)
	}
	if len(children) != 1 || children[0].Name != "在用文件.txt" {
		t.Fatalf("children of restored folder = %+v, want only 在用文件.txt (旧笔记.txt stays in trash)", children)
	}
}

func TestListTrashSortsByDeletedAtDescendingThenIDDescending(t *testing.T) {
	s := newTestService(t, testEpoch)
	a := mustFile(t, s, 1, nil, "先删.txt", 1)
	b := mustFile(t, s, 1, nil, "后删.txt", 1)

	s.Now = func() time.Time { return testEpoch }
	if err := s.Delete(context.Background(), 1, a.ID); err != nil {
		t.Fatalf("Delete a: %v", err)
	}
	s.Now = func() time.Time { return testEpoch.Add(time.Hour) }
	if err := s.Delete(context.Background(), 1, b.ID); err != nil {
		t.Fatalf("Delete b: %v", err)
	}

	items, _, ferr := s.ListTrash(context.Background(), 1, ListTrashParams{})
	if ferr != nil {
		t.Fatalf("ListTrash: %v", ferr)
	}
	if len(items) != 2 || items[0].ID != b.ID || items[1].ID != a.ID {
		t.Fatalf("items = %+v, want 后删.txt(更晚删除) 排在前面", items)
	}
}

func TestListTrashPaginatesLikeListChildren(t *testing.T) {
	s := newTestService(t, testEpoch)
	var ids []uint64
	for i := 0; i < 5; i++ {
		f := mustFile(t, s, 1, nil, fmt.Sprintf("文件-%02d.txt", i), 1)
		ids = append(ids, f.ID)
	}
	if err := s.BatchDelete(context.Background(), 1, ids); err != nil {
		t.Fatalf("BatchDelete: %v", err)
	}

	page1, total, ferr := s.ListTrash(context.Background(), 1, ListTrashParams{Page: 1, PageSize: 2})
	if ferr != nil {
		t.Fatalf("ListTrash page1: %v", ferr)
	}
	if total != 5 || len(page1) != 2 {
		t.Fatalf("page1 = %+v, total = %d, want 2/5", page1, total)
	}

	page3, total, ferr := s.ListTrash(context.Background(), 1, ListTrashParams{Page: 3, PageSize: 2})
	if ferr != nil {
		t.Fatalf("ListTrash page3: %v", ferr)
	}
	if total != 5 || len(page3) != 1 {
		t.Fatalf("page3 = %+v, total = %d, want 1/5", page3, total)
	}
}

func TestTrashStatsCountsFilesAndFolders(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "旧文件夹")
	mustFile(t, s, 1, &folder.ID, "内部.txt", 30)
	lone := mustFile(t, s, 1, nil, "笔记.txt", 12)

	if st := s.TrashStats(context.Background()); st.Total != 0 || st.LogicalBytes != 0 {
		t.Fatalf("TrashStats before delete = %+v, want zero", st)
	}

	if err := s.BatchDelete(context.Background(), 1, []uint64{folder.ID, lone.ID}); err != nil {
		t.Fatalf("BatchDelete: %v", err)
	}
	st := s.TrashStats(context.Background())
	if st.Total != 2 {
		t.Fatalf("TrashStats.Total = %d, want 2 (folder batch + lone-file batch, grouped by batch_id)", st.Total)
	}
	if st.LogicalBytes != 42 {
		t.Fatalf("TrashStats.LogicalBytes = %d, want 42", st.LogicalBytes)
	}

	// 已删除的文件不再计入 Stats(当前存储用量),只算在 TrashStats 里。
	if fst := s.Stats(context.Background()); fst.Total != 0 || fst.LogicalBytes != 0 {
		t.Fatalf("Stats after everything trashed = %+v, want zero", fst)
	}
}

// TestContentIDsInUseIncludesTrashedFiles 验证 GC 引用计数(internal/zonewrite
// 浅/深 GC)不会把回收站里文件仍然引用的 content_id 误判成"没人用了"——删除
// 只是把节点从 files 表移出,trashed_files 里的行依然指着同一份内容。
func TestContentIDsInUseIncludesTrashedFiles(t *testing.T) {
	s := newTestService(t, testEpoch)
	f, cerr := s.CreateFile(context.Background(), 1, nil, "笔记.txt", 10, 42)
	if cerr != nil {
		t.Fatalf("CreateFile: %v", cerr)
	}
	if err := s.Delete(context.Background(), 1, f.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	inUse := s.ContentIDsInUse()
	if _, ok := inUse[42]; !ok {
		t.Fatalf("ContentIDsInUse() = %v, want it to still include content id 42 (referenced from trash)", inUse)
	}
}

// ---- 切片 25:桶根目录删除/移动保护(docs/slices/25-s3-endpoint-and-buckets.md
// §3.4)。这里用一个假的 BucketRootFileIDs 闭包模拟"某些 file id 已经绑定成
// 桶根",不需要真正的 internal/s3 包——它反过来依赖本包,真正的接线测试留给
// internal/s3 自己的测试和端到端验收。 ----

func withBucketRoots(s *Service, ids ...uint64) {
	set := make(map[uint64]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	s.BucketRootFileIDs = func(context.Context) (map[uint64]struct{}, error) {
		return set, nil
	}
}

func TestMoveRejectsBucketRootFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "备份")
	withBucketRoots(s, folder.ID)

	if _, err := s.Move(context.Background(), 1, folder.ID, "备份2", nil); err == nil || err.Code != CodeFolderBoundAsBucket {
		t.Fatalf("err = %v, want CodeFolderBoundAsBucket", err)
	}
}

func TestMoveAllowsFolderNotBoundAsBucket(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "备份")
	withBucketRoots(s, 999) // 绑定的是另一个 id,不影响这次移动

	if _, err := s.Move(context.Background(), 1, folder.ID, "备份2", nil); err != nil {
		t.Fatalf("Move: %v", err)
	}
}

func TestBatchMoveRejectsBucketRootFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	target := mustFolder(t, s, 1, nil, "目标")
	folder := mustFolder(t, s, 1, nil, "备份")
	withBucketRoots(s, folder.ID)

	if _, err := s.BatchMove(context.Background(), 1, []uint64{folder.ID}, &target.ID); err == nil || err.Code != CodeFolderBoundAsBucket {
		t.Fatalf("err = %v, want CodeFolderBoundAsBucket", err)
	}
}

func TestDeleteRejectsBucketRootFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "备份")
	withBucketRoots(s, folder.ID)

	if err := s.Delete(context.Background(), 1, folder.ID); err == nil || err.Code != CodeFolderBoundAsBucket {
		t.Fatalf("err = %v, want CodeFolderBoundAsBucket", err)
	}
}

// TestDeleteRejectsWhenDescendantIsBucketRoot 覆盖删除一个祖先文件夹、
// 桶根本身不是直接删除目标、而是它的某个子孙的场景——递归删除会把整棵子树
// 物理移出 files 表,子孙里任何一个是桶根都要拦住,不能只检查顶层目标 id。
func TestDeleteRejectsWhenDescendantIsBucketRoot(t *testing.T) {
	s := newTestService(t, testEpoch)
	parent := mustFolder(t, s, 1, nil, "项目文档")
	child := mustFolder(t, s, 1, &parent.ID, "2026-Q3")
	withBucketRoots(s, child.ID)

	if err := s.Delete(context.Background(), 1, parent.ID); err == nil || err.Code != CodeFolderBoundAsBucket {
		t.Fatalf("err = %v, want CodeFolderBoundAsBucket", err)
	}
	// 拒绝之后整棵子树应该原封不动。
	if _, err := s.GetNode(context.Background(), 1, child.ID); err != nil {
		t.Fatalf("GetNode(child) after rejected delete: %v, want the subtree untouched", err)
	}
}

func TestBatchDeleteRejectsBucketRootFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	other := mustFile(t, s, 1, nil, "笔记.txt", 10)
	folder := mustFolder(t, s, 1, nil, "备份")
	withBucketRoots(s, folder.ID)

	if err := s.BatchDelete(context.Background(), 1, []uint64{other.ID, folder.ID}); err == nil || err.Code != CodeFolderBoundAsBucket {
		t.Fatalf("err = %v, want CodeFolderBoundAsBucket", err)
	}
}

func TestGetNodeReturnsFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "备份")
	n, err := s.GetNode(context.Background(), 1, folder.ID)
	if err != nil {
		t.Fatalf("GetNode: %v", err)
	}
	if n.Type != TypeFolder {
		t.Fatalf("Type = %v, want folder", n.Type)
	}
}

func TestFullPathComputesCurrentLocation(t *testing.T) {
	s := newTestService(t, testEpoch)
	parent := mustFolder(t, s, 1, nil, "项目文档")
	child := mustFolder(t, s, 1, &parent.ID, "2026-Q3")

	path, err := s.FullPath(context.Background(), 1, child.ID)
	if err != nil {
		t.Fatalf("FullPath: %v", err)
	}
	if path != "/项目文档/2026-Q3" {
		t.Fatalf("FullPath = %q, want /项目文档/2026-Q3", path)
	}

	if _, err := s.Move(context.Background(), 1, child.ID, "2026-Q3-归档", nil); err != nil {
		t.Fatalf("Move: %v", err)
	}
	path, err = s.FullPath(context.Background(), 1, child.ID)
	if err != nil {
		t.Fatalf("FullPath after move: %v", err)
	}
	if path != "/2026-Q3-归档" {
		t.Fatalf("FullPath after move = %q, want /2026-Q3-归档", path)
	}
}

func TestFindChildLocatesFileAndFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "文档")
	file := mustFile(t, s, 1, &folder.ID, "备注.txt", 10)

	if n, ok := s.FindChild(context.Background(), 1, &folder.ID, "备注.txt"); !ok || n.ID != file.ID {
		t.Fatalf("FindChild(备注.txt) = %+v, %v, want %+v, true", n, ok, file)
	}
	if _, ok := s.FindChild(context.Background(), 1, nil, "文档"); !ok {
		t.Fatalf("FindChild(文档) at root = false, want true")
	}
	if _, ok := s.FindChild(context.Background(), 1, nil, "不存在"); ok {
		t.Fatalf("FindChild(不存在) = true, want false")
	}
	if _, ok := s.FindChild(context.Background(), 2, nil, "文档"); ok {
		t.Fatalf("FindChild for another owner = true, want false")
	}
}

func TestEnsureFolderPathCreatesMissingSegments(t *testing.T) {
	s := newTestService(t, testEpoch)
	parentID, ferr := s.EnsureFolderPath(context.Background(), 1, nil, []string{"a", "b", "c"})
	if ferr != nil {
		t.Fatalf("EnsureFolderPath: %v", ferr)
	}
	node, ferr := s.GetNode(context.Background(), 1, *parentID)
	if ferr != nil {
		t.Fatalf("GetNode: %v", ferr)
	}
	if node.Name != "c" || node.Type != TypeFolder {
		t.Fatalf("leaf node = %+v, want folder named c", node)
	}
	path, ferr := s.FullPath(context.Background(), 1, *parentID)
	if ferr != nil {
		t.Fatalf("FullPath: %v", ferr)
	}
	if path != "/a/b/c" {
		t.Fatalf("FullPath = %q, want /a/b/c", path)
	}
}

func TestEnsureFolderPathReusesExistingFolders(t *testing.T) {
	s := newTestService(t, testEpoch)
	a := mustFolder(t, s, 1, nil, "a")
	b := mustFolder(t, s, 1, &a.ID, "b")

	parentID, ferr := s.EnsureFolderPath(context.Background(), 1, nil, []string{"a", "b", "c"})
	if ferr != nil {
		t.Fatalf("EnsureFolderPath: %v", ferr)
	}
	node, ferr := s.GetNode(context.Background(), 1, *parentID)
	if ferr != nil {
		t.Fatalf("GetNode: %v", ferr)
	}
	if pid := node.ParentID; pid == nil || *pid != b.ID {
		t.Fatalf("new folder c parent = %v, want %d", pid, b.ID)
	}

	// 确认 a/b 本身没有被重新创建(id 不变)。
	again, ferr := s.EnsureFolderPath(context.Background(), 1, nil, []string{"a", "b"})
	if ferr != nil {
		t.Fatalf("EnsureFolderPath (existing): %v", ferr)
	}
	if *again != b.ID {
		t.Fatalf("EnsureFolderPath reused id = %d, want %d", *again, b.ID)
	}
}

func TestEnsureFolderPathRejectsFileInPath(t *testing.T) {
	s := newTestService(t, testEpoch)
	mustFile(t, s, 1, nil, "a", 10)

	if _, ferr := s.EnsureFolderPath(context.Background(), 1, nil, []string{"a", "b"}); ferr == nil || ferr.Code != CodeNameIsFile {
		t.Fatalf("EnsureFolderPath through a file = %v, want CodeNameIsFile", ferr)
	}
}

func TestPutFileCreatesWhenMissing(t *testing.T) {
	s := newTestService(t, testEpoch)
	node, ferr := s.PutFile(context.Background(), 1, nil, "obj.bin", 100, 5)
	if ferr != nil {
		t.Fatalf("PutFile: %v", ferr)
	}
	if node.SizeBytes != 100 || node.ContentID == nil || *node.ContentID != 5 {
		t.Fatalf("PutFile node = %+v, want size=100 content=5", node)
	}
}

func TestPutFileOverwritesInPlace(t *testing.T) {
	s := newTestService(t, testEpoch)
	original := mustFile(t, s, 1, nil, "obj.bin", 100)

	updated, ferr := s.PutFile(context.Background(), 1, nil, "obj.bin", 200, 9)
	if ferr != nil {
		t.Fatalf("PutFile overwrite: %v", ferr)
	}
	if updated.ID != original.ID {
		t.Fatalf("PutFile overwrite changed id: got %d, want %d (same node)", updated.ID, original.ID)
	}
	if updated.SizeBytes != 200 || updated.ContentID == nil || *updated.ContentID != 9 {
		t.Fatalf("PutFile overwrite = %+v, want size=200 content=9", updated)
	}

	// 内存镜像和 DB 都要反映新值——重新 Get 一次确认写穿透。
	fetched, ferr := s.Get(context.Background(), 1, original.ID)
	if ferr != nil {
		t.Fatalf("Get after overwrite: %v", ferr)
	}
	if fetched.SizeBytes != 200 {
		t.Fatalf("Get after overwrite SizeBytes = %d, want 200", fetched.SizeBytes)
	}
}

func TestPutFileRejectsWhenTargetIsFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	mustFolder(t, s, 1, nil, "obj.bin")

	if _, ferr := s.PutFile(context.Background(), 1, nil, "obj.bin", 100, 1); ferr == nil || ferr.Code != CodeNameIsFolder {
		t.Fatalf("PutFile over folder = %v, want CodeNameIsFolder", ferr)
	}
}

// ---- 公开链接(docs/slices/29-public-file-links.md) ----

func TestSetPublicThenGetPublicSucceeds(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "架构图.png", 100)

	n, ferr := s.SetPublic(context.Background(), 1, f.ID, true)
	if ferr != nil {
		t.Fatalf("SetPublic(true): %v", ferr)
	}
	if !n.IsPublic {
		t.Fatalf("IsPublic = false after SetPublic(true)")
	}

	got, gerr := s.GetPublic(context.Background(), f.ID)
	if gerr != nil {
		t.Fatalf("GetPublic: %v", gerr)
	}
	if got.ID != f.ID {
		t.Fatalf("GetPublic returned id=%d, want %d", got.ID, f.ID)
	}
}

func TestGetPublicRejectsPrivateFile(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "私有文件.txt", 10)

	if _, ferr := s.GetPublic(context.Background(), f.ID); ferr == nil || ferr.Code != CodeNotFound {
		t.Fatalf("GetPublic(private) = %v, want CodeNotFound", ferr)
	}
}

func TestGetPublicRejectsFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "项目文档")

	// 文件夹永远拿不到 is_public=true(SetPublic 从入口就拒绝),这里直接验证
	// GetPublic 对一个"假装是公开的"文件夹 id 同样返回 CodeNotFound。
	if _, ferr := s.GetPublic(context.Background(), folder.ID); ferr == nil || ferr.Code != CodeNotFound {
		t.Fatalf("GetPublic(folder) = %v, want CodeNotFound", ferr)
	}
}

func TestGetPublicRejectsMissingID(t *testing.T) {
	s := newTestService(t, testEpoch)
	if _, ferr := s.GetPublic(context.Background(), 999); ferr == nil || ferr.Code != CodeNotFound {
		t.Fatalf("GetPublic(missing) = %v, want CodeNotFound", ferr)
	}
}

func TestSetPublicRejectsFolder(t *testing.T) {
	s := newTestService(t, testEpoch)
	folder := mustFolder(t, s, 1, nil, "项目文档")

	if _, ferr := s.SetPublic(context.Background(), 1, folder.ID, true); ferr == nil || ferr.Code != CodeInvalidRequest {
		t.Fatalf("SetPublic(folder) = %v, want CodeInvalidRequest", ferr)
	}
}

func TestSetPublicRejectsOtherOwnersFile(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "别人的.txt", 10)

	if _, ferr := s.SetPublic(context.Background(), 2, f.ID, true); ferr == nil || ferr.Code != CodeNotFound {
		t.Fatalf("SetPublic(other owner) = %v, want CodeNotFound", ferr)
	}
}

// TestSetPublicIsIdempotent 覆盖 §4.1/§4.2 的幂等结论:对已经处于目标状态的
// 文件重复调用直接成功,不报错。
func TestSetPublicIsIdempotent(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "架构图.png", 100)

	if _, ferr := s.SetPublic(context.Background(), 1, f.ID, false); ferr != nil {
		t.Fatalf("SetPublic(false) on already-private file: %v", ferr)
	}

	if _, ferr := s.SetPublic(context.Background(), 1, f.ID, true); ferr != nil {
		t.Fatalf("SetPublic(true): %v", ferr)
	}
	if _, ferr := s.SetPublic(context.Background(), 1, f.ID, true); ferr != nil {
		t.Fatalf("SetPublic(true) again on already-public file: %v", ferr)
	}
}

func TestSetPublicThenUnsetRemovesPublicAccess(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "架构图.png", 100)

	if _, ferr := s.SetPublic(context.Background(), 1, f.ID, true); ferr != nil {
		t.Fatalf("SetPublic(true): %v", ferr)
	}
	if _, ferr := s.SetPublic(context.Background(), 1, f.ID, false); ferr != nil {
		t.Fatalf("SetPublic(false): %v", ferr)
	}
	if _, ferr := s.GetPublic(context.Background(), f.ID); ferr == nil || ferr.Code != CodeNotFound {
		t.Fatalf("GetPublic after unset = %v, want CodeNotFound", ferr)
	}
}

// TestDeleteRemovesPublicAccess 验证 §1.7 的联动结论:文件被删除(移入回收站,
// 物理移出 files 表)后,公开访问自然跟着失效,不需要额外清理代码。
func TestDeleteRemovesPublicAccess(t *testing.T) {
	s := newTestService(t, testEpoch)
	f := mustFile(t, s, 1, nil, "架构图.png", 100)
	if _, ferr := s.SetPublic(context.Background(), 1, f.ID, true); ferr != nil {
		t.Fatalf("SetPublic(true): %v", ferr)
	}

	if ferr := s.Delete(context.Background(), 1, f.ID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	if _, ferr := s.GetPublic(context.Background(), f.ID); ferr == nil || ferr.Code != CodeNotFound {
		t.Fatalf("GetPublic after delete = %v, want CodeNotFound", ferr)
	}
}

// TestIsPublicSurvivesLoadAll 验证 is_public 列和其它字段一样,是 DB 支撑的
// 持久状态,不是只在内存里存在的运行时标记(道理同
// TestLoadAllRebuildsTreeAcrossServiceInstances)。
func TestIsPublicSurvivesLoadAll(t *testing.T) {
	s1 := newTestService(t, testEpoch)
	f := mustFile(t, s1, 1, nil, "架构图.png", 100)
	if _, ferr := s1.SetPublic(context.Background(), 1, f.ID, true); ferr != nil {
		t.Fatalf("SetPublic(true): %v", ferr)
	}

	s2 := &Service{DB: s1.DB, FilesTable: s1.FilesTable, TrashTable: s1.TrashTable, Now: s1.Now}
	if err := s2.LoadAll(context.Background()); err != nil {
		t.Fatalf("LoadAll: %v", err)
	}

	got, ferr := s2.GetPublic(context.Background(), f.ID)
	if ferr != nil {
		t.Fatalf("GetPublic after LoadAll: %v", ferr)
	}
	if !got.IsPublic {
		t.Fatalf("IsPublic = false after LoadAll, want true")
	}
}
