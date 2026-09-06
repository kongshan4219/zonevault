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
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"zonevault/internal/config"
	"zonevault/internal/migrate"
)

// 和 internal/auth/auth_test.go 用的是同一套工具:只连一次 config.json 里的
// MySQL,每个 fixture 用自己专属的 zvtest_<pid>_<n>_ 表名前缀隔离(AGENTS.md
// §6)。updateAdminPassword 特意把表名做成参数,就是为了让这个包的测试永远不会
// 碰到真正的 "users" 表。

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

func newUsersFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db := testDB(t)
	prefix := fmt.Sprintf("zvtest_%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)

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
	t.Cleanup(func() { dropPrefixed(t, db, prefix) })
	return db, prefix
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
