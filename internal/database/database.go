// database 包集中管理 SQLite 连接、写事务和 UTC 毫秒时间转换。
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"zonevault/internal/faultprobe"
	"zonevault/internal/perftrace"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// DB 将写入串行化，并为只读查询保留独立连接，避免长查询阻塞所有写入。
type DB struct {
	read  *sql.DB
	write *sql.DB
}

// Open 打开可写文件库。调用方负责在启动迁移和对账前取得实例锁。
func Open(path string) (*DB, error) { return open(path, false, true) }

// OpenExisting 打开已有可写文件库，管理命令不能通过它创建空库。
func OpenExisting(path string) (*DB, error) { return open(path, false, false) }

// OpenReadOnly 不创建数据库，不设置日志模式，也不执行迁移或对账。
func OpenReadOnly(path string) (*DB, error) { return open(path, true, false) }

func open(path string, readOnly, create bool) (*DB, error) {
	path, err := CanonicalPath(path)
	if err != nil {
		return nil, err
	}
	if !create {
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("sqlite database is not initialized: %w", err)
		}
	}
	if !readOnly {
		flags := os.O_RDWR
		if create {
			flags |= os.O_CREATE
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return nil, err
			}
		}
		if err := validateFilesystem(filepath.Dir(path)); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, flags, 0o600)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	db := &DB{}
	if !readOnly {
		db.write, err = openPool(path, false)
		if err != nil {
			return nil, err
		}
		var mode string
		if err = db.write.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil || mode != "wal" {
			db.write.Close()
			if err != nil {
				return nil, fmt.Errorf("enable sqlite WAL: %w", err)
			}
			return nil, fmt.Errorf("enable sqlite WAL: unexpected journal mode %q", mode)
		}
	}
	db.read, err = openPool(path, true)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func openPool(path string, readOnly bool) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	q.Set("mode", "rw")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Set("_txlock", "immediate")
	if readOnly {
		q.Set("mode", "ro")
		q.Set("_txlock", "deferred")
		q.Add("_pragma", "query_only(ON)")
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	limit := 1
	if readOnly {
		limit = 4
	}
	db.SetMaxOpenConns(limit)
	db.SetMaxIdleConns(limit)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// Close 先结束读连接，再关闭写连接，允许 SQLite 完成最后的 checkpoint。
func (db *DB) Close() error {
	var errs []error
	if db.read != nil {
		errs = append(errs, db.read.Close())
	}
	if db.write != nil {
		errs = append(errs, db.write.Close())
	}
	return errors.Join(errs...)
}

// PingContext 检查读连接是否可用。
func (db *DB) PingContext(ctx context.Context) error { return db.read.PingContext(ctx) }

// ExecContext 只在写连接执行 SQL，不自动重试具有外部副作用的业务操作。
func (db *DB) ExecContext(ctx context.Context, query string, args ...any) (result sql.Result, err error) {
	if perftrace.Enabled {
		start := perftrace.Now()
		defer func() { perftrace.SQL("exec", start, err) }()
	}
	if db.write == nil {
		return nil, errors.New("sqlite database is read-only")
	}
	if faultprobe.Enabled {
		if err := faultprobe.SQLBoundary("sqlite.exec.before", query); err != nil {
			return nil, err
		}
	}
	result, err = db.write.ExecContext(ctx, query, values(args)...)
	if faultprobe.Enabled && err == nil {
		_ = faultprobe.SQLBoundary("sqlite.exec.return", query)
	}
	return result, err
}

// QueryContext 在读连接执行查询；调用方必须及时关闭结果集。
func (db *DB) QueryContext(ctx context.Context, query string, args ...any) (result *Rows, err error) {
	if perftrace.Enabled {
		start := perftrace.Now()
		defer func() { perftrace.SQL("query_open", start, err) }()
	}
	r, err := db.read.QueryContext(ctx, query, values(args)...)
	if err != nil {
		return nil, err
	}
	return &Rows{r}, nil
}

// QueryRowContext 查询一行并统一转换时间列。
func (db *DB) QueryRowContext(ctx context.Context, query string, args ...any) *Row {
	return &Row{db.read.QueryRowContext(ctx, query, values(args)...)}
}

// BeginTx 默认取得 IMMEDIATE 写事务；显式只读事务使用读连接的快照。
func (db *DB) BeginTx(ctx context.Context, opts *sql.TxOptions) (result *Tx, err error) {
	if perftrace.Enabled {
		start := perftrace.Now()
		defer func() { perftrace.SQL("begin", start, err) }()
	}
	pool := db.write
	if opts != nil && opts.ReadOnly {
		pool = db.read
	}
	if pool == nil {
		return nil, errors.New("sqlite database is read-only")
	}
	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &Tx{Tx: tx}, nil
}

// Tx 保证事务内的读取与写入使用同一个连接。
type Tx struct {
	*sql.Tx
	faultStatements []string
}

// ExecContext 在事务内执行并转换时间参数。
func (tx *Tx) ExecContext(ctx context.Context, query string, args ...any) (result sql.Result, err error) {
	if faultprobe.Enabled {
		tx.faultStatements = append(tx.faultStatements, query)
	}
	if perftrace.Enabled {
		start := perftrace.Now()
		defer func() { perftrace.SQL("tx_exec", start, err) }()
	}
	return tx.Tx.ExecContext(ctx, query, values(args)...)
}

// QueryContext 在事务内读取，不能改用 DB 的读连接池。
func (tx *Tx) QueryContext(ctx context.Context, query string, args ...any) (*Rows, error) {
	r, err := tx.Tx.QueryContext(ctx, query, values(args)...)
	if err != nil {
		return nil, err
	}
	return &Rows{r}, nil
}

// QueryRowContext 在事务内查询一行。
func (tx *Tx) QueryRowContext(ctx context.Context, query string, args ...any) *Row {
	return &Row{tx.Tx.QueryRowContext(ctx, query, values(args)...)}
}

// Rows 为时间目标增加毫秒整数转换，其余目标交给 database/sql。
type Rows struct{ *sql.Rows }

// Scan 保留 sql.Scanner（包括 UUID）的原有行为。
func (r *Rows) Scan(dest ...any) error { return r.Rows.Scan(destinations(dest)...) }

// Row 是具有相同时间转换规则的单行结果。
type Row struct{ *sql.Row }

// Scan 读取单行。
func (r *Row) Scan(dest ...any) (err error) {
	if perftrace.Enabled {
		start := perftrace.Now()
		defer func() { perftrace.SQL("row_scan", start, err) }()
	}
	return r.Row.Scan(destinations(dest)...)
}

// Commit 保持事务提交语义；专项构建可在实际提交成功后、向调用者返回前暂停。
func (tx *Tx) Commit() (err error) {
	if perftrace.Enabled {
		start := perftrace.Now()
		defer func() { perftrace.SQL("commit", start, err) }()
	}
	err = tx.Tx.Commit()
	if faultprobe.Enabled && err == nil {
		_ = faultprobe.SQLBoundary("sqlite.commit.return", strings.Join(tx.faultStatements, "\n"))
	}
	return err
}

func values(args []any) []any {
	out := make([]any, len(args))
	for i, arg := range args {
		switch v := arg.(type) {
		case time.Time:
			out[i] = v.UnixMilli()
		case *time.Time:
			if v != nil {
				out[i] = v.UnixMilli()
			}
		case sql.NullTime:
			if v.Valid {
				out[i] = v.Time.UnixMilli()
			}
		default:
			out[i] = arg
		}
	}
	return out
}

type timestamp struct{ target any }

func (s timestamp) Scan(value any) error {
	if value == nil {
		if dest, ok := s.target.(*sql.NullTime); ok {
			*dest = sql.NullTime{}
			return nil
		}
		return errors.New("cannot scan NULL into time.Time")
	}
	millis, ok := value.(int64)
	if !ok {
		return fmt.Errorf("expected sqlite integer timestamp, got %T", value)
	}
	t := time.UnixMilli(millis).UTC()
	switch dest := s.target.(type) {
	case *time.Time:
		*dest = t
	case *sql.NullTime:
		*dest = sql.NullTime{Time: t, Valid: true}
	}
	return nil
}

func destinations(dest []any) []any {
	for i, target := range dest {
		switch target.(type) {
		case *time.Time, *sql.NullTime:
			dest[i] = timestamp{target}
		}
	}
	return dest
}

// IsDuplicateKey 只把唯一键和主键冲突映射为业务重名，不吞掉其它约束错误。
func IsDuplicateKey(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && (e.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || e.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY)
}

// IsBusy 供错误路径和验证区分数据库锁竞争与其它 I/O 错误。
func IsBusy(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && (e.Code()&255 == sqlite3.SQLITE_BUSY || e.Code()&255 == sqlite3.SQLITE_LOCKED)
}
