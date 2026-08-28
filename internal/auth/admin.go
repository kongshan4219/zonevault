// 本文件实现 docs/slices/04-admin-console.md §4/§5/§6 的后台用户管理业务逻辑:
// 列表、新建、停用/启用、角色切换、重置密码,全部只读写已确认的 users 表,
// 零 schema 改动。
package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"golang.org/x/crypto/bcrypt"
)

const (
	// minPasswordLength 是新建用户/原型输入框提示的"至少 8 位",本切片新定的
	// 最小密码策略(docs/slices/04-admin-console.md §4.3),此前系统没有任何
	// 地方校验密码长度。
	minPasswordLength = 8

	// generatedPasswordLength/generatedPasswordCharset 是重置密码时生成的
	// 一次性随机密码的长度和字符集(§4.6)。
	generatedPasswordLength  = 16
	generatedPasswordCharset = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

	// mysqlErrDuplicateEntry 是 MySQL 唯一键冲突的错误码,用来把
	// uq_users_username 冲突映射成 CodeUsernameTaken。
	mysqlErrDuplicateEntry = 1062

	defaultPageSize = 20
	maxPageSize     = 100
)

// AdminError 是本文件所有方法在非成功情况下返回的错误,和 LoginError 是同一种
// 形状,单独取名是因为这里的错误码集合(见 auth.go 顶部常量)和登录流程的
// 错误码集合是两回事。
type AdminError struct {
	Code string
	Err  error // 只有 Code == CodeInternal 时才有意义
}

func (e *AdminError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("auth: %s: %v", e.Code, e.Err)
	}
	return "auth: " + e.Code
}

func (e *AdminError) Unwrap() error { return e.Err }

// AdminUser 是 ListUsers/CreateUser 返回的一行,对应
// docs/slices/04-admin-console.md §5 的响应形状。
type AdminUser struct {
	ID          uint64
	Username    string
	IsAdmin     bool
	State       string // ACTIVE / DISABLED
	Locked      bool   // 派生字段:locked_until 是否仍在 Now() 之后(见 §4.2)
	LockedUntil *time.Time
	LastLoginAt *time.Time
	CreatedAt   time.Time
}

// ListUsersParams 是 ListUsers 的查询条件(§4.1)。
type ListUsersParams struct {
	Query    string // 用户名子串,调用方已 TrimSpace
	Status   string // "all"/"active"/"disabled"/"locked",空字符串按 "all" 处理
	Page     int    // 从 1 开始,<=0 按 1 处理
	PageSize int    // <=0 按 defaultPageSize 处理,超过 maxPageSize 截断
}

// ListUsersResult 是 ListUsers 的成功结果。
type ListUsersResult struct {
	Items []AdminUser
	Total int
}

// ListUsers 实现 docs/slices/04-admin-console.md §5 的
// GET /api/v1/admin/users。
func (s *Service) ListUsers(ctx context.Context, p ListUsersParams) (*ListUsersResult, *AdminError) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, &AdminError{Code: CodeInternal, Err: err}
	}

	page := p.Page
	if page < 1 {
		page = 1
	}
	pageSize := p.PageSize
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	if pageSize > maxPageSize {
		pageSize = maxPageSize
	}

	now := cfg.now()
	statusClause, statusArgs := statusFilterClause(p.Status, now)
	where := "(? = '' OR username LIKE CONCAT('%', ?, '%')) AND (" + statusClause + ")"
	whereArgs := append([]any{p.Query, p.Query}, statusArgs...)

	var total int
	countQuery := fmt.Sprintf("SELECT COUNT(*) FROM `%s` WHERE %s", cfg.usersTable, where)
	if err := cfg.db.QueryRowContext(ctx, countQuery, whereArgs...).Scan(&total); err != nil {
		return nil, &AdminError{Code: CodeInternal, Err: fmt.Errorf("count users: %w", err)}
	}

	listQuery := fmt.Sprintf(
		"SELECT id, username, is_admin, state, locked_until, last_login_at, created_at"+
			" FROM `%s` WHERE %s ORDER BY created_at ASC, id ASC LIMIT ? OFFSET ?",
		cfg.usersTable, where)
	listArgs := append(append([]any{}, whereArgs...), pageSize, (page-1)*pageSize)
	rows, err := cfg.db.QueryContext(ctx, listQuery, listArgs...)
	if err != nil {
		return nil, &AdminError{Code: CodeInternal, Err: fmt.Errorf("list users: %w", err)}
	}
	defer rows.Close()

	items := []AdminUser{}
	for rows.Next() {
		var (
			u           AdminUser
			lockedUntil sql.NullTime
			lastLoginAt sql.NullTime
		)
		if err := rows.Scan(&u.ID, &u.Username, &u.IsAdmin, &u.State, &lockedUntil, &lastLoginAt, &u.CreatedAt); err != nil {
			return nil, &AdminError{Code: CodeInternal, Err: fmt.Errorf("scan user row: %w", err)}
		}
		if lockedUntil.Valid {
			t := lockedUntil.Time
			u.LockedUntil = &t
			u.Locked = t.After(now)
		}
		if lastLoginAt.Valid {
			t := lastLoginAt.Time
			u.LastLoginAt = &t
		}
		items = append(items, u)
	}
	if err := rows.Err(); err != nil {
		return nil, &AdminError{Code: CodeInternal, Err: fmt.Errorf("iterate user rows: %w", err)}
	}
	return &ListUsersResult{Items: items, Total: total}, nil
}

// statusFilterClause 把 §4.1 的四个状态筛选值翻译成 SQL 条件片段。status 只
// 来自服务端已知的固定枚举(不是拼接用户输入的 SQL 文本),分支之外一律按
// "all" 处理。
func statusFilterClause(status string, now time.Time) (clause string, args []any) {
	switch status {
	case "active":
		return "state = 'ACTIVE' AND (locked_until IS NULL OR locked_until <= ?)", []any{now}
	case "disabled":
		return "state = 'DISABLED'", nil
	case "locked":
		return "state = 'ACTIVE' AND locked_until IS NOT NULL AND locked_until > ?", []any{now}
	default:
		return "1 = 1", nil
	}
}

// CreateUserParams 是 CreateUser 的请求参数(§4.3)。
type CreateUserParams struct {
	Username           string
	Password           string // 明文,长度校验见下方
	IsAdmin            bool
	MustChangePassword bool
}

// CreateUser 实现 docs/slices/04-admin-console.md §5 的
// POST /api/v1/admin/users。用户名唯一性由数据库唯一键
// (uq_users_username)兜底,不在应用层重复查重(§4.3)。
func (s *Service) CreateUser(ctx context.Context, p CreateUserParams) (*AdminUser, *AdminError) {
	username := strings.TrimSpace(p.Username)
	if username == "" || len(p.Password) < minPasswordLength {
		return nil, &AdminError{Code: CodeInvalidRequest}
	}

	cfg, err := s.resolve()
	if err != nil {
		return nil, &AdminError{Code: CodeInternal, Err: err}
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(p.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, &AdminError{Code: CodeInternal, Err: fmt.Errorf("hash password: %w", err)}
	}

	now := cfg.now()
	res, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (username, password_hash, state, must_change_password, is_admin, failed_login_count, created_at, updated_at)"+
			" VALUES (?, ?, ?, ?, ?, 0, ?, ?)",
		cfg.usersTable), username, string(hash), StateActive, p.MustChangePassword, p.IsAdmin, now, now)
	if err != nil {
		if isDuplicateKeyErr(err) {
			return nil, &AdminError{Code: CodeUsernameTaken}
		}
		return nil, &AdminError{Code: CodeInternal, Err: fmt.Errorf("insert user: %w", err)}
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, &AdminError{Code: CodeInternal, Err: fmt.Errorf("last insert id: %w", err)}
	}
	return &AdminUser{
		ID:        uint64(id),
		Username:  username,
		IsAdmin:   p.IsAdmin,
		State:     StateActive,
		CreatedAt: now,
	}, nil
}

// SetUserEnabled 实现 §5 的 POST .../{id}/disable 与 .../{id}/enable:只改
// state 这一个字段(§4.4)。enabled=false 且 targetID 等于 actingUserID 时拒绝
// (防自锁,§4.7)——这条校验必须在服务端独立生效,不能只靠前端隐藏按钮。
func (s *Service) SetUserEnabled(ctx context.Context, actingUserID, targetID uint64, enabled bool) *AdminError {
	if !enabled && targetID == actingUserID {
		return &AdminError{Code: CodeCannotModifySelf}
	}
	cfg, err := s.resolve()
	if err != nil {
		return &AdminError{Code: CodeInternal, Err: err}
	}
	state := StateActive
	if !enabled {
		state = StateDisabled
	}
	res, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET state = ?, updated_at = ? WHERE id = ?", cfg.usersTable),
		state, cfg.now(), targetID)
	if err != nil {
		return &AdminError{Code: CodeInternal, Err: fmt.Errorf("update state: %w", err)}
	}
	return checkRowsAffected(res)
}

// SetUserRole 实现 §5 的 POST .../{id}/role:只改 is_admin 这一个字段
// (§4.5)。isAdmin=false 且 targetID 等于 actingUserID 时拒绝(防自锁,§4.7)。
func (s *Service) SetUserRole(ctx context.Context, actingUserID, targetID uint64, isAdmin bool) *AdminError {
	if !isAdmin && targetID == actingUserID {
		return &AdminError{Code: CodeCannotModifySelf}
	}
	cfg, err := s.resolve()
	if err != nil {
		return &AdminError{Code: CodeInternal, Err: err}
	}
	res, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET is_admin = ?, updated_at = ? WHERE id = ?", cfg.usersTable),
		isAdmin, cfg.now(), targetID)
	if err != nil {
		return &AdminError{Code: CodeInternal, Err: fmt.Errorf("update role: %w", err)}
	}
	return checkRowsAffected(res)
}

// ResetUserPassword 实现 §5 的 POST .../{id}/reset-password(§4.6):生成一个
// 随机密码,写回 password_hash,并强制 must_change_password = TRUE(不管重置前
// 是什么值——这是一次性密码,必须逼着换成本人自己设的密码)。返回的明文密码
// 只在这一次调用里出现,函数返回后不再持有,调用方(HTTP 层)也不能落库或写
// 日志。
func (s *Service) ResetUserPassword(ctx context.Context, targetID uint64) (string, *AdminError) {
	cfg, err := s.resolve()
	if err != nil {
		return "", &AdminError{Code: CodeInternal, Err: err}
	}
	password, err := generateRandomPassword()
	if err != nil {
		return "", &AdminError{Code: CodeInternal, Err: err}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", &AdminError{Code: CodeInternal, Err: fmt.Errorf("hash generated password: %w", err)}
	}
	res, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET password_hash = ?, must_change_password = TRUE, updated_at = ? WHERE id = ?",
		cfg.usersTable), string(hash), cfg.now(), targetID)
	if err != nil {
		return "", &AdminError{Code: CodeInternal, Err: fmt.Errorf("update password: %w", err)}
	}
	if adminErr := checkRowsAffected(res); adminErr != nil {
		return "", adminErr
	}
	return password, nil
}

// checkRowsAffected 把"UPDATE 影响 0 行"翻译成 CodeUserNotFound——目标 id 不
// 存在是这几个按 id 操作的接口唯一会导致零行受影响的原因。
func checkRowsAffected(res sql.Result) *AdminError {
	n, err := res.RowsAffected()
	if err != nil {
		return &AdminError{Code: CodeInternal, Err: fmt.Errorf("rows affected: %w", err)}
	}
	if n == 0 {
		return &AdminError{Code: CodeUserNotFound}
	}
	return nil
}

// isDuplicateKeyErr 判断这个 MySQL 错误是不是唯一键冲突(1062),用来把
// uq_users_username 冲突映射成 CodeUsernameTaken,而不是笼统的 CodeInternal。
func isDuplicateKeyErr(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == mysqlErrDuplicateEntry
}

// generateRandomPassword 生成 §4.6 描述的一次性随机密码:
// crypto/rand + 拒绝取样,避免 256 不能被字符集大小整除带来的模偏差
// (charset 62 个字符,取样上界降到 248,拒绝概率约 3%)。
func generateRandomPassword() (string, error) {
	const maxByte = 256 - (256 % len(generatedPasswordCharset))
	out := make([]byte, generatedPasswordLength)
	buf := make([]byte, 1)
	for i := range out {
		for {
			if _, err := rand.Read(buf); err != nil {
				return "", fmt.Errorf("generate random password: %w", err)
			}
			if int(buf[0]) < maxByte {
				out[i] = generatedPasswordCharset[int(buf[0])%len(generatedPasswordCharset)]
				break
			}
		}
	}
	return string(out), nil
}
