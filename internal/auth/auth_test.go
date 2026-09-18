package auth

import (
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
	"zonevault/internal/idgen"
	"zonevault/internal/migrate"
)

// 这套工具是特意从 internal/migrate/migrate_test.go 复制过来的:只连一次
// config.json 里的 MySQL,整包共用一套 zvtest_<pid>_ 前缀的表名
// 前缀隔离,用前用后都删掉。见 AGENTS.md §6。之所以复制而不是共用,是因为两个
// 包的 fixture 从不同的源构建出不同的表。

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
			path = filepath.Join("..", "..", "config.json")
		}
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the auth tests", path)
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
		createUsersAndSessions(t, db, sharedPrefix)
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

// newFixture 返回本包共用的 users/sessions 表(用真实的嵌入迁移 SQL 建出来,
// 表结构和生产环境完全一致),表里保证是空的。
func newFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db := testDB(t)
	ensureSharedTables(t, db)
	return db, sharedPrefix
}

// backfillBlockPattern 匹配 UUID 迁移里 "-- BEGIN BACKFILL ... -- END BACKFILL"
// 之间的跨表回填语句:对一张全新的空 fixture 表没有意义,而且可能引用当前
// fixture 根本没建出来的其它表,重放前必须去掉。
var backfillBlockPattern = regexp.MustCompile(`(?s)-- BEGIN BACKFILL.*?-- END BACKFILL\n?`)

func stripBackfill(sql string) string {
	return backfillBlockPattern.ReplaceAllString(sql, "")
}

// createUsersAndSessions 用真实的 0001/0003/0022/0023 迁移文件推导出 fixture
// 的 users/sessions 表,这样两张表的 schema 一旦改动,这里的测试会直接报错,
// 而不是悄悄和真实表不一致。
func createUsersAndSessions(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)
	// "users_add_is_admin" 是 0004 的增量 ALTER,"users_ids_to_uuid" 是 0022
	// 把 id 换成 UUID,两者针对的还是 users 表,所以重命名逻辑和 "users" 用
	// 同一套(替换 `users` 反引号标识符)。"sessions_user_id_to_uuid" 是 0023
	// 把 sessions.user_id 换成 UUID。
	for _, spec := range []struct{ migrationName, table string }{
		{"users", "users"},
		{"users_add_is_admin", "users"},
		{"users_ids_to_uuid", "users"},
		{"sessions", "sessions"},
		{"sessions_user_id_to_uuid", "sessions"},
	} {
		m, ok := findMigration(source, spec.migrationName)
		if !ok {
			t.Fatalf("embedded migration %q not found", spec.migrationName)
		}
		ddl := stripBackfill(m.SQL)
		ddl = strings.ReplaceAll(ddl, "`"+spec.table+"`", "`"+prefix+spec.table+"`")
		if !strings.Contains(ddl, "`"+prefix+spec.table+"`") {
			t.Fatalf("could not point the %s migration at %s%s", spec.migrationName, prefix, spec.table)
		}
		// CHECK 约束的名字是整个 schema 级别唯一的,不是表级别的,所以如果
		// 不把它也重命名,第二个 fixture(或者另一个包并发跑的 fixture)
		// 就会跟第一个撞名。
		ddl = strings.ReplaceAll(ddl, "`chk_users_state`", "`"+prefix+"chk_users_state`")
		if _, err := db.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("apply %s against %s%s: %v", spec.migrationName, prefix, spec.table, err)
		}
	}
	// users 是 0033(drop_legacy_integer_ids)清理的四张表之一,但那个迁移
	// 文件一次性对 users/devices/zone_contents/files 四张表各下一条 DROP
	// COLUMN,不能整份重放(会指向另外三张没加前缀的真表)。这里直接手写
	// 同等效果的单表语句,让 fixture 表结构追上生产环境的最终形态——不这样
	// 做的话 id_old 会留着 NOT NULL 且没有默认值,后续 INSERT 会报 Error 1364。
	if _, err := db.ExecContext(ctx, "ALTER TABLE `"+prefix+"users` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %susers: %v", prefix, err)
	}
}

func findMigration(source []migrate.Migration, name string) (migrate.Migration, bool) {
	for _, m := range source {
		if m.Name == name {
			return m, true
		}
	}
	return migrate.Migration{}, false
}

// seedUser 是测试要求 insertUser 创建的内容。
type seedUser struct {
	Username           string
	Password           string
	State              string // 默认是 StateActive
	MustChangePassword bool
	IsAdmin            bool
	FailedLoginCount   uint
	LockedUntil        *time.Time
}

func insertUser(t *testing.T, db *sql.DB, prefix string, u seedUser) uuid.UUID {
	t.Helper()
	state := u.State
	if state == "" {
		state = StateActive
	}
	// 用 MinCost 是为了让这个文件里大量的登录测试跑得快;生产环境的哈希
	// (种子迁移和 CLI)用的是 bcrypt.DefaultCost。
	hash, err := bcrypt.GenerateFromPassword([]byte(u.Password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password for %s: %v", u.Username, err)
	}
	id := idgen.New()
	_, err = db.ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%susers` (id, username, password_hash, state, must_change_password, is_admin, failed_login_count, locked_until, created_at, updated_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?, NOW(3), NOW(3))", prefix),
		id[:], u.Username, string(hash), state, u.MustChangePassword, u.IsAdmin, u.FailedLoginCount, u.LockedUntil)
	if err != nil {
		t.Fatalf("insert user %s: %v", u.Username, err)
	}
	return id
}

func userRow(t *testing.T, db *sql.DB, prefix string, id uuid.UUID) (failedCount uint, lockedUntil sql.NullTime, lastLogin sql.NullTime) {
	t.Helper()
	err := db.QueryRowContext(testCtx(t), fmt.Sprintf(
		"SELECT failed_login_count, locked_until, last_login_at FROM `%susers` WHERE id = ?", prefix), id[:],
	).Scan(&failedCount, &lockedUntil, &lastLogin)
	if err != nil {
		t.Fatalf("read user %s: %v", id, err)
	}
	return failedCount, lockedUntil, lastLogin
}

// insertSession 直接写一行 sessions,不走 Login,这样可以自由构造过期/未过期
// 的场景,而不用真的等 12 小时。
func insertSession(t *testing.T, db *sql.DB, prefix string, userID uuid.UUID, token string, expiresAt, createdAt time.Time) {
	t.Helper()
	_, err := db.ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%ssessions` (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)", prefix),
		hashToken(token), userID[:], expiresAt, createdAt)
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}
}

func sessionCount(t *testing.T, db *sql.DB, prefix, tokenHash string) int {
	t.Helper()
	var n int
	err := db.QueryRowContext(testCtx(t), fmt.Sprintf(
		"SELECT COUNT(*) FROM `%ssessions` WHERE token_hash = ?", prefix), tokenHash,
	).Scan(&n)
	if err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	return n
}

func newService(db *sql.DB, prefix string, now time.Time) *Service {
	clock := now
	return &Service{
		DB:            db,
		UsersTable:    prefix + "users",
		SessionsTable: prefix + "sessions",
		Now:           func() time.Time { return clock },
	}
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestLoginSucceeds(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})

	svc := newService(db, prefix, epoch)
	result, loginErr := svc.Login(testCtx(t), "admin", "correct horse")
	if loginErr != nil {
		t.Fatalf("Login: %v", loginErr)
	}
	if result.SessionToken == "" {
		t.Error("SessionToken is empty")
	}
	if result.IsAdmin {
		t.Error("IsAdmin = true, want false for a non-admin seed user")
	}
	if !result.IsSuperAdmin {
		t.Error("IsSuperAdmin = false, want true for username admin")
	}
	wantExpiry := epoch.Add(defaultSessionTTL)
	if !result.ExpiresAt.Equal(wantExpiry) {
		t.Errorf("ExpiresAt = %v, want %v", result.ExpiresAt, wantExpiry)
	}
	failedCount, lockedUntil, lastLogin := userRow(t, db, prefix, id)
	if failedCount != 0 {
		t.Errorf("failed_login_count = %d, want 0", failedCount)
	}
	if lockedUntil.Valid {
		t.Errorf("locked_until = %v, want NULL", lockedUntil.Time)
	}
	if !lastLogin.Valid || !lastLogin.Time.Equal(epoch) {
		t.Errorf("last_login_at = %v, want %v", lastLogin, epoch)
	}
	if n := sessionCount(t, db, prefix, hashToken(result.SessionToken)); n != 1 {
		t.Errorf("sessions rows for the issued token = %d, want 1", n)
	}
}

func TestLoginReturnsIsAdminTrueForAdminUser(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse", IsAdmin: true})

	svc := newService(db, prefix, epoch)
	result, loginErr := svc.Login(testCtx(t), "admin", "correct horse")
	if loginErr != nil {
		t.Fatalf("Login: %v", loginErr)
	}
	if !result.IsAdmin {
		t.Error("IsAdmin = false, want true for an is_admin=TRUE user")
	}
	if !result.IsSuperAdmin {
		t.Error("IsSuperAdmin = false, want true for username admin")
	}
}

func TestLoginRejectsEmptyInput(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	cases := []struct{ username, password string }{
		{"", "x"},
		{"x", ""},
		{"   ", "x"},
		{"x", "   "},
		{"", ""},
	}
	for _, tc := range cases {
		_, loginErr := svc.Login(testCtx(t), tc.username, tc.password)
		if loginErr == nil || loginErr.Code != CodeInvalidRequest {
			t.Errorf("Login(%q, %q) = %v, want %s", tc.username, tc.password, loginErr, CodeInvalidRequest)
		}
	}
}

func TestLoginRejectsUnknownUsername(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	_, loginErr := svc.Login(testCtx(t), "nobody", "whatever")
	if loginErr == nil || loginErr.Code != CodeInvalidCredentials {
		t.Fatalf("Login = %v, want %s", loginErr, CodeInvalidCredentials)
	}
}

func TestLoginUsernameIsCaseSensitive(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "Admin", Password: "secret"})
	svc := newService(db, prefix, epoch)

	_, loginErr := svc.Login(testCtx(t), "admin", "secret")
	if loginErr == nil || loginErr.Code != CodeInvalidCredentials {
		t.Fatalf("Login with differently-cased username = %v, want %s", loginErr, CodeInvalidCredentials)
	}
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})
	svc := newService(db, prefix, epoch)

	_, loginErr := svc.Login(testCtx(t), "admin", "wrong")
	if loginErr == nil || loginErr.Code != CodeInvalidCredentials {
		t.Fatalf("Login = %v, want %s", loginErr, CodeInvalidCredentials)
	}
	failedCount, _, _ := userRow(t, db, prefix, id)
	if failedCount != 1 {
		t.Errorf("failed_login_count = %d, want 1", failedCount)
	}
}

func TestLoginLocksOnFifthFailure(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})
	svc := newService(db, prefix, epoch)

	for i := 1; i <= 4; i++ {
		_, loginErr := svc.Login(testCtx(t), "admin", "wrong")
		if loginErr == nil || loginErr.Code != CodeInvalidCredentials {
			t.Fatalf("attempt %d: Login = %v, want %s", i, loginErr, CodeInvalidCredentials)
		}
	}

	_, loginErr := svc.Login(testCtx(t), "admin", "wrong")
	if loginErr == nil || loginErr.Code != CodeAccountLocked {
		t.Fatalf("5th attempt: Login = %v, want %s", loginErr, CodeAccountLocked)
	}
	wantUntil := epoch.Add(defaultLockDuration)
	if !loginErr.LockedUntil.Equal(wantUntil) {
		t.Errorf("LockedUntil = %v, want %v", loginErr.LockedUntil, wantUntil)
	}
	failedCount, lockedUntil, _ := userRow(t, db, prefix, id)
	if failedCount != 5 {
		t.Errorf("failed_login_count = %d, want 5", failedCount)
	}
	if !lockedUntil.Valid || !lockedUntil.Time.Equal(wantUntil) {
		t.Errorf("locked_until = %v, want %v", lockedUntil, wantUntil)
	}
}

func TestLoginDuringLockDoesNotExtendOrCount(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})
	svc := newService(db, prefix, epoch)
	for i := 0; i < 5; i++ {
		svc.Login(testCtx(t), "admin", "wrong")
	}
	firstLock := epoch.Add(defaultLockDuration)

	// 把时钟往后拨,但还留在锁定窗口以内。即便密码是对的,也必须被拒绝,
	// 而且不能改动锁定状态或计数。
	svc2 := newService(db, prefix, epoch.Add(5*time.Minute))
	_, loginErr := svc2.Login(testCtx(t), "admin", "correct horse")
	if loginErr == nil || loginErr.Code != CodeAccountLocked {
		t.Fatalf("Login during lock = %v, want %s", loginErr, CodeAccountLocked)
	}
	if !loginErr.LockedUntil.Equal(firstLock) {
		t.Errorf("LockedUntil = %v, want unchanged %v", loginErr.LockedUntil, firstLock)
	}
	failedCount, lockedUntil, _ := userRow(t, db, prefix, id)
	if failedCount != 5 {
		t.Errorf("failed_login_count = %d, want unchanged 5", failedCount)
	}
	if !lockedUntil.Time.Equal(firstLock) {
		t.Errorf("locked_until = %v, want unchanged %v", lockedUntil.Time, firstLock)
	}
}

func TestLoginAfterLockExpiresGetsAFreshCount(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})
	svc := newService(db, prefix, epoch)
	for i := 0; i < 5; i++ {
		svc.Login(testCtx(t), "admin", "wrong")
	}

	// 已经过了 15 分钟的锁定期:再错一次应该让计数落在 1,而不是因为
	// 历史计数没清就立刻又被锁上。
	past := epoch.Add(defaultLockDuration + time.Second)
	svc2 := newService(db, prefix, past)
	_, loginErr := svc2.Login(testCtx(t), "admin", "wrong")
	if loginErr == nil || loginErr.Code != CodeInvalidCredentials {
		t.Fatalf("Login just after expiry = %v, want %s", loginErr, CodeInvalidCredentials)
	}
	failedCount, lockedUntil, _ := userRow(t, db, prefix, id)
	if failedCount != 1 {
		t.Errorf("failed_login_count = %d, want 1 (reset then counted once)", failedCount)
	}
	if lockedUntil.Valid {
		t.Errorf("locked_until = %v, want NULL", lockedUntil.Time)
	}

	// 而这时候用正确密码就应该直接登录成功。
	svc3 := newService(db, prefix, past.Add(time.Second))
	result, loginErr := svc3.Login(testCtx(t), "admin", "correct horse")
	if loginErr != nil {
		t.Fatalf("Login with correct password after expiry: %v", loginErr)
	}
	if result.SessionToken == "" {
		t.Error("SessionToken is empty")
	}
	failedCount, lockedUntil, _ = userRow(t, db, prefix, id)
	if failedCount != 0 || lockedUntil.Valid {
		t.Errorf("after success failed_login_count=%d locked_until=%v, want 0/NULL", failedCount, lockedUntil)
	}
	_ = id
}

func TestLoginRejectsDisabledAccount(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse", State: StateDisabled})
	svc := newService(db, prefix, epoch)

	_, loginErr := svc.Login(testCtx(t), "admin", "correct horse")
	if loginErr == nil || loginErr.Code != CodeAccountDisabled {
		t.Fatalf("Login = %v, want %s", loginErr, CodeAccountDisabled)
	}
}

func TestLoginDisabledAccountWrongPasswordIsStillInvalidCredentials(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse", State: StateDisabled})
	svc := newService(db, prefix, epoch)

	_, loginErr := svc.Login(testCtx(t), "admin", "wrong")
	if loginErr == nil || loginErr.Code != CodeInvalidCredentials {
		t.Fatalf("Login = %v, want %s (disabled must not leak ahead of the password check)", loginErr, CodeInvalidCredentials)
	}
}

func TestLoginWithMustChangePasswordStillIssuesSession(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "admininit", MustChangePassword: true})
	svc := newService(db, prefix, epoch)

	result, loginErr := svc.Login(testCtx(t), "admin", "admininit")
	if loginErr != nil {
		t.Fatalf("Login = %v, want success (docs/slices/19-web-change-password.md §1: no longer blocked at login)", loginErr)
	}
	if result.SessionToken == "" {
		t.Error("SessionToken is empty, want a session issued despite must_change_password")
	}
	if !result.MustChangePassword {
		t.Error("MustChangePassword = false, want true")
	}
}

func TestCheckSessionRejectsEmptyToken(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	_, sessErr := svc.CheckSession(testCtx(t), "")
	if sessErr == nil || sessErr.Code != CodeNotAuthenticated {
		t.Fatalf("CheckSession(\"\") = %v, want %s", sessErr, CodeNotAuthenticated)
	}
}

func TestCheckSessionRejectsUnknownToken(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	_, sessErr := svc.CheckSession(testCtx(t), "not-a-real-token")
	if sessErr == nil || sessErr.Code != CodeNotAuthenticated {
		t.Fatalf("CheckSession(unknown) = %v, want %s", sessErr, CodeNotAuthenticated)
	}
}

func TestCheckSessionRejectsExpiredTokenAndKeepsTheRow(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})
	insertSession(t, db, prefix, id, "expired-token", epoch.Add(-time.Second), epoch.Add(-13*time.Hour))
	svc := newService(db, prefix, epoch)

	_, sessErr := svc.CheckSession(testCtx(t), "expired-token")
	if sessErr == nil || sessErr.Code != CodeNotAuthenticated {
		t.Fatalf("CheckSession(expired) = %v, want %s", sessErr, CodeNotAuthenticated)
	}
	if n := sessionCount(t, db, prefix, hashToken("expired-token")); n != 1 {
		t.Errorf("expired session rows = %d, want 1 (must not be deleted by a read-only check)", n)
	}
}

func TestCheckSessionSucceedsAndReportsUsernameAndIsAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse", IsAdmin: true})
	insertSession(t, db, prefix, id, "valid-token", epoch.Add(time.Hour), epoch)
	svc := newService(db, prefix, epoch)

	result, sessErr := svc.CheckSession(testCtx(t), "valid-token")
	if sessErr != nil {
		t.Fatalf("CheckSession: %v", sessErr)
	}
	if result.Username != "admin" {
		t.Errorf("Username = %q, want %q", result.Username, "admin")
	}
	if !result.IsAdmin {
		t.Error("IsAdmin = false, want true")
	}
	if !result.IsSuperAdmin {
		t.Error("IsSuperAdmin = false, want true for username admin")
	}
}

func TestCheckSessionReportsIsAdminFalseForNonAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "someone", Password: "correct horse"})
	insertSession(t, db, prefix, id, "valid-token", epoch.Add(time.Hour), epoch)
	svc := newService(db, prefix, epoch)

	result, sessErr := svc.CheckSession(testCtx(t), "valid-token")
	if sessErr != nil {
		t.Fatalf("CheckSession: %v", sessErr)
	}
	if result.IsAdmin {
		t.Error("IsAdmin = true, want false")
	}
	if result.IsSuperAdmin {
		t.Error("IsSuperAdmin = true, want false for a non-admin username")
	}
}

func TestCheckSessionRejectsDisabledAccountWithoutDeletingTheRow(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})
	insertSession(t, db, prefix, id, "valid-token", epoch.Add(time.Hour), epoch)
	svc := newService(db, prefix, epoch)

	// 会话建立之后账号才被禁用——docs/slices/38-disabled-account-session-
	// revocation.md 要覆盖的正是这种场景:旧会话不应该继续有效。
	if _, err := db.Exec(fmt.Sprintf("UPDATE `%s` SET state = ? WHERE id = ?", prefix+"users"), StateDisabled, id[:]); err != nil {
		t.Fatalf("disable user: %v", err)
	}

	_, sessErr := svc.CheckSession(testCtx(t), "valid-token")
	if sessErr == nil || sessErr.Code != CodeAccountDisabled {
		t.Fatalf("CheckSession(disabled) = %v, want %s", sessErr, CodeAccountDisabled)
	}
	if n := sessionCount(t, db, prefix, hashToken("valid-token")); n != 1 {
		t.Errorf("session rows = %d, want 1 (disabling must not delete the row, next request re-checks state)", n)
	}
}

func TestLogoutDeletesSession(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})
	svc := newService(db, prefix, epoch)
	result, loginErr := svc.Login(testCtx(t), "admin", "correct horse")
	if loginErr != nil {
		t.Fatalf("Login: %v", loginErr)
	}

	if err := svc.Logout(testCtx(t), result.SessionToken); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if n := sessionCount(t, db, prefix, hashToken(result.SessionToken)); n != 0 {
		t.Errorf("sessions rows after logout = %d, want 0", n)
	}
}

func TestLogoutIsANoOpForAnUnknownOrEmptyToken(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	if err := svc.Logout(testCtx(t), ""); err != nil {
		t.Errorf("Logout(\"\") = %v, want nil", err)
	}
	if err := svc.Logout(testCtx(t), "not-a-real-token"); err != nil {
		t.Errorf("Logout(unknown) = %v, want nil", err)
	}
}

// docs/slices/49-session-expiry-sweep.md §2:清理只删已经过期的行。边界上
// expires_at 恰好等于当前时刻的行按严格小于保留(CheckSession 已经会把它判成
// NOT_AUTHENTICATED,留到下一轮再删没有副作用);仍然有效的会话在清理之后必须
// 还能正常通过校验。
func TestPurgeExpiredSessionsRemovesOnlyExpiredRows(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})

	insertSession(t, db, prefix, id, "expired-token", epoch.Add(-time.Second), epoch.Add(-13*time.Hour))
	insertSession(t, db, prefix, id, "boundary-token", epoch, epoch.Add(-12*time.Hour))
	insertSession(t, db, prefix, id, "valid-token", epoch.Add(time.Hour), epoch)

	svc := newService(db, prefix, epoch)
	deleted, err := svc.PurgeExpiredSessions(testCtx(t))
	if err != nil {
		t.Fatalf("PurgeExpiredSessions: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}
	if n := sessionCount(t, db, prefix, hashToken("expired-token")); n != 0 {
		t.Errorf("expired session rows = %d, want 0", n)
	}
	if n := sessionCount(t, db, prefix, hashToken("boundary-token")); n != 1 {
		t.Errorf("boundary session rows = %d, want 1 (expires_at == now is kept)", n)
	}
	if n := sessionCount(t, db, prefix, hashToken("valid-token")); n != 1 {
		t.Errorf("valid session rows = %d, want 1", n)
	}
	if _, sessErr := svc.CheckSession(testCtx(t), "valid-token"); sessErr != nil {
		t.Errorf("CheckSession(valid) after purge = %v, want nil", sessErr)
	}
}

// 过期行数超过单批上限时必须继续删到干净——这条覆盖 PurgeExpiredSessions 里的
// 分批循环本身,不只是单条 DELETE。用一条多行 INSERT 造数据:远程 MySQL 上逐行
// 插入一千多次会明显拖慢本包(切片 48 的同一个理由)。
func TestPurgeExpiredSessionsDeletesBeyondOneBatch(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})

	total := SessionSweepBatchSize + 1
	var stmt strings.Builder
	fmt.Fprintf(&stmt, "INSERT INTO `%ssessions` (token_hash, user_id, expires_at, created_at) VALUES ", prefix)
	args := make([]any, 0, total*4)
	for i := 0; i < total; i++ {
		if i > 0 {
			stmt.WriteString(",")
		}
		stmt.WriteString("(?, ?, ?, ?)")
		args = append(args, fmt.Sprintf("%064d", i), id[:], epoch.Add(-time.Second), epoch.Add(-13*time.Hour))
	}
	if _, err := db.ExecContext(testCtx(t), stmt.String(), args...); err != nil {
		t.Fatalf("insert %d sessions: %v", total, err)
	}

	svc := newService(db, prefix, epoch)
	deleted, err := svc.PurgeExpiredSessions(testCtx(t))
	if err != nil {
		t.Fatalf("PurgeExpiredSessions: %v", err)
	}
	if deleted != int64(total) {
		t.Fatalf("deleted = %d, want %d", deleted, total)
	}
	var remaining int
	if err := db.QueryRowContext(testCtx(t), fmt.Sprintf("SELECT COUNT(*) FROM `%ssessions`", prefix)).Scan(&remaining); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if remaining != 0 {
		t.Errorf("remaining session rows = %d, want 0", remaining)
	}
}

func TestPurgeExpiredSessionsOnAnEmptyTableIsANoOp(t *testing.T) {
	db, prefix := newFixture(t)
	svc := newService(db, prefix, epoch)

	deleted, err := svc.PurgeExpiredSessions(testCtx(t))
	if err != nil {
		t.Fatalf("PurgeExpiredSessions: %v", err)
	}
	if deleted != 0 {
		t.Errorf("deleted = %d, want 0", deleted)
	}
}

// RunSessionSweep 的两件事:到点真的清理一次,ctx 取消之后真的返回(不会把
// goroutine 留在进程里)。这里用 10ms 的扫描周期,不等真实的一小时。
func TestRunSessionSweepPurgesOnTickAndStopsOnCancel(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "admin", Password: "correct horse"})
	insertSession(t, db, prefix, id, "expired-token", epoch.Add(-time.Second), epoch.Add(-13*time.Hour))

	svc := newService(db, prefix, epoch)
	ctx, cancel := context.WithCancel(testCtx(t))
	defer cancel()
	done := make(chan struct{})
	go func() {
		svc.RunSessionSweep(ctx, 10*time.Millisecond)
		close(done)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for sessionCount(t, db, prefix, hashToken("expired-token")) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("expired session row still present after 10s of sweeping")
		}
		time.Sleep(20 * time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("RunSessionSweep did not return after ctx cancel")
	}
}
