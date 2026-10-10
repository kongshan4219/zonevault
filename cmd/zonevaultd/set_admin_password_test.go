package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"zonevault/internal/database"
	"zonevault/internal/testdb"
)

var (
	testDBOnce   sync.Once
	testDBHandle *database.DB

	testDBErr error
)

var (
	// sharedPrefix 一个包一套;pid 保证并发跑的其它包不会撞上。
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

// dropSharedTables 不接 *testing.T:TestMain 里没有 T,而且这是尽力而为的
// 收尾,失败不该改变已经跑完的测试结果,只往 stderr 打一行。

// ensureSharedTables 第一次调用时建表,之后每次调用只清空行。清行放在 setup
// 而不是 teardown:上一个测试无论怎么失败或 panic,下一个测试拿到的都是空表。
func ensureSharedTables(t *testing.T, db *database.DB) {
	t.Helper()
	if !sharedReady {
		// 同一个 pid 上一次跑剩下的表(比如上次跑到一半被 Ctrl-C 打断)先
		// 清掉,否则 CREATE TABLE 会撞名。
		dropPrefixed(t, db, sharedPrefix)
		createUsersTable(t, db, sharedPrefix)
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

// dropPrefixed 删掉所有以 prefix 开头的表,只在建表之前清理上一次跑的残留时
// 用得到。
func dropPrefixed(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	ctx := testCtx(t)
	for _, name := range listPrefixed(t, db, prefix) {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
}

// newUsersFixture 返回本包共用的 users 表,表里保证是空的。
func newUsersFixture(t *testing.T) (*database.DB, string) {
	t.Helper()
	db := testDB(t)
	ensureSharedTables(t, db)
	return db, sharedPrefix
}

func createUsersTable(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	testdb.Create(t, db, prefix, "users")
}

func insertAdmin(t *testing.T, db *database.DB, prefix, initialPassword string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(initialPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	id := uuid.New()
	_, err = db.ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%susers` (id, username, password_hash, state, must_change_password, failed_login_count, created_at, updated_at)"+
			" VALUES (?, 'admin', ?, 'ACTIVE', TRUE, 0, CAST(unixepoch('subsec') * 1000 AS INTEGER), CAST(unixepoch('subsec') * 1000 AS INTEGER))", prefix), id[:], string(hash))
	if err != nil {
		t.Fatalf("insert admin: %v", err)
	}
}

func adminRow(t *testing.T, db *database.DB, prefix string) (passwordHash string, mustChange bool) {
	t.Helper()
	err := db.QueryRowContext(testCtx(t), fmt.Sprintf(
		"SELECT password_hash, must_change_password FROM `%susers` WHERE username = 'admin'", prefix),
	).Scan(&passwordHash, &mustChange)
	if err != nil {
		t.Fatalf("read admin row: %v", err)
	}
	return passwordHash, mustChange
}

func TestUpdateAdminPasswordSetsHashAndClearsMustChange(t *testing.T) {
	db, prefix := newUsersFixture(t)
	insertAdmin(t, db, prefix, "admininit")

	if err := updateAdminPassword(testCtx(t), db, prefix+"users", "new-secret"); err != nil {
		t.Fatalf("updateAdminPassword: %v", err)
	}

	hash, mustChange := adminRow(t, db, prefix)
	if mustChange {
		t.Error("must_change_password is still true")
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("new-secret")) != nil {
		t.Error("stored hash does not match the new password")
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("admininit")) == nil {
		t.Error("stored hash still matches the old password")
	}
}

func TestUpdateAdminPasswordRejectsEmptyPassword(t *testing.T) {
	db, prefix := newUsersFixture(t)
	insertAdmin(t, db, prefix, "admininit")

	err := updateAdminPassword(testCtx(t), db, prefix+"users", "   ")
	if err == nil {
		t.Fatal("updateAdminPassword succeeded on a blank password, want an error")
	}
	hash, mustChange := adminRow(t, db, prefix)
	if !mustChange || bcrypt.CompareHashAndPassword([]byte(hash), []byte("admininit")) != nil {
		t.Error("admin row was modified despite the rejected input")
	}
}

func TestUpdateAdminPasswordFailsWhenAdminIsMissing(t *testing.T) {
	db, prefix := newUsersFixture(t)

	err := updateAdminPassword(testCtx(t), db, prefix+"users", "new-secret")
	if err == nil {
		t.Fatal("updateAdminPassword succeeded with no admin row, want an error")
	}
}

func TestReadLine(t *testing.T) {
	got, err := readLine(bytes.NewBufferString("hunter2\nsecond line\n"))
	if err != nil {
		t.Fatalf("readLine: %v", err)
	}
	if got != "hunter2" {
		t.Errorf("readLine = %q, want %q", got, "hunter2")
	}
}

func TestReadLineFailsOnEmptyInput(t *testing.T) {
	if _, err := readLine(bytes.NewBufferString("")); err == nil {
		t.Fatal("readLine succeeded on empty input, want an error")
	}
}

// run 必须真的走到 runSetAdminPassword 自己的配置加载逻辑,而不是服务器启动
// 那条路径;用一个必然不存在的配置路径,不需要真实数据库就能证明分发是对的。
func TestRunDispatchesSetAdminPasswordSubcommand(t *testing.T) {
	err := run([]string{"set-admin-password", "-config", filepath.Join(t.TempDir(), "absent.json")}, bytes.NewBufferString(""), &bytes.Buffer{})
	if err == nil {
		t.Fatal("run succeeded with a missing config file, want an error")
	}
	if !strings.Contains(err.Error(), "read config") {
		t.Errorf("error = %v, want a config-loading error (proving dispatch reached runSetAdminPassword)", err)
	}
}

var cleanupDB func()
