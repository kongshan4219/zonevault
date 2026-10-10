// messages 包实现 docs/slices/24-write-failure-notifications.md:zonewrite
// 静默丢弃写入/落地失败时,给触发失败的用户一个前台可见的消息通知。只覆盖
// "谁的、哪个路径、什么时候、读没读"这四个字段,不存原始错误文本——展示的
// 友好文案("上传失败，请重新上传")是固定的,由前端拼路径渲染,不需要存储。
package messages

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/database"
	"zonevault/internal/idgen"
)

// identifierPattern 和其它包同名变量是同一个思路:防住拼接进 SQL 文本的
// 表名,只有测试 fixture 会覆盖默认值。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// Service 持有失败消息读写要用到的依赖,和 zonewrite.Service/uploadcache.Service
// 同一个注入风格。DB 必须显式设置;Table 未设置时取默认值,测试用 zvtest_
// 前缀表。
type Service struct {
	DB *database.DB

	Table string // 默认 "failure_messages"

	// Now 默认是 time.Now。
	Now func() time.Time
}

// Kind 区分消息来源(docs/slices/37-s3-scheduled-sync.md §4.3/§5.2):
// KindWriteFailure 是切片 24 既有的上传/落地静默失败,KindSyncFailure 是
// 本切片新增的定时同步失败。
const (
	KindWriteFailure = "write_failure"
	KindSyncFailure  = "sync_failure"
)

// Message 是某条消息的读出形态。Path/Detail 互斥:Kind=write_failure 时
// Path 有值、Detail 为空字符串;Kind=sync_failure 时相反——空字符串代表
// 数据库里的 NULL(和本代码库其它地方"空字符串代表未设置"的既有约定一致,
// 见 internal/s3sync 的 Region/SecretAccessKey 处理)。
type Message struct {
	ID        uuid.UUID
	Kind      string
	Path      string
	Detail    string
	CreatedAt time.Time
	Read      bool
}

type resolved struct {
	db    *database.DB
	table string
	now   func() time.Time
}

func defaultOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func (s *Service) resolve() (*resolved, error) {
	if s.DB == nil {
		return nil, errors.New("messages: no database handle")
	}
	table := defaultOr(s.Table, "failure_messages")
	if !identifierPattern.MatchString(table) {
		return nil, fmt.Errorf("messages: invalid table name %q", table)
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	return &resolved{db: s.DB, table: table, now: now}, nil
}

// RecordFailure 插入一条失败消息。调用方(zonewrite 的两处静默丢弃点)拿到
// 非 nil 的 error 后只应该记日志,不能让"记录消息失败"升级成新的阻断——这是
// 锦上添花的可见性补充,不是关键路径(docs/slices/24-write-failure-notifications.md §1)。
func (s *Service) RecordFailure(ctx context.Context, userID uuid.UUID, path string) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	id := idgen.New()
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (id, user_id, kind, path, detail, created_at) VALUES (?, ?, ?, ?, NULL, ?)", cfg.table),
		id[:], userID[:], KindWriteFailure, path, cfg.now().UTC(),
	); err != nil {
		return fmt.Errorf("messages: record failure: %w", err)
	}
	return nil
}

// RecordSyncFailure 插入一条定时同步失败消息(docs/slices/
// 37-s3-scheduled-sync.md §4.3/§5.3)。调用方(s3sync 的后台调度协程)拿到
// 非 nil 的 error 后只应该记日志,不能让"记录消息失败"升级成新的阻断,和
// RecordFailure 是同一个"锦上添花不是关键路径"的既有原则。
func (s *Service) RecordSyncFailure(ctx context.Context, userID uuid.UUID, detail string) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	id := idgen.New()
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (id, user_id, kind, path, detail, created_at) VALUES (?, ?, ?, NULL, ?, ?)", cfg.table),
		id[:], userID[:], KindSyncFailure, detail, cfg.now().UTC(),
	); err != nil {
		return fmt.Errorf("messages: record sync failure: %w", err)
	}
	return nil
}

// List 返回某用户全部失败消息(按时间倒序,不分页——预期消息量很小),以及
// 当前未读数。
func (s *Service) List(ctx context.Context, userID uuid.UUID) (items []Message, unreadCount int, err error) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, 0, err
	}
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id, kind, path, detail, created_at, read_at FROM `%s` WHERE user_id = ? ORDER BY created_at DESC", cfg.table),
		userID[:],
	)
	if err != nil {
		return nil, 0, fmt.Errorf("messages: list: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m Message
		var path, detail sql.NullString
		var readAt sql.NullTime
		if err := rows.Scan(&m.ID, &m.Kind, &path, &detail, &m.CreatedAt, &readAt); err != nil {
			return nil, 0, fmt.Errorf("messages: list scan: %w", err)
		}
		m.Path = path.String
		m.Detail = detail.String
		m.Read = readAt.Valid
		if !m.Read {
			unreadCount++
		}
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("messages: list rows: %w", err)
	}
	return items, unreadCount, nil
}

// MarkAllRead 把某用户当前全部未读消息标记已读,消息本身仍保留(不删除),
// 前台展开消息面板时调用(docs/slices/24-write-failure-notifications.md §3)。
func (s *Service) MarkAllRead(ctx context.Context, userID uuid.UUID) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET read_at = ? WHERE user_id = ? AND read_at IS NULL", cfg.table),
		cfg.now().UTC(), userID[:],
	); err != nil {
		return fmt.Errorf("messages: mark all read: %w", err)
	}
	return nil
}

// Clear 删除某用户的全部消息记录("清空"按钮)。
func (s *Service) Clear(ctx context.Context, userID uuid.UUID) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE user_id = ?", cfg.table),
		userID[:],
	); err != nil {
		return fmt.Errorf("messages: clear: %w", err)
	}
	return nil
}
