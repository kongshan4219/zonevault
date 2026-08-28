package auth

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
	"golang.org/x/crypto/bcrypt"

	"zonevault/internal/config"
	"zonevault/internal/migrate"
)

// This harness is deliberately a copy of internal/migrate/migrate_test.go's:
// connect once to the MySQL named in config.json, isolate every fixture under
// its own zvtest_<pid>_<n>_ table prefix, and drop it before/after. See
// AGENTS.md §6. It is duplicated rather than shared because the two packages'
// fixtures build different tables from different sources.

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

// newFixture hands a test its own users/sessions table pair, built from the
// real embedded migration SQL so the tests exercise the exact shape
// production uses, empty before and after.
func newFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db := testDB(t)
	prefix := fmt.Sprintf("zvtest_%d_%d_", os.Getpid(), prefixSeq.Add(1))
	dropPrefixed(t, db, prefix)
	createUsersAndSessions(t, db, prefix)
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

// createUsersAndSessions derives the fixture's users/sessions tables from the
// real 0001/0003 migration files, so a schema change to either table breaks
// this test rather than silently drifting from it.
func createUsersAndSessions(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	ctx := testCtx(t)
	for _, name := range []string{"users", "sessions"} {
		m, ok := findMigration(source, name)
		if !ok {
			t.Fatalf("embedded migration %q not found", name)
		}
		ddl := strings.ReplaceAll(m.SQL, "`"+name+"`", "`"+prefix+name+"`")
		if !strings.Contains(ddl, "`"+prefix+name+"`") {
			t.Fatalf("could not point the %s migration at %s%s", name, prefix, name)
		}
		// CHECK constraint names are unique per schema, not per table, so a
		// second fixture (or a concurrently running package's fixture)
		// collides with the first unless this is renamed too.
		ddl = strings.ReplaceAll(ddl, "`chk_users_state`", "`"+prefix+"chk_users_state`")
		if _, err := db.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("create %s%s: %v", prefix, name, err)
		}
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

// seedUser is what a test asks insertUser to create.
type seedUser struct {
	Username           string
	Password           string
	State              string // defaults to StateActive
	MustChangePassword bool
	FailedLoginCount   uint
	LockedUntil        *time.Time
}

func insertUser(t *testing.T, db *sql.DB, prefix string, u seedUser) uint64 {
	t.Helper()
	state := u.State
	if state == "" {
		state = StateActive
	}
	// MinCost keeps the many logins in this test file fast; production
	// hashing (the seed migration and the CLI) uses bcrypt.DefaultCost.
	hash, err := bcrypt.GenerateFromPassword([]byte(u.Password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password for %s: %v", u.Username, err)
	}
	res, err := db.ExecContext(testCtx(t), fmt.Sprintf(
		"INSERT INTO `%susers` (username, password_hash, state, must_change_password, failed_login_count, locked_until, created_at, updated_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, NOW(3), NOW(3))", prefix),
		u.Username, string(hash), state, u.MustChangePassword, u.FailedLoginCount, u.LockedUntil)
	if err != nil {
		t.Fatalf("insert user %s: %v", u.Username, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("last insert id for %s: %v", u.Username, err)
	}
	return uint64(id)
}

func userRow(t *testing.T, db *sql.DB, prefix string, id uint64) (failedCount uint, lockedUntil sql.NullTime, lastLogin sql.NullTime) {
	t.Helper()
	err := db.QueryRowContext(testCtx(t), fmt.Sprintf(
		"SELECT failed_login_count, locked_until, last_login_at FROM `%susers` WHERE id = ?", prefix), id,
	).Scan(&failedCount, &lockedUntil, &lastLogin)
	if err != nil {
		t.Fatalf("read user %d: %v", id, err)
	}
	return failedCount, lockedUntil, lastLogin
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

	// Advance the clock, but stay inside the lock window. Even the correct
	// password must be rejected without touching the lock or the count.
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

	// Past the 15 minute lock: one more wrong attempt should land at count 1,
	// not immediately re-lock on stale history.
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

	// And the correct password now succeeds outright.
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

func TestLoginRequiresPasswordReset(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, seedUser{Username: "admin", Password: "admininit", MustChangePassword: true})
	svc := newService(db, prefix, epoch)

	_, loginErr := svc.Login(testCtx(t), "admin", "admininit")
	if loginErr == nil || loginErr.Code != CodePasswordResetRequired {
		t.Fatalf("Login = %v, want %s", loginErr, CodePasswordResetRequired)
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
