package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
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

	"zonevault/internal/auth"
	"zonevault/internal/config"
	"zonevault/internal/messages"
	"zonevault/internal/migrate"
)

var backfillBlockPattern = regexp.MustCompile(`(?s)-- BEGIN BACKFILL.*?-- END BACKFILL\n?`)

func stripBackfill(sql string) string {
	return backfillBlockPattern.ReplaceAllString(sql, "")
}

// 和 internal/auth/auth_test.go、internal/migrate/migrate_test.go 用的是同一套
// 工具:只连一次 config.json 里的 MySQL,整包共用一套 zvtest_<pid>_ 前缀的
// 表,建表只做一次,测试之间用 DELETE 清行(切片 48)。见 AGENTS.md §6。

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
			testDBSkip = fmt.Sprintf("%s not found; set ZONEVAULT_TEST_CONFIG to run the httpapi tests", path)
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
		createHTTPAPITables(t, db, sharedPrefix)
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

// createHTTPAPITables 建出本包各个 fixture 要用的表的并集,顺序就是这些表在
// 生产环境经历过的迁移顺序。单个 newXxxTestServer 只用得到其中一部分,但整包
// 共用一套表,建表时一次建全,多出来的几张空表对它们没有影响。
func createHTTPAPITables(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	createUsersAndSessions(t, db, prefix)
	setupDevicesTable(t, prefix)
	setupUploadTasksTable(t, prefix)
	setupFilesTable(t, prefix)
	setupTrashedFilesTable(t, prefix)
	setupZoneContentsTables(t, prefix)
	setupFailureMessagesTable(t, db, prefix)
	setupS3Tables(t, db, prefix)
	setupS3SyncTables(t, db, prefix)
}

// newFixture 返回本包共用的表(用真实的嵌入迁移 SQL 建出来,表结构和生产
// 环境完全一致),表里保证是空的。
func newFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db := testDB(t)
	ensureSharedTables(t, db)
	return db, sharedPrefix
}

func createUsersAndSessions(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)
	// "users_add_is_admin" 是 0004 的增量 ALTER,针对的还是 users 表,所以
	// 重命名逻辑和 "users" 用同一套(替换 `users` 反引号标识符)。
	for _, spec := range []struct{ migrationName, table string }{
		{"users", "users"},
		{"users_add_is_admin", "users"},
		{"users_ids_to_uuid", "users"},
		{"sessions", "sessions"},
		{"sessions_user_id_to_uuid", "sessions"},
	} {
		var m migrate.Migration
		var found bool
		for _, cand := range source {
			if cand.Name == spec.migrationName {
				m, found = cand, true
				break
			}
		}
		if !found {
			t.Fatalf("embedded migration %q not found", spec.migrationName)
		}
		ddl := strings.ReplaceAll(stripBackfill(m.SQL), "`"+spec.table+"`", "`"+prefix+spec.table+"`")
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
	if _, err := db.ExecContext(ctx, "ALTER TABLE `"+prefix+"users` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %susers: %v", prefix, err)
	}
}

func insertUser(t *testing.T, db *sql.DB, prefix, username, password string, opts ...func(*userRowOpts)) {
	t.Helper()
	o := userRowOpts{state: auth.StateActive}
	for _, opt := range opts {
		opt(&o)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	id := uuid.New()
	_, err = db.ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%susers` (id, username, password_hash, state, must_change_password, is_admin, failed_login_count, created_at, updated_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, NOW(3), NOW(3))", prefix),
		id[:], username, string(hash), o.state, o.mustChange, o.isAdmin, o.failedCount)
	if err != nil {
		t.Fatalf("insert user %s: %v", username, err)
	}
}

type userRowOpts struct {
	state       string
	mustChange  bool
	isAdmin     bool
	failedCount uint
}

func withState(state string) func(*userRowOpts) { return func(o *userRowOpts) { o.state = state } }
func withMustChange() func(*userRowOpts)        { return func(o *userRowOpts) { o.mustChange = true } }
func withAdmin() func(*userRowOpts)             { return func(o *userRowOpts) { o.isAdmin = true } }
func withFailedCount(n uint) func(*userRowOpts) { return func(o *userRowOpts) { o.failedCount = n } }

func sessionCount(t *testing.T, db *sql.DB, prefix string) int {
	t.Helper()
	var n int
	err := db.QueryRowContext(testCtx(t), fmt.Sprintf("SELECT COUNT(*) FROM `%ssessions`", prefix)).Scan(&n)
	if err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	return n
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func newTestServer(db *sql.DB, prefix string, now time.Time) *Server {
	return &Server{
		Auth: &auth.Service{
			DB:            db,
			UsersTable:    prefix + "users",
			SessionsTable: prefix + "sessions",
			Now:           func() time.Time { return now },
		},
		Messages: &messages.Service{DB: db},
	}
}

func doLogin(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	s.handleLogin(rec, req)
	return rec
}

func decodeError(t *testing.T, rec *httptest.ResponseRecorder) errorEnvelope {
	t.Helper()
	var env errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return env
}

func TestHandleLoginSuccessSetsSessionCookie(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse")
	s := newTestServer(db, prefix, epoch)

	rec := doLogin(t, s, `{"username":"admin","password":"correct horse"}`)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"isAdmin":false,"isSuperAdmin":true,"mustChangePassword":false}` {
		t.Errorf("body = %q, want isAdmin=false and isSuperAdmin=true", got)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %d, want 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != "zv_session" || c.Value == "" {
		t.Errorf("cookie = %+v, want a non-empty zv_session", c)
	}
	if !c.HttpOnly || c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie attrs HttpOnly=%v Secure=%v SameSite=%v, want true/false/Lax", c.HttpOnly, c.Secure, c.SameSite)
	}
	if c.Path != "/" {
		t.Errorf("cookie Path = %q, want /", c.Path)
	}
	if c.MaxAge != 43200 {
		t.Errorf("cookie MaxAge = %d, want 43200", c.MaxAge)
	}
	if n := sessionCount(t, db, prefix); n != 1 {
		t.Errorf("sessions rows = %d, want 1", n)
	}
}

func TestHandleLoginSuccessReportsIsAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)

	rec := doLogin(t, s, `{"username":"admin","password":"correct horse"}`)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"isAdmin":true,"isSuperAdmin":true,"mustChangePassword":false}` {
		t.Errorf("body = %q, want both admin flags true", got)
	}
}

func TestHandleLoginInvalidCredentials(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse")
	s := newTestServer(db, prefix, epoch)

	rec := doLogin(t, s, `{"username":"admin","password":"wrong"}`)
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	env := decodeError(t, rec)
	if env.Error.Code != auth.CodeInvalidCredentials {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeInvalidCredentials)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Error("a failed login must not set a cookie")
	}
}

func TestHandleLoginMalformedBody(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestServer(db, prefix, epoch)

	rec := doLogin(t, s, `{not json`)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeInvalidRequest {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeInvalidRequest)
	}
}

func TestHandleLoginEmptyFields(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestServer(db, prefix, epoch)

	rec := doLogin(t, s, `{"username":"  ","password":"x"}`)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeInvalidRequest {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeInvalidRequest)
	}
}

func TestHandleLoginAccountLockedIncludesLockedUntil(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withFailedCount(4))
	s := newTestServer(db, prefix, epoch)

	rec := doLogin(t, s, `{"username":"admin","password":"wrong"}`)
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	env := decodeError(t, rec)
	if env.Error.Code != auth.CodeAccountLocked {
		t.Fatalf("code = %s, want %s", env.Error.Code, auth.CodeAccountLocked)
	}
	want := epoch.Add(15 * time.Minute).UTC().Format(time.RFC3339)
	if env.Error.LockedUntil != want {
		t.Errorf("lockedUntil = %q, want %q", env.Error.LockedUntil, want)
	}
}

func TestHandleLoginAccountDisabled(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withState(auth.StateDisabled))
	s := newTestServer(db, prefix, epoch)

	rec := doLogin(t, s, `{"username":"admin","password":"correct horse"}`)
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeAccountDisabled {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeAccountDisabled)
	}
}

func TestHandleLoginMustChangePasswordStillIssuesSession(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "admininit", withMustChange())
	s := newTestServer(db, prefix, epoch)

	rec := doLogin(t, s, `{"username":"admin","password":"admininit"}`)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s, want 200 (docs/slices/19-web-change-password.md §1: no longer blocked at login)", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"isAdmin":false,"isSuperAdmin":true,"mustChangePassword":true}` {
		t.Errorf("body = %q, want mustChangePassword=true", got)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Value == "" {
		t.Fatalf("cookies = %+v, want a non-empty session cookie despite must_change_password", cookies)
	}
}

func doSession(t *testing.T, s *Server, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/auth/session", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	s.handleSession(rec, req)
	return rec
}

func TestHandleSessionWithoutCookie(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestServer(db, prefix, epoch)

	rec := doSession(t, s, nil)
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeNotAuthenticated {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeNotAuthenticated)
	}
}

func TestHandleSessionWithUnknownCookie(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestServer(db, prefix, epoch)

	rec := doSession(t, s, &http.Cookie{Name: cookieName, Value: "not-a-real-token"})
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeNotAuthenticated {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeNotAuthenticated)
	}
}

func TestHandleSessionWithValidCookieReportsUsernameAndIsAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newTestServer(db, prefix, epoch)

	loginRec := doLogin(t, s, `{"username":"admin","password":"correct horse"}`)
	cookie := loginRec.Result().Cookies()[0]

	rec := doSession(t, s, cookie)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"username":"admin","isAdmin":true,"isSuperAdmin":true,"mustChangePassword":false}` {
		t.Errorf("body = %q, want username admin and both admin flags true", got)
	}
}

func TestHandleSessionWithExpiredCookie(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse")
	s := newTestServer(db, prefix, epoch)

	loginRec := doLogin(t, s, `{"username":"admin","password":"correct horse"}`)
	cookie := loginRec.Result().Cookies()[0]

	afterExpiry := newTestServer(db, prefix, epoch.Add(13*time.Hour))
	rec := doSession(t, afterExpiry, cookie)
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeNotAuthenticated {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeNotAuthenticated)
	}
}

func TestHandleSessionAfterAccountDisabledIsForbidden(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse")
	s := newTestServer(db, prefix, epoch)

	loginRec := doLogin(t, s, `{"username":"admin","password":"correct horse"}`)
	cookie := loginRec.Result().Cookies()[0]

	// 会话建立之后才禁用——docs/slices/38-disabled-account-session-
	// revocation.md:旧会话不应该继续有效,不需要等 12 小时自然过期。
	if _, err := db.Exec(fmt.Sprintf("UPDATE `%s` SET state = ? WHERE username = ?", prefix+"users"), auth.StateDisabled, "admin"); err != nil {
		t.Fatalf("disable user: %v", err)
	}

	rec := doSession(t, s, cookie)
	if rec.Code != 403 {
		t.Fatalf("status = %d, body = %s, want 403", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeAccountDisabled {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeAccountDisabled)
	}
}

// 证明 CheckSession 的修复是单点改动:requireAuthenticated 保护的任意接口
// (这里用 handleListFiles 代表,和 handleSession 无关)同样在账号被禁用后
// 立刻拒绝,不需要逐个 handler 改动。
func TestRequireAuthenticatedRejectsDisabledAccount(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse")
	s := newTestServer(db, prefix, epoch)

	loginRec := doLogin(t, s, `{"username":"admin","password":"correct horse"}`)
	cookie := loginRec.Result().Cookies()[0]

	if _, err := db.Exec(fmt.Sprintf("UPDATE `%s` SET state = ? WHERE username = ?", prefix+"users"), auth.StateDisabled, "admin"); err != nil {
		t.Fatalf("disable user: %v", err)
	}

	rec := doAdminRequest(t, s, s.handleListFiles, "GET", "/api/v1/files", cookie, "", "")
	if rec.Code != 403 {
		t.Fatalf("status = %d, body = %s, want 403", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeAccountDisabled {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeAccountDisabled)
	}
}

func TestHandleSessionAfterLogoutIsUnauthenticated(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse")
	s := newTestServer(db, prefix, epoch)

	loginRec := doLogin(t, s, `{"username":"admin","password":"correct horse"}`)
	cookie := loginRec.Result().Cookies()[0]

	logoutReq := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
	logoutReq.AddCookie(cookie)
	s.handleLogout(httptest.NewRecorder(), logoutReq)

	rec := doSession(t, s, cookie)
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestHandleLogoutClearsCookieAndDeletesSession(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse")
	s := newTestServer(db, prefix, epoch)

	loginRec := doLogin(t, s, `{"username":"admin","password":"correct horse"}`)
	sessionCookie := loginRec.Result().Cookies()[0]

	req := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
	req.AddCookie(sessionCookie)
	rec := httptest.NewRecorder()
	s.handleLogout(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].MaxAge >= 0 {
		t.Errorf("cookies = %+v, want one expired zv_session", cookies)
	}
	if n := sessionCount(t, db, prefix); n != 0 {
		t.Errorf("sessions rows after logout = %d, want 0", n)
	}
}

func TestHandleLogoutWithoutCookieStillSucceeds(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestServer(db, prefix, epoch)

	req := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
	rec := httptest.NewRecorder()
	s.handleLogout(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != "{}" {
		t.Errorf("body = %q, want {}", got)
	}
}
