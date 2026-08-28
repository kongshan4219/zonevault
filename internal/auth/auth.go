// Package auth implements slice 01's login: password verification against the
// users table, failed-attempt lockout, and session issuance/teardown backed by
// the sessions table. See docs/slices/01-login.md for the confirmed design.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Error codes returned to the HTTP layer. These are the stable ASCII values
// from docs/slices/01-login.md §5; the client branches on Code, never on the
// human-readable message.
const (
	CodeInvalidRequest        = "INVALID_REQUEST"
	CodeInvalidCredentials    = "INVALID_CREDENTIALS"
	CodeAccountLocked         = "ACCOUNT_LOCKED"
	CodeAccountDisabled       = "ACCOUNT_DISABLED"
	CodePasswordResetRequired = "PASSWORD_RESET_REQUIRED"
	// CodeInternal is not part of the slice's designed state machine; it
	// covers an unexpected database/transport failure that the finite set of
	// login outcomes above does not describe.
	CodeInternal = "INTERNAL_ERROR"
)

// Account states stored in users.state.
const (
	StateActive   = "ACTIVE"
	StateDisabled = "DISABLED"
)

const (
	defaultUsersTable    = "users"
	defaultSessionsTable = "sessions"
	defaultLockThreshold = 5
	defaultLockDuration  = 15 * time.Minute
	defaultSessionTTL    = 12 * time.Hour

	// sessionTokenBytes is the raw random size backing a session token;
	// 32 bytes matches the entropy migrate.go's checksum-style hex fields use
	// elsewhere in this codebase.
	sessionTokenBytes = 32
)

// identifierPattern guards table names injected into SQL text; it mirrors
// internal/migrate's check because table identifiers cannot be bound
// parameters. Only test fixtures override the defaults, but the check stays
// so a mistake fails loudly instead of building malformed SQL.
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// LoginError is what Login returns on any non-success outcome.
type LoginError struct {
	Code        string
	LockedUntil time.Time // set only when Code == CodeAccountLocked
	Err         error     // set only when Code == CodeInternal
}

func (e *LoginError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("auth: %s: %v", e.Code, e.Err)
	}
	return "auth: " + e.Code
}

func (e *LoginError) Unwrap() error { return e.Err }

// LoginResult is what Login returns on success.
type LoginResult struct {
	SessionToken string // raw token; only its SHA-256 is stored server-side
	ExpiresAt    time.Time
}

// Service implements the login/logout business logic described in
// docs/slices/01-login.md.
type Service struct {
	DB *sql.DB

	// UsersTable and SessionsTable default to "users" and "sessions". Tests
	// point them at zvtest_<pid>_<n>_ prefixed tables so they never touch the
	// real business tables (AGENTS.md §6).
	UsersTable    string
	SessionsTable string

	// Now defaults to time.Now. Tests override it to control lockout timing.
	Now func() time.Time

	// LockThreshold, LockDuration and SessionTTL default to the values
	// confirmed in docs/slices/01-login.md §4/§1: 5 failures, 15 minute
	// lockout, 12 hour session.
	LockThreshold uint
	LockDuration  time.Duration
	SessionTTL    time.Duration
}

type resolved struct {
	db            *sql.DB
	usersTable    string
	sessionsTable string
	now           func() time.Time
	lockThreshold uint
	lockDuration  time.Duration
	sessionTTL    time.Duration
}

func (s *Service) resolve() (*resolved, error) {
	if s.DB == nil {
		return nil, errors.New("auth: no database handle")
	}
	usersTable := s.UsersTable
	if usersTable == "" {
		usersTable = defaultUsersTable
	}
	sessionsTable := s.SessionsTable
	if sessionsTable == "" {
		sessionsTable = defaultSessionsTable
	}
	if !identifierPattern.MatchString(usersTable) {
		return nil, fmt.Errorf("auth: invalid users table name %q", usersTable)
	}
	if !identifierPattern.MatchString(sessionsTable) {
		return nil, fmt.Errorf("auth: invalid sessions table name %q", sessionsTable)
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	threshold := s.LockThreshold
	if threshold == 0 {
		threshold = defaultLockThreshold
	}
	lockDuration := s.LockDuration
	if lockDuration <= 0 {
		lockDuration = defaultLockDuration
	}
	sessionTTL := s.SessionTTL
	if sessionTTL <= 0 {
		sessionTTL = defaultSessionTTL
	}
	return &resolved{
		db:            s.DB,
		usersTable:    usersTable,
		sessionsTable: sessionsTable,
		now:           now,
		lockThreshold: threshold,
		lockDuration:  lockDuration,
		sessionTTL:    sessionTTL,
	}, nil
}

// Login implements docs/slices/01-login.md §5 POST /api/v1/auth/login and the
// lockout rules in §4. username/password are trimmed of surrounding
// whitespace before anything else; an empty result after trimming is a
// server-side INVALID_REQUEST regardless of what the client already checked.
func (s *Service) Login(ctx context.Context, username, password string) (*LoginResult, *LoginError) {
	username = strings.TrimSpace(username)
	password = strings.TrimSpace(password)
	if username == "" || password == "" {
		return nil, &LoginError{Code: CodeInvalidRequest}
	}

	cfg, err := s.resolve()
	if err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: err}
	}

	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("begin: %w", err)}
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()

	var (
		id           uint64
		passwordHash string
		state        string
		mustChange   bool
		failedCount  uint
		lockedUntil  sql.NullTime
	)
	row := tx.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT id, password_hash, state, must_change_password, failed_login_count, locked_until"+
			" FROM `%s` WHERE username = ? FOR UPDATE", cfg.usersTable), username)
	if err := row.Scan(&id, &passwordHash, &state, &mustChange, &failedCount, &lockedUntil); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Same response as a wrong password: existence of the username
			// must not be observable (§5).
			return nil, &LoginError{Code: CodeInvalidCredentials}
		}
		return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("look up %s: %w", username, err)}
	}

	now := cfg.now()

	if lockedUntil.Valid && lockedUntil.Time.After(now) {
		return nil, &LoginError{Code: CodeAccountLocked, LockedUntil: lockedUntil.Time}
	}
	if lockedUntil.Valid {
		// The lock has expired: reset before evaluating this attempt, so it
		// gets the full set of chances rather than resuming a stale count.
		failedCount = 0
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			"UPDATE `%s` SET failed_login_count = 0, locked_until = NULL, updated_at = ? WHERE id = ?",
			cfg.usersTable), now, id); err != nil {
			return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("clear expired lock: %w", err)}
		}
	}

	if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)) != nil {
		failedCount++
		if failedCount >= cfg.lockThreshold {
			until := now.Add(cfg.lockDuration)
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(
				"UPDATE `%s` SET failed_login_count = ?, locked_until = ?, updated_at = ? WHERE id = ?",
				cfg.usersTable), failedCount, until, now, id); err != nil {
				return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("record lock: %w", err)}
			}
			if err := tx.Commit(); err != nil {
				return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("commit: %w", err)}
			}
			committed = true
			return nil, &LoginError{Code: CodeAccountLocked, LockedUntil: until}
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			"UPDATE `%s` SET failed_login_count = ?, updated_at = ? WHERE id = ?",
			cfg.usersTable), failedCount, now, id); err != nil {
			return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("record failure: %w", err)}
		}
		if err := tx.Commit(); err != nil {
			return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("commit: %w", err)}
		}
		committed = true
		return nil, &LoginError{Code: CodeInvalidCredentials}
	}

	// Password matched. Any lock-reset update staged above is committed
	// below regardless of which branch runs next: the lock naturally
	// expired, so persisting that is correct independent of account state.
	if state == StateDisabled {
		if err := tx.Commit(); err != nil {
			return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("commit: %w", err)}
		}
		committed = true
		return nil, &LoginError{Code: CodeAccountDisabled}
	}
	if mustChange {
		if err := tx.Commit(); err != nil {
			return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("commit: %w", err)}
		}
		committed = true
		return nil, &LoginError{Code: CodePasswordResetRequired}
	}

	token, tokenHash, err := newSessionToken()
	if err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: err}
	}
	expiresAt := now.Add(cfg.sessionTTL)

	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET failed_login_count = 0, locked_until = NULL, last_login_at = ?, updated_at = ? WHERE id = ?",
		cfg.usersTable), now, now, id); err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("record success: %w", err)}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)",
		cfg.sessionsTable), tokenHash, id, expiresAt, now); err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("create session: %w", err)}
	}
	if err := tx.Commit(); err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("commit: %w", err)}
	}
	committed = true
	return &LoginResult{SessionToken: token, ExpiresAt: expiresAt}, nil
}

// Logout implements docs/slices/01-login.md §5 POST /api/v1/auth/logout:
// delete the session row if there is one. An empty or unknown token is not an
// error, matching the endpoint's "always 200" contract.
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	_, err = cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE token_hash = ?", cfg.sessionsTable), hashToken(token))
	if err != nil {
		return fmt.Errorf("auth: logout: %w", err)
	}
	return nil
}

// newSessionToken returns a fresh random token and the hash stored in the
// sessions table for it. The raw token exists only in the response Cookie.
func newSessionToken() (token, tokenHash string, err error) {
	raw := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("generate session token: %w", err)
	}
	token = hex.EncodeToString(raw)
	return token, hashToken(token), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
