package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	// DefaultTableName is the bookkeeping table. Version 0000 creates it.
	DefaultTableName = "schema_migrations"

	// lockName is the MySQL advisory lock that serialises concurrent starts.
	// Two instances booting at once must not both apply the same file.
	lockName = "zonevault:schema"

	defaultLockTimeout = 30 * time.Second

	// maxErrorText bounds what gets stored in schema_migrations.error_text.
	maxErrorText = 2000
)

// State is the lifecycle of a single migration row.
type State string

const (
	StateRunning   State = "RUNNING"
	StateSucceeded State = "SUCCEEDED"
	StateFailed    State = "FAILED"
)

// Startup refuses to continue on any of these: the schema in front of us is
// not the schema this build was written against.
var (
	ErrDirty            = errors.New("an earlier migration did not finish")
	ErrUnknownVersion   = errors.New("the database records a migration this build does not ship")
	ErrChecksumMismatch = errors.New("a migration file changed after it was applied")
	ErrVersionGap       = errors.New("applied migration versions are not contiguous")
	ErrLockTimeout      = errors.New("timed out waiting for the schema lock")
)

// identifierPattern guards the injected table name against SQL injection; it
// cannot be a bound parameter because it is an identifier.
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// AppliedRecord is one row of the bookkeeping table.
type AppliedRecord struct {
	Version    uint64
	Name       string
	Checksum   string
	State      State
	ErrorText  string
	StartedAt  time.Time
	FinishedAt time.Time // zero while the row is RUNNING
}

// Status is what startup learned about the schema.
type Status struct {
	Initialized  bool // the bookkeeping table exists
	Bootstrapped bool // this Run created the bookkeeping table
	Current      uint64
	Applied      []AppliedRecord
	Pending      []Migration
	Migrated     []Migration // what this Run applied; always empty for Check
}

// Runner compares Source against what the database has recorded.
type Runner struct {
	DB     *sql.DB
	Source []Migration

	// TableName defaults to DefaultTableName. Tests point it at their own
	// prefixed table so they never touch the real bookkeeping row set.
	TableName string

	// LockTimeout defaults to defaultLockTimeout.
	LockTimeout time.Duration
}

// Check verifies the recorded schema against Source and reports what is
// pending, without writing anything. It is safe against a database that has
// never been initialised.
func (r *Runner) Check(ctx context.Context) (*Status, error) {
	table, err := r.prepare()
	if err != nil {
		return nil, err
	}
	status := &Status{}
	err = r.withLock(ctx, func(ctx context.Context, conn *sql.Conn) error {
		exists, err := tableExists(ctx, conn, table)
		if err != nil {
			return err
		}
		if !exists {
			status.Pending = append([]Migration(nil), r.Source...)
			return nil
		}
		status.Initialized = true
		applied, err := r.loadApplied(ctx, conn, table)
		if err != nil {
			return err
		}
		pending, err := r.verify(applied)
		if err != nil {
			return err
		}
		status.Applied, status.Pending = applied, pending
		if n := len(applied); n > 0 {
			status.Current = applied[n-1].Version
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return status, nil
}

// Run verifies the recorded schema and applies whatever is missing, in version
// order. Any verification failure aborts before a single statement is applied.
func (r *Runner) Run(ctx context.Context) (*Status, error) {
	table, err := r.prepare()
	if err != nil {
		return nil, err
	}
	status := &Status{Initialized: true}
	err = r.withLock(ctx, func(ctx context.Context, conn *sql.Conn) error {
		existed, err := tableExists(ctx, conn, table)
		if err != nil {
			return err
		}
		status.Bootstrapped = !existed
		if err := r.bootstrap(ctx, conn, table); err != nil {
			return err
		}
		applied, err := r.loadApplied(ctx, conn, table)
		if err != nil {
			return err
		}
		pending, err := r.verify(applied)
		if err != nil {
			return err
		}
		for _, m := range pending {
			if err := r.apply(ctx, conn, table, m); err != nil {
				return err
			}
			status.Migrated = append(status.Migrated, m)
		}
		if applied, err = r.loadApplied(ctx, conn, table); err != nil {
			return err
		}
		status.Applied = applied
		status.Current = applied[len(applied)-1].Version
		return nil
	})
	if err != nil {
		return nil, err
	}
	return status, nil
}

// prepare validates the runner and returns the bookkeeping table name.
func (r *Runner) prepare() (string, error) {
	if r.DB == nil {
		return "", errors.New("migrate: no database handle")
	}
	table := r.TableName
	if table == "" {
		table = DefaultTableName
	}
	if !identifierPattern.MatchString(table) {
		return "", fmt.Errorf("migrate: invalid bookkeeping table name %q", table)
	}
	if len(r.Source) == 0 {
		return "", errors.New("migrate: empty migration source")
	}
	// LoadFS already guarantees contiguity from 0000; re-check here because
	// Source can also be assembled by hand.
	first := r.Source[0]
	if first.Version != 0 {
		return "", fmt.Errorf("migrate: the first migration must be version 0000, got %s", first.FileName)
	}
	if !strings.Contains(first.SQL, table) {
		return "", fmt.Errorf("migrate: %s does not create the bookkeeping table %s", first.FileName, table)
	}
	return table, nil
}

// withLock runs fn while holding the advisory lock on a dedicated connection.
// MySQL advisory locks are connection-scoped, so the lock must be taken and
// released on the same *sql.Conn rather than through the pool.
func (r *Runner) withLock(ctx context.Context, fn func(context.Context, *sql.Conn) error) error {
	conn, err := r.DB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Close()

	timeout := r.LockTimeout
	if timeout <= 0 {
		timeout = defaultLockTimeout
	}
	seconds := int(timeout.Seconds())
	if seconds < 1 {
		seconds = 1
	}

	var acquired sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, ?)", lockName, seconds).Scan(&acquired); err != nil {
		return fmt.Errorf("acquire schema lock: %w", err)
	}
	if !acquired.Valid || acquired.Int64 != 1 {
		return fmt.Errorf("%w after %s; another instance is migrating", ErrLockTimeout, timeout)
	}
	defer func() {
		// Best effort. Closing the connection would drop the lock anyway, but
		// the connection goes back to the pool for reuse.
		var released sql.NullInt64
		_ = conn.QueryRowContext(context.WithoutCancel(ctx), "SELECT RELEASE_LOCK(?)", lockName).Scan(&released)
	}()
	return fn(ctx, conn)
}

// bootstrap runs version 0000 unconditionally. It creates the bookkeeping
// table if absent and makes sure the table describes its own creation, so
// version 0 is not a blind spot in the checksum chain.
func (r *Runner) bootstrap(ctx context.Context, conn *sql.Conn, table string) error {
	first := r.Source[0]
	if _, err := conn.ExecContext(ctx, first.SQL); err != nil {
		return fmt.Errorf("create bookkeeping table %s: %w", table, err)
	}
	_, err := conn.ExecContext(ctx,
		"INSERT IGNORE INTO `"+table+"` (version, name, checksum, state, started_at, finished_at)"+
			" VALUES (0, ?, ?, ?, NOW(3), NOW(3))",
		first.Name, first.Checksum, StateSucceeded)
	if err != nil {
		return fmt.Errorf("record %s: %w", first.FileName, err)
	}
	return nil
}

func (r *Runner) loadApplied(ctx context.Context, conn *sql.Conn, table string) ([]AppliedRecord, error) {
	rows, err := conn.QueryContext(ctx,
		"SELECT version, name, checksum, state, COALESCE(error_text, ''), started_at, finished_at"+
			" FROM `"+table+"` ORDER BY version")
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	defer rows.Close()

	var out []AppliedRecord
	for rows.Next() {
		var (
			rec      AppliedRecord
			state    string
			finished sql.NullTime
		)
		if err := rows.Scan(&rec.Version, &rec.Name, &rec.Checksum, &state, &rec.ErrorText, &rec.StartedAt, &finished); err != nil {
			return nil, fmt.Errorf("read %s: %w", table, err)
		}
		rec.State = State(state)
		if finished.Valid {
			rec.FinishedAt = finished.Time
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	return out, nil
}

// verify is the "does the database still match the SQL we ship" check. It
// returns the migrations that still need to run.
func (r *Runner) verify(applied []AppliedRecord) ([]Migration, error) {
	bySource := make(map[uint64]Migration, len(r.Source))
	for _, m := range r.Source {
		bySource[m.Version] = m
	}
	highest := r.Source[len(r.Source)-1].Version

	for i, rec := range applied {
		// applied is ordered by version and version is the primary key, so an
		// index mismatch means a row is missing from the sequence.
		if rec.Version != uint64(i) {
			return nil, fmt.Errorf("%w: version %04d is recorded but %04d is not", ErrVersionGap, rec.Version, i)
		}
		if rec.State != StateSucceeded {
			detail := ""
			if rec.ErrorText != "" {
				detail = ": " + rec.ErrorText
			}
			return nil, fmt.Errorf("%w: %04d_%s is %s%s; MySQL cannot roll back DDL, so repair the schema by hand and delete that row before starting again",
				ErrDirty, rec.Version, rec.Name, rec.State, detail)
		}
		m, ok := bySource[rec.Version]
		if !ok {
			return nil, fmt.Errorf("%w: version %04d (%s) is applied but this build only ships up to %04d; the database is ahead of the code",
				ErrUnknownVersion, rec.Version, rec.Name, highest)
		}
		if m.Checksum != rec.Checksum {
			return nil, fmt.Errorf("%w: %s (recorded %s, on disk %s); an applied file must never be edited, add the next numbered file with an ALTER instead",
				ErrChecksumMismatch, m.FileName, shortSum(rec.Checksum), shortSum(m.Checksum))
		}
	}

	// Versions are contiguous from 0000 on both sides, so anything numbered at
	// or beyond the applied count has not run yet.
	var pending []Migration
	for _, m := range r.Source {
		if m.Version >= uint64(len(applied)) {
			pending = append(pending, m)
		}
	}
	return pending, nil
}

// apply records the attempt before executing, because MySQL commits DDL
// implicitly: if the statement dies halfway there is no transaction to roll
// back, and the FAILED row is the only trace left for whoever repairs it.
func (r *Runner) apply(ctx context.Context, conn *sql.Conn, table string, m Migration) error {
	_, err := conn.ExecContext(ctx,
		"INSERT INTO `"+table+"` (version, name, checksum, state, started_at) VALUES (?, ?, ?, ?, NOW(3))",
		m.Version, m.Name, m.Checksum, StateRunning)
	if err != nil {
		return fmt.Errorf("record start of %s: %w", m.FileName, err)
	}

	if _, execErr := conn.ExecContext(ctx, m.SQL); execErr != nil {
		text := execErr.Error()
		if len(text) > maxErrorText {
			text = strings.ToValidUTF8(text[:maxErrorText], "")
		}
		_, markErr := conn.ExecContext(context.WithoutCancel(ctx),
			"UPDATE `"+table+"` SET state = ?, error_text = ?, finished_at = NOW(3) WHERE version = ?",
			StateFailed, text, m.Version)
		if markErr != nil {
			return fmt.Errorf("apply %s: %v (recording the failure also failed: %w)", m.FileName, execErr, markErr)
		}
		return fmt.Errorf("apply %s: %w", m.FileName, execErr)
	}

	_, err = conn.ExecContext(ctx,
		"UPDATE `"+table+"` SET state = ?, finished_at = NOW(3) WHERE version = ?",
		StateSucceeded, m.Version)
	if err != nil {
		return fmt.Errorf("record completion of %s: %w", m.FileName, err)
	}
	return nil
}

func tableExists(ctx context.Context, conn *sql.Conn, table string) (bool, error) {
	var n int
	err := conn.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?",
		table).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("look up %s: %w", table, err)
	}
	return n > 0, nil
}

func shortSum(sum string) string {
	if len(sum) > 12 {
		return sum[:12]
	}
	return sum
}
