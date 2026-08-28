package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"zonevault/internal/config"
)

// usersTable is the real production table; a small identifier check guards
// the one test-only override the same way internal/auth and internal/migrate
// already do, since the name is interpolated into SQL text.
const defaultUsersTable = "users"

var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// runSetAdminPassword implements the `zonevaultd set-admin-password` CLI from
// docs/slices/01-login.md §5: read a new password interactively (never as a
// command-line argument, so it never lands in shell history or a process
// listing) and set it on the seeded admin account.
func runSetAdminPassword(args []string, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("zonevaultd set-admin-password", flag.ContinueOnError)
	configPath := fs.String("config", "config.json", "path to config.json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	db, err := sql.Open("mysql", cfg.MySQL.DSN(false))
	if err != nil {
		return fmt.Errorf("open mysql: %w", err)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("connect to mysql %s:%d/%s: %w", cfg.MySQL.Host, cfg.MySQL.Port, cfg.MySQL.Database, err)
	}

	fmt.Fprint(out, "新密码: ")
	password, err := readLine(stdin)
	if err != nil {
		return fmt.Errorf("read password: %w", err)
	}

	if err := updateAdminPassword(ctx, db, defaultUsersTable, password); err != nil {
		return err
	}
	fmt.Fprintln(out, `admin 密码已更新`)
	return nil
}

// updateAdminPassword hashes password and writes it to the admin row,
// clearing must_change_password. usersTable defaults to "users" in
// production; tests point it at a zvtest_-prefixed table (AGENTS.md §6).
func updateAdminPassword(ctx context.Context, db *sql.DB, usersTable, password string) error {
	password = strings.TrimSpace(password)
	if password == "" {
		return errors.New("密码不能为空")
	}
	if !identifierPattern.MatchString(usersTable) {
		return fmt.Errorf("invalid users table name %q", usersTable)
	}

	var id uint64
	err := db.QueryRowContext(ctx, fmt.Sprintf("SELECT id FROM `%s` WHERE username = 'admin'", usersTable)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New(`用户 "admin" 不存在`)
	}
	if err != nil {
		return fmt.Errorf("look up admin: %w", err)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}

	_, err = db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET password_hash = ?, must_change_password = FALSE, updated_at = NOW(3) WHERE id = ?", usersTable),
		string(hash), id)
	if err != nil {
		return fmt.Errorf("update admin password: %w", err)
	}
	return nil
}

// readLine reads one line without echo suppression: golang.org/x/term was not
// part of the dependency approved for this slice (only golang.org/x/crypto/
// bcrypt was, see docs/slices/01-login.md §3 decision 4), so the typed
// password is visible in the terminal. Revisit if that trade-off changes.
func readLine(r io.Reader) (string, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return "", err
		}
		return "", errors.New("no input")
	}
	return scanner.Text(), nil
}
