package messages

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"zonevault/internal/database"
	"zonevault/internal/idgen"
	"zonevault/internal/testdb"
)

var (
	testDBOnce   sync.Once
	testDBHandle *database.DB

	testDBErr error
)

var (
	// sharedPrefix 标识本包 fixture；每次运行已有独立数据库文件。
	sharedPrefix = fmt.Sprintf("zvtest_%d_", os.Getpid())
	sharedTables []string
	// sharedReady 只在串行的测试之间读写,不需要加锁;建表失败时保持 false,
	// 下一个测试会重试,不会拿到建了一半的表。
	sharedReady bool
)

func testDB(t *testing.T) *database.DB {
	t.Helper()
	testDBOnce.Do(func() { testDBHandle, cleanupDB, testDBErr = testdb.Open() })
	if testDBErr != nil {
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

// backfillPattern 匹配 UUID 迁移文件里 "-- BEGIN BACKFILL" 到
// "-- END BACKFILL" 之间的整段(含两行标记本身)。这些语句只在生产环境
// 真实数据上做跨表值映射,对一张刚建出来、永远是空的 fixture 表毫无意义,
// 而且可能引用这个 fixture 根本没建的其它表——回放前一律剥掉。
var backfillPattern = regexp.MustCompile(`(?s)-- BEGIN BACKFILL.*?-- END BACKFILL\n`)

// createFailureMessagesTable 用嵌入的 0016(建表)+0030(id/user_id 换成
// UUID)+0040(新增 kind/detail,path 改可空,docs/slices/
// 37-s3-scheduled-sync.md §5.2)三个迁移建一张专属前缀的 failure_messages
// 表,保证这个包的 fixture 表形状和正式表一致。
func createFailureMessagesTable(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	testdb.Create(t, db, prefix, "failure_messages")
}

// TestMain 在整包跑完之后关闭并删除本包的独立 SQLite fixture。
func TestMain(m *testing.M) {
	code := m.Run()
	if cleanupDB != nil {
		cleanupDB()
	}
	os.Exit(code)
}

// ensureSharedTables 第一次调用时建表,之后每次调用只清空行。清行放在 setup
// 而不是 teardown:上一个测试无论怎么失败或 panic,下一个测试拿到的都是空表。
func ensureSharedTables(t *testing.T, db *database.DB) {
	t.Helper()
	if !sharedReady {
		// 清掉本次建表失败可能留下的部分结构，再完整建立 fixture。
		dropPrefixed(t, db, sharedPrefix)
		createFailureMessagesTable(t, db, sharedPrefix)
		// 建完之后回读一遍,sharedTables 就是"实际建出来的全部表",不依赖
		// 任何人手工维护的清单。
		sharedTables = listPrefixed(t, db, sharedPrefix)
		sharedReady = true
		return // 刚建出来就是空的,不用再清一遍
	}
	truncateSharedTables(t, db)
}

func truncateSharedTables(t *testing.T, db *database.DB) {
	t.Helper()
	ctx := testCtx(t)
	for _, name := range sharedTables {
		if _, err := db.ExecContext(ctx, "DELETE FROM `"+name+"`"); err != nil {
			t.Fatalf("clear %s: %v", name, err)
		}
	}
}

// listPrefixed 列出当前库里所有以 prefix 开头的表。用 Go 过滤而不是 SQL 的
// LIKE:'_' 是 LIKE 的通配符,而这些前缀里全是下划线。
func listPrefixed(t *testing.T, db *database.DB, prefix string) []string {
	t.Helper()
	rows, err := db.QueryContext(testCtx(t),
		"SELECT name FROM sqlite_schema WHERE type = 'table'")
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var found []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("list tables: %v", err)
		}
		if strings.HasPrefix(name, prefix) {
			found = append(found, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	return found
}

// dropPrefixed 清理本次 fixture 的指定前缀，供建表失败后的重新初始化使用。
func dropPrefixed(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	ctx := testCtx(t)
	for _, name := range listPrefixed(t, db, prefix) {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
}

// newFixture 返回一个指向本包共用表的 Service,表里保证是空的。
func newFixture(t *testing.T) *Service {
	t.Helper()
	db := testDB(t)
	ensureSharedTables(t, db)

	return &Service{
		DB:    db,
		Table: sharedPrefix + "failure_messages",
		Now:   func() time.Time { return epoch },
	}
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestRecordFailureThenList(t *testing.T) {
	s := newFixture(t)
	ctx := testCtx(t)
	user1, user2 := idgen.New(), idgen.New()

	if err := s.RecordFailure(ctx, user1, "/a.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if err := s.RecordFailure(ctx, user1, "/b.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	// 另一个用户的消息不应该混进来。
	if err := s.RecordFailure(ctx, user2, "/other-user.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}

	items, unread, err := s.List(ctx, user1)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if unread != 2 {
		t.Fatalf("unread = %d, want 2", unread)
	}
	for _, it := range items {
		if it.Read {
			t.Errorf("item %s Read = true, want false before MarkAllRead", it.ID)
		}
	}
}

func TestMarkAllReadKeepsMessagesVisible(t *testing.T) {
	s := newFixture(t)
	ctx := testCtx(t)
	user1 := idgen.New()

	if err := s.RecordFailure(ctx, user1, "/a.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if err := s.RecordFailure(ctx, user1, "/b.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}

	if err := s.MarkAllRead(ctx, user1); err != nil {
		t.Fatalf("MarkAllRead: %v", err)
	}

	items, unread, err := s.List(ctx, user1)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if unread != 0 {
		t.Fatalf("unread = %d, want 0 after MarkAllRead", unread)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2 (messages stay visible after being marked read)", len(items))
	}
	for _, it := range items {
		if !it.Read {
			t.Errorf("item %s Read = false, want true after MarkAllRead", it.ID)
		}
	}
}

func TestClearRemovesOnlyOwnMessages(t *testing.T) {
	s := newFixture(t)
	ctx := testCtx(t)
	user1, user2 := idgen.New(), idgen.New()

	if err := s.RecordFailure(ctx, user1, "/a.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if err := s.RecordFailure(ctx, user2, "/b.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}

	if err := s.Clear(ctx, user1); err != nil {
		t.Fatalf("Clear: %v", err)
	}

	items, unread, err := s.List(ctx, user1)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 0 || unread != 0 {
		t.Fatalf("user 1 after Clear: items=%d unread=%d, want 0/0", len(items), unread)
	}

	items2, unread2, err := s.List(ctx, user2)
	if err != nil {
		t.Fatalf("List(user 2): %v", err)
	}
	if len(items2) != 1 || unread2 != 1 {
		t.Fatalf("user 2 after user 1's Clear: items=%d unread=%d, want 1/1 (Clear must not touch other users)", len(items2), unread2)
	}
}

// docs/slices/37-s3-scheduled-sync.md §4.3/§5.2:RecordSyncFailure 是
// RecordFailure 之外的第二种消息来源,Kind/Detail/Path 三者要正确互斥。
func TestRecordSyncFailureThenList(t *testing.T) {
	s := newFixture(t)
	ctx := testCtx(t)
	user1 := idgen.New()

	if err := s.RecordFailure(ctx, user1, "/a.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if err := s.RecordSyncFailure(ctx, user1, "backup-nas ↔ my-offsite-backup"); err != nil {
		t.Fatalf("RecordSyncFailure: %v", err)
	}

	items, unread, err := s.List(ctx, user1)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if unread != 2 {
		t.Fatalf("unread = %d, want 2", unread)
	}

	// List 按 created_at 倒序,后插入的 sync_failure 排在前面。
	syncMsg, writeMsg := items[0], items[1]
	if syncMsg.Kind != KindSyncFailure {
		t.Fatalf("syncMsg.Kind = %q, want %q", syncMsg.Kind, KindSyncFailure)
	}
	if syncMsg.Detail != "backup-nas ↔ my-offsite-backup" {
		t.Fatalf("syncMsg.Detail = %q, want the bucket pair", syncMsg.Detail)
	}
	if syncMsg.Path != "" {
		t.Fatalf("syncMsg.Path = %q, want empty (kind=sync_failure has no path)", syncMsg.Path)
	}
	if writeMsg.Kind != KindWriteFailure {
		t.Fatalf("writeMsg.Kind = %q, want %q", writeMsg.Kind, KindWriteFailure)
	}
	if writeMsg.Path != "/a.txt" {
		t.Fatalf("writeMsg.Path = %q, want /a.txt", writeMsg.Path)
	}
	if writeMsg.Detail != "" {
		t.Fatalf("writeMsg.Detail = %q, want empty (kind=write_failure has no detail)", writeMsg.Detail)
	}
}

var cleanupDB func()
