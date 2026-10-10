package auth

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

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
		createUsersAndSessions(t, db, sharedPrefix)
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

// newFixture 返回本包共用的 users/sessions 表(用真实的嵌入迁移 SQL 建出来,
// 表结构和生产环境完全一致),表里保证是空的。
func newFixture(t *testing.T) (*database.DB, string) {
	t.Helper()
	db := testDB(t)
	ensureSharedTables(t, db)
	return db, sharedPrefix
}

func createUsersAndSessions(t *testing.T, db *database.DB, prefix string) {
	t.Helper()
	testdb.Create(t, db, prefix, "users", "sessions")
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

func insertUser(t *testing.T, db *database.DB, prefix string, u seedUser) uuid.UUID {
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
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?, CAST(unixepoch('subsec') * 1000 AS INTEGER), CAST(unixepoch('subsec') * 1000 AS INTEGER))", prefix),
		id[:], u.Username, string(hash), state, u.MustChangePassword, u.IsAdmin, u.FailedLoginCount, u.LockedUntil)
	if err != nil {
		t.Fatalf("insert user %s: %v", u.Username, err)
	}
	return id
}

func userRow(t *testing.T, db *database.DB, prefix string, id uuid.UUID) (failedCount uint, lockedUntil sql.NullTime, lastLogin sql.NullTime) {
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
func insertSession(t *testing.T, db *database.DB, prefix string, userID uuid.UUID, token string, expiresAt, createdAt time.Time) {
	t.Helper()
	_, err := db.ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%ssessions` (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)", prefix),
		hashToken(token), userID[:], expiresAt, createdAt)
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}
}

func sessionCount(t *testing.T, db *database.DB, prefix, tokenHash string) int {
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

func newService(db *database.DB, prefix string, now time.Time) *Service {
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
	if _, err := db.ExecContext(context.Background(), fmt.Sprintf("UPDATE `%s` SET state = ? WHERE id = ?", prefix+"users"), StateDisabled, id[:]); err != nil {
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

var cleanupDB func()
