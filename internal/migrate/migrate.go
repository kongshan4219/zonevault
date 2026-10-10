package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"zonevault/internal/database"
)

// DefaultTableName 是版本校验的记账表。
const DefaultTableName = "schema_migrations"

// State 是单条迁移记录的生命周期状态。
type State string

const (
	StateRunning   State = "RUNNING"
	StateSucceeded State = "SUCCEEDED"
	StateFailed    State = "FAILED"
)

// 启动时遇到以下任何一种情况都会拒绝继续:说明当前数据库的 schema 和这次构建
// 所依据的 schema 对不上。
var (
	ErrDirty            = errors.New("an earlier migration did not finish")
	ErrUnknownVersion   = errors.New("the database records a migration this build does not ship")
	ErrChecksumMismatch = errors.New("a migration file changed after it was applied")
	ErrVersionGap       = errors.New("applied migration versions are not contiguous")
	ErrLockTimeout      = errors.New("timed out waiting for the schema lock")
)

// identifierPattern 用来防止拼接进 SQL 的表名被注入;它不能用绑定参数,因为这里
// 是标识符而不是值。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// AppliedRecord 是记账表里的一行记录。
type AppliedRecord struct {
	Version    uint64
	Name       string
	Checksum   string
	State      State
	ErrorText  string
	StartedAt  time.Time
	FinishedAt time.Time // 行处于 RUNNING 状态时为零值
}

// Status 是启动时探测到的 schema 情况。
type Status struct {
	Initialized  bool // 记账表是否存在
	Bootstrapped bool // 这次 Run 是否创建了记账表
	Current      uint64
	Applied      []AppliedRecord
	Pending      []Migration
	Migrated     []Migration // 这次 Run 实际执行了什么;Check 调用永远为空
}

// Runner 负责把 Source 和数据库里记录的状态做比对。
type Runner struct {
	DB     *database.DB
	Source []Migration

	// TableName 默认取 DefaultTableName。测试会把它指向自己专用的前缀表,
	// 这样就不会碰到真正的记账数据。
	TableName string
}

// queryer 让检查使用只读快照，迁移使用同一写事务。
type queryer interface {
	QueryContext(context.Context, string, ...any) (*database.Rows, error)
	QueryRowContext(context.Context, string, ...any) *database.Row
}

// Check 只读校验，在一致的快照内读取表和版本，不创建记账表。
func (r *Runner) Check(ctx context.Context) (*Status, error) {
	table, err := r.prepare()
	if err != nil {
		return nil, err
	}
	tx, err := r.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return r.inspect(ctx, tx, table)
}

func (r *Runner) inspect(ctx context.Context, q queryer, table string) (*Status, error) {
	exists, err := tableExists(ctx, q, table)
	if err != nil {
		return nil, err
	}
	status := &Status{Initialized: exists}
	if exists {
		status.Applied, err = r.loadApplied(ctx, q, table)
		if err != nil {
			return nil, err
		}
	}
	status.Pending, err = r.verify(status.Applied)
	if err != nil {
		return nil, err
	}
	if len(status.Applied) > 0 {
		status.Current = status.Applied[len(status.Applied)-1].Version
	}
	return status, nil
}

// Run 在一个 IMMEDIATE 事务内校验并执行整批迁移。失败时 DDL 和记账一起回滚，
// 不留下 RUNNING/FAILED 行，也不会在半完成的 schema 上继续启动。
func (r *Runner) Run(ctx context.Context) (*Status, error) {
	table, err := r.prepare()
	if err != nil {
		return nil, err
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		if database.IsBusy(err) {
			return nil, fmt.Errorf("%w: %v", ErrLockTimeout, err)
		}
		return nil, err
	}
	defer tx.Rollback()
	status, err := r.inspect(ctx, tx, table)
	if err != nil {
		return nil, err
	}
	status.Bootstrapped = !status.Initialized
	for _, m := range status.Pending {
		started := time.Now().UTC()
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			return nil, fmt.Errorf("apply %s: %w", m.FileName, err)
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO `"+table+"` (version, name, checksum, state, started_at, finished_at) VALUES (?, ?, ?, ?, ?, ?)",
			m.Version, m.Name, m.Checksum, StateSucceeded, started, time.Now().UTC()); err != nil {
			return nil, fmt.Errorf("record %s: %w", m.FileName, err)
		}
		// 自举仍单独通过 Bootstrapped 表达，保持 CLI 摘要的统计语义。
		if m.Version != 0 {
			status.Migrated = append(status.Migrated, m)
		}
	}
	status.Applied, err = r.loadApplied(ctx, tx, table)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit schema: %w", err)
	}
	status.Initialized = true
	status.Pending = nil
	status.Current = status.Applied[len(status.Applied)-1].Version
	return status, nil
}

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
	// LoadFS 已经保证了从 0000 开始连续,这里再查一遍是因为 Source 也可能是
	// 手工拼出来的。
	first := r.Source[0]
	if first.Version != 0 {
		return "", fmt.Errorf("migrate: the first migration must be version 0000, got %s", first.FileName)
	}
	if !strings.Contains(first.SQL, table) {
		return "", fmt.Errorf("migrate: %s does not create the bookkeeping table %s", first.FileName, table)
	}
	return table, nil
}

func (r *Runner) loadApplied(ctx context.Context, conn queryer, table string) ([]AppliedRecord, error) {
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

func (r *Runner) verify(applied []AppliedRecord) ([]Migration, error) {
	bySource := make(map[uint64]Migration, len(r.Source))
	for _, m := range r.Source {
		bySource[m.Version] = m
	}
	highest := r.Source[len(r.Source)-1].Version

	for i, rec := range applied {
		// applied 是按 version 排序的,而 version 又是主键,所以下标和
		// version 对不上就说明序列里缺了一行。
		if rec.Version != uint64(i) {
			return nil, fmt.Errorf("%w: version %04d is recorded but %04d is not", ErrVersionGap, rec.Version, i)
		}
		if rec.State != StateSucceeded {
			detail := ""
			if rec.ErrorText != "" {
				detail = ": " + rec.ErrorText
			}
			return nil, fmt.Errorf("%w: %04d_%s is %s%s; unexpected non-atomic migration record, inspect the database before starting again",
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

	// 两边的版本号都是从 0000 开始连续的,所以编号达到或超过已执行数量的,
	// 就是还没跑过的。
	var pending []Migration
	for _, m := range r.Source {
		if m.Version >= uint64(len(applied)) {
			pending = append(pending, m)
		}
	}
	return pending, nil
}

func tableExists(ctx context.Context, q queryer, table string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = ?", table).Scan(&n)
	return n != 0, err
}

func shortSum(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
