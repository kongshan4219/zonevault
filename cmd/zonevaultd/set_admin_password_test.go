package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"zonevault/internal/config"
	"zonevault/internal/migrate"
)

// 和 internal/auth/auth_test.go 用的是同一套工具:只连一次 config.json 里的
// MySQL,整包共用一套 zvtest_<pid>_ 前缀的表,建表只做一次(AGENTS.md
// §6)。updateAdminPassword 特意把表名做成参数,就是为了让这个包的测试永远不会
// 碰到真正的 "users" 表。

var (
	testDBOnce   sync.Once
	testDBHandle *sql.DB
	testDBSkip   string
	testDBErr    error
)

// 切片 48(docs/slices/48-test-fixture-speedup.md):整包共用一套 zvtest_ 表。
// 远程 MySQL 一条 CREATE/ALTER TABLE 要 0.2–1.2s,一条 DELETE 只要 1ms,逐个
// 测试建表再删表曾经占掉本包九成以上的耗时。共用是安全的:本仓库没有任何
// t.Parallel(),包内测试严格串行。
var (
	// sharedPrefix 一个包一套;pid 保证并发跑的其它包不会撞上。
	sharedPrefix = fmt.Sprintf("zvtest_%d_", os.Getpid())
	// sharedTables 存的是带前缀的完整表名,在第一次建表之后从
	// information_schema 回读填上。不手写清单:手写的迟早会和建表流程对不
	// 上,漏登记的表不会被清空,它的行会漏进下一个测试,这种污染极难排查。
	sharedTables []string
	// sharedReady 只在串行的测试之间读写,不需要加锁;建表失败时保持 false,
	// 下一个测试会重试,不会拿到建了一半的表。
	sharedReady bool
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	testDBOnce.Do(func() {
		path := os.Getenv("ZONEVAULT_TEST_CONFIG")
		if path == "" {
			path = "config.json"
			if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
				path = filepath.Join("..", "..", "config.json")
			}
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run these tests", path)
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

var backfillBlockPattern = regexp.MustCompile(`(?s)-- BEGIN BACKFILL.*?-- END BACKFILL\n?`)

func stripBackfill(sql string) string { return backfillBlockPattern.ReplaceAllString(sql, "") }

// TestMain 在整包跑完之后统一删表——建表只发生一次,删表也只发生一次。
func TestMain(m *testing.M) {
	code := m.Run()
	if testDBHandle != nil {
		dropSharedTables(testDBHandle)
		testDBHandle.Close()
	}
	os.Exit(code)
}

// dropSharedTables 不接 *testing.T:TestMain 里没有 T,而且这是尽力而为的
// 收尾,失败不该改变已经跑完的测试结果,只往 stderr 打一行。
func dropSharedTables(db *sql.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, name := range sharedTables {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			fmt.Fprintf(os.Stderr, "drop %s: %v\n", name, err)
		}
	}
}

// ensureSharedTables 第一次调用时建表,之后每次调用只清空行。清行放在 setup
// 而不是 teardown:上一个测试无论怎么失败或 panic,下一个测试拿到的都是空表。
func ensureSharedTables(t *testing.T, db *sql.DB) {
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

func truncateSharedTables(t *testing.T, db *sql.DB) {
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
func listPrefixed(t *testing.T, db *sql.DB, prefix string) []string {
	t.Helper()
	rows, err := db.QueryContext(testCtx(t),
		"SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")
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
func dropPrefixed(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	ctx := testCtx(t)
	for _, name := range listPrefixed(t, db, prefix) {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS `"+name+"`"); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
}

// newUsersFixture 返回本包共用的 users 表,表里保证是空的。
func newUsersFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db := testDB(t)
	ensureSharedTables(t, db)
	return db, sharedPrefix
}

// createUsersTable 用真实的嵌入迁移(0001 建表 → 0022 换 UUID 主键 → 0033
// 删 id_old 归档列)建出 fixture 的 users 表,保证表结构和生产环境一致。
func createUsersTable(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	var usersDDL, usersUUIDDDL string
	for _, m := range source {
		switch m.Name {
		case "users":
			usersDDL = m.SQL
		case "users_ids_to_uuid":
			usersUUIDDDL = m.SQL
		}
	}
	if usersDDL == "" {
		t.Fatal("embedded migration \"users\" not found")
	}
	if usersUUIDDDL == "" {
		t.Fatal("embedded migration \"users_ids_to_uuid\" not found")
	}
	ddl := strings.ReplaceAll(usersDDL, "`users`", "`"+prefix+"users`")
	// CHECK 约束的名字是整个 schema 级别唯一的,不是表级别的,所以如果不把它
	// 也重命名,第二个 fixture(或者另一个包并发跑的 fixture)就会跟第一个撞名。
	ddl = strings.ReplaceAll(ddl, "`chk_users_state`", "`"+prefix+"chk_users_state`")
	if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
		t.Fatalf("create %susers: %v", prefix, err)
	}
	uuidDDL := strings.ReplaceAll(stripBackfill(usersUUIDDDL), "`users`", "`"+prefix+"users`")
	if _, err := db.ExecContext(testCtx(t), uuidDDL); err != nil {
		t.Fatalf("apply users_ids_to_uuid against %susers: %v", prefix, err)
	}
	if _, err := db.ExecContext(testCtx(t), "ALTER TABLE `"+prefix+"users` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %susers: %v", prefix, err)
	}
}

func insertAdmin(t *testing.T, db *sql.DB, prefix, initialPassword string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(initialPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	id := uuid.New()
	_, err = db.ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%susers` (id, username, password_hash, state, must_change_password, failed_login_count, created_at, updated_at)"+
			" VALUES (?, 'admin', ?, 'ACTIVE', TRUE, 0, NOW(3), NOW(3))", prefix), id[:], string(hash))
	if err != nil {
		t.Fatalf("insert admin: %v", err)
	}
}

func adminRow(t *testing.T, db *sql.DB, prefix string) (passwordHash string, mustChange bool) {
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
