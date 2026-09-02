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

	s2 := &Service{DB: s1.DB, FilesTable: s1.FilesTable, Now: s1.Now}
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
