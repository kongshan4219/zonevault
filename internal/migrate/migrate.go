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
	// DefaultTableName 是记账表的名字,版本 0000 负责创建它。
	DefaultTableName = "schema_migrations"

	// lockName 是用来串行化并发启动的 MySQL 咨询锁名。
	// 两个实例同时启动时,不能都去执行同一个文件。
	lockName = "zonevault:schema"

	defaultLockTimeout = 30 * time.Second

	// maxErrorText 限制写入 schema_migrations.error_text 的长度上限。
	maxErrorText = 2000
)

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
	DB     *sql.DB
	Source []Migration

	// TableName 默认取 DefaultTableName。测试会把它指向自己专用的前缀表,
	// 这样就不会碰到真正的记账数据。
	TableName string

	// LockTimeout 默认取 defaultLockTimeout。
	LockTimeout time.Duration
}

// Check 用 Source 校验已记录的 schema,报告哪些还没执行,过程中不写入任何内容。
// 即便数据库从未初始化过,调用它也是安全的。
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

// Run 校验已记录的 schema,并按版本顺序把缺的都执行掉。任何一步校验失败都会在
// 执行第一条语句之前就中止。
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

// prepare 校验 Runner 本身是否合法,并返回记账表的表名。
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

// withLock 在持有咨询锁的专用连接上执行 fn。MySQL 的咨询锁是连接级别的,所以
// 加锁和释放锁必须用同一个 *sql.Conn,不能走连接池。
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
		// 尽力而为即可。关闭连接本来就会释放锁,这里只是让连接能回到池里复用。
		var released sql.NullInt64
		_ = conn.QueryRowContext(context.WithoutCancel(ctx), "SELECT RELEASE_LOCK(?)", lockName).Scan(&released)
	}()
	return fn(ctx, conn)
}

// bootstrap 无条件执行版本 0000。它会在记账表不存在时创建它,并确保这张表把
// 自己的创建过程也记录下来,这样版本 0 就不会成为校验和链条里的盲区。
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

// verify 就是那句"数据库现在的状态是不是还和我们要发布的 SQL 一致"的检查。
// 它返回还需要执行的迁移列表。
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

// apply 在真正执行之前先把这次尝试记下来,因为 MySQL 的 DDL 是隐式提交的:
// 语句执行到一半挂掉也没有事务可以回滚,FAILED 这一行就是留给修复者的唯一线索。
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
