// 这套 DB fixture 工具是特意从 internal/uploadcache/uploadcache_test.go 复制
// 过来的(AGENTS.md §6:各包 fixture 刻意不共用):只连一次 config.json 里的
// MySQL,每个 fixture 用自己专属的 zvtest_<pid>_<n>_ 表名前缀隔离,用前用后
// 都删掉。
package messages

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
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the messages tests", path)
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

// createFailureMessagesTable 用嵌入的 0016 迁移建一张专属前缀的
// failure_messages 表,保证这个包的 fixture 表形状和正式表一致。
func createFailureMessagesTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == "failure_messages" {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", "failure_messages")
	}
	ddl := strings.ReplaceAll(m.SQL, "`failure_messages`", "`"+prefix+"failure_messages`")
	if !strings.Contains(ddl, "`"+prefix+"failure_messages`") {
		t.Fatalf("could not point the failure_messages migration at %sfailure_messages", prefix)
	}
	if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
		t.Fatalf("apply failure_messages migration against %sfailure_messages: %v", prefix, err)
	}
}

// newFixture 建好一张专属的 failure_messages 表,返回一个可直接使用的
// Service。
func newFixture(t *testing.T) *Service {
	t.Helper()
	db := testDB(t)
	prefix := fmt.Sprintf("zvtest_%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)
	createFailureMessagesTable(t, db, prefix)
	t.Cleanup(func() { dropPrefixed(t, db, prefix) })

	return &Service{
		DB:    db,
		Table: prefix + "failure_messages",
		Now:   func() time.Time { return epoch },
	}
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestRecordFailureThenList(t *testing.T) {
	s := newFixture(t)
	ctx := testCtx(t)

	if err := s.RecordFailure(ctx, 1, "/a.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if err := s.RecordFailure(ctx, 1, "/b.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	// 另一个用户的消息不应该混进来。
	if err := s.RecordFailure(ctx, 2, "/other-user.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}

	items, unread, err := s.List(ctx, 1)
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
			t.Errorf("item %d Read = true, want false before MarkAllRead", it.ID)
		}
	}
}

func TestMarkAllReadKeepsMessagesVisible(t *testing.T) {
	s := newFixture(t)
	ctx := testCtx(t)

	if err := s.RecordFailure(ctx, 1, "/a.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if err := s.RecordFailure(ctx, 1, "/b.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}

	if err := s.MarkAllRead(ctx, 1); err != nil {
		t.Fatalf("MarkAllRead: %v", err)
	}

	items, unread, err := s.List(ctx, 1)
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
			t.Errorf("item %d Read = false, want true after MarkAllRead", it.ID)
		}
	}
}

func TestClearRemovesOnlyOwnMessages(t *testing.T) {
	s := newFixture(t)
	ctx := testCtx(t)

	if err := s.RecordFailure(ctx, 1, "/a.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if err := s.RecordFailure(ctx, 2, "/b.txt"); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}

	if err := s.Clear(ctx, 1); err != nil {
		t.Fatalf("Clear: %v", err)
	}

	items, unread, err := s.List(ctx, 1)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 0 || unread != 0 {
		t.Fatalf("user 1 after Clear: items=%d unread=%d, want 0/0", len(items), unread)
	}

	items2, unread2, err := s.List(ctx, 2)
	if err != nil {
		t.Fatalf("List(user 2): %v", err)
	}
	if len(items2) != 1 || unread2 != 1 {
		t.Fatalf("user 2 after user 1's Clear: items=%d unread=%d, want 1/1 (Clear must not touch other users)", len(items2), unread2)
	}
}
