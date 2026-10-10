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

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"zonevault/internal/database"
	"zonevault/internal/idgen"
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

	defaultPageSize = 20
	maxPageSize     = 100

	// superAdminUsername 是唯一超级管理员账号的用户名,硬编码识别
	// (docs/slices/05-super-admin-protection.md §1 决策 1:系统没有更换超级
	// 管理员或改用户名的需求,不为假设的未来场景加字段)。
	superAdminUsername = "admin"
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
	ID          uuid.UUID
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

	// ViewerUserID/ViewerIsSuperAdmin 描述"谁在看这个列表"
	// (docs/slices/15-admin-list-scope.md §1/§3):ViewerIsSuperAdmin=true 时不
	// 收紧,返回所有行;为 false 时只返回"查看者自己"+ 所有 is_admin=false 的行,
	// 唯一超级管理员 admin 和其它管理员账号都不出现。两个字段要求调用方显式
	// 传入,不依赖零值语义——漏传时 ViewerIsSuperAdmin 的零值 false 会让结果
	// 收紧到几乎看不到任何行(fail-closed),不会意外泄露管理员账号信息。
	ViewerUserID       uuid.UUID
	ViewerIsSuperAdmin bool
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
	scopeClause, scopeArgs := viewerScopeClause(p.ViewerIsSuperAdmin, p.ViewerUserID)
	where := "(? = '' OR username GLOB ?) AND (" + statusClause + ") AND (" + scopeClause + ")"
	whereArgs := append([]any{p.Query, usernameGlob(p.Query)}, statusArgs...)
	whereArgs = append(whereArgs, scopeArgs...)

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

// viewerScopeClause 把"谁在看列表"翻译成 SQL 条件片段
// (docs/slices/15-admin-list-scope.md §1/§3):超级管理员不收紧;普通管理员
// 只能看到自己这一行和所有非管理员账号,唯一超级管理员和其它管理员账号都被
// 排除在外。
func viewerScopeClause(viewerIsSuperAdmin bool, viewerUserID uuid.UUID) (clause string, args []any) {
	if viewerIsSuperAdmin {
		return "1 = 1", nil
	}
	return "(is_admin = FALSE OR id = ?)", []any{viewerUserID[:]}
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
// (uq_users_username)兜底,不在应用层重复查重(§4.3)。p.IsAdmin=true 时,
// 发起者不是唯一超级管理员 admin 会被拒绝(docs/slices/05-super-admin-protection.md
// §4:授予管理员权限收紧为只有 admin 能做,新建时勾选管理员是"授予"的一种)。
func (s *Service) CreateUser(ctx context.Context, actingUserID uuid.UUID, p CreateUserParams) (*AdminUser, *AdminError) {
	username := strings.TrimSpace(p.Username)
	if username == "" || len(p.Password) < minPasswordLength {
		return nil, &AdminError{Code: CodeInvalidRequest}
	}

	cfg, err := s.resolve()
	if err != nil {
		return nil, &AdminError{Code: CodeInternal, Err: err}
	}

	if p.IsAdmin {
		if adminErr := s.requireSuperAdminActor(ctx, cfg, cfg.db, actingUserID); adminErr != nil {
			return nil, adminErr
		}
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(p.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, &AdminError{Code: CodeInternal, Err: fmt.Errorf("hash password: %w", err)}
	}

	now := cfg.now()
	id := idgen.New()
	adminErr := adminWrite(ctx, cfg, actingUserID, func(tx *database.Tx) *AdminError {
		if p.IsAdmin {
			if e := s.requireSuperAdminActor(ctx, cfg, tx, actingUserID); e != nil {
				return e
			}
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf(
			"INSERT INTO `%s` (id, username, password_hash, state, must_change_password, is_admin, failed_login_count, created_at, updated_at)"+
				" VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)",
			cfg.usersTable), id[:], username, string(hash), StateActive, p.MustChangePassword, p.IsAdmin, now, now)
		if err != nil {
			if isDuplicateKeyErr(err) {
				return &AdminError{Code: CodeUsernameTaken}
			}
			return &AdminError{Code: CodeInternal, Err: fmt.Errorf("insert user: %w", err)}
		}
		return nil
	})
	if adminErr != nil {
		return nil, adminErr
	}

	return &AdminUser{
		ID:        id,
		Username:  username,
		IsAdmin:   p.IsAdmin,
		State:     StateActive,
		CreatedAt: now,
	}, nil
}

// adminQuery 将管理员授权查询显式绑定到当前写事务。
type adminQuery interface {
	QueryRowContext(context.Context, string, ...any) *database.Row
}

// adminWrite 在 IMMEDIATE 事务中检查权限并写入，防止目标角色在二者之间改变。
func adminWrite(ctx context.Context, cfg *resolved, actingUserID uuid.UUID, mutate func(*database.Tx) *AdminError) *AdminError {
	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return &AdminError{Code: CodeInternal, Err: fmt.Errorf("begin admin mutation: %w", err)}
	}
	defer tx.Rollback()
	// 会话中间件的快照可能已过时，必须在目标更新的同一事务里重新核对发起者。
	var isAdmin, mustChange bool
	var state string
	err = tx.QueryRowContext(ctx, fmt.Sprintf("SELECT is_admin, state, must_change_password FROM `%s` WHERE id = ?", cfg.usersTable), actingUserID[:]).Scan(&isAdmin, &state, &mustChange)
	if errors.Is(err, sql.ErrNoRows) {
		return &AdminError{Code: CodeNotAuthenticated}
	}
	if err != nil {
		return &AdminError{Code: CodeInternal, Err: fmt.Errorf("lookup admin actor: %w", err)}
	}
	if state != StateActive {
		return &AdminError{Code: CodeAccountDisabled}
	}
	if mustChange {
		return &AdminError{Code: CodePasswordResetRequired}
	}
	if !isAdmin {
		return &AdminError{Code: CodeForbidden}
	}
	if e := mutate(tx); e != nil {
		return e
	}
	if err := tx.Commit(); err != nil {
		return &AdminError{Code: CodeInternal, Err: fmt.Errorf("commit admin mutation: %w", err)}
	}
	return nil
}

// lookupUsernameAndAdmin 查询 id 对应行的 username 与 is_admin,行不存在时
// 返回 CodeUserNotFound——和这几个方法原有的"UPDATE 影响 0 行"分支是同一个
// 错误码,只是提前在这里发现。
func (s *Service) lookupUsernameAndAdmin(ctx context.Context, cfg *resolved, q adminQuery, id uuid.UUID) (username string, isAdmin bool, adminErr *AdminError) {
	err := q.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT username, is_admin FROM `%s` WHERE id = ?", cfg.usersTable), id[:]).Scan(&username, &isAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, &AdminError{Code: CodeUserNotFound}
	}
	if err != nil {
		return "", false, &AdminError{Code: CodeInternal, Err: fmt.Errorf("lookup user %s: %w", id, err)}
	}
	return username, isAdmin, nil
}

// checkAdminAuthority 实现 docs/slices/05-super-admin-protection.md §4 的
// "管理员权限保护":调用方已确认 targetID != actingUserID(操作自己走各调用方
// 自己的防自锁校验,不受这条规则限制)。
//   - 目标是唯一超级管理员 admin:一律拒绝(CANNOT_MODIFY_SUPER_ADMIN),不论
//     发起者是谁——admin 只能自己操作自己。
//   - 目标是别的管理员(is_admin=TRUE 但不是 admin):只有发起者是 admin 本人
//     才放行,否则拒绝(CANNOT_MODIFY_ADMIN)——管理员之间不能互相操作,只有
//     admin 能管其它管理员(决策 3)。
//   - 目标是普通用户:不受限制。
func (s *Service) checkAdminAuthority(ctx context.Context, cfg *resolved, q adminQuery, actingUserID uuid.UUID, targetUsername string, targetIsAdmin bool) *AdminError {
	if targetUsername == superAdminUsername {
		return &AdminError{Code: CodeCannotModifySuperAdmin}
	}
	if !targetIsAdmin {
		return nil
	}
	actingUsername, _, adminErr := s.lookupUsernameAndAdmin(ctx, cfg, q, actingUserID)
	if adminErr != nil {
		return adminErr
	}
	if actingUsername == superAdminUsername {
		return nil
	}
	return &AdminError{Code: CodeCannotModifyAdmin}
}

// requireSuperAdminActor 实现"授予管理员权限只有唯一超级管理员能做"
// (docs/slices/05-super-admin-protection.md §4 决策 4):actingUserID 对应
// 账号不是 admin 时拒绝(CANNOT_GRANT_ADMIN)。
func (s *Service) requireSuperAdminActor(ctx context.Context, cfg *resolved, q adminQuery, actingUserID uuid.UUID) *AdminError {
	actingUsername, _, adminErr := s.lookupUsernameAndAdmin(ctx, cfg, q, actingUserID)
	if adminErr != nil {
		return adminErr
	}
	if actingUsername != superAdminUsername {
		return &AdminError{Code: CodeCannotGrantAdmin}
	}
	return nil
}

// checkAdminAuthorityByID 是 checkAdminAuthority 的便利包装:先按 targetID
// 查出 username/is_admin 再校验,调用方不需要自己先查一遍。
func (s *Service) checkAdminAuthorityByID(ctx context.Context, cfg *resolved, q adminQuery, actingUserID, targetID uuid.UUID) *AdminError {
	targetUsername, targetIsAdmin, adminErr := s.lookupUsernameAndAdmin(ctx, cfg, q, targetID)
	if adminErr != nil {
		return adminErr
	}
	return s.checkAdminAuthority(ctx, cfg, q, actingUserID, targetUsername, targetIsAdmin)
}

// SetUserEnabled 实现 §5 的 POST .../{id}/disable 与 .../{id}/enable:只改
// state 这一个字段(§4.4)。enabled=false 且 targetID 等于 actingUserID 时拒绝
// (防自锁,§4.7)——这条校验必须在服务端独立生效,不能只靠前端隐藏按钮。
// targetID != actingUserID 时,停用和启用都要走 checkAdminAuthority
// (docs/slices/05-super-admin-protection.md §4"决策 2 的修订":启用不再排除
// 在外,否则一个不相干的管理员能把 admin 刚停用的另一个管理员重新启用)。
func (s *Service) SetUserEnabled(ctx context.Context, actingUserID, targetID uuid.UUID, enabled bool) *AdminError {
	if !enabled && targetID == actingUserID {
		return &AdminError{Code: CodeCannotModifySelf}
	}
	cfg, err := s.resolve()
	if err != nil {
		return &AdminError{Code: CodeInternal, Err: err}
	}
	return adminWrite(ctx, cfg, actingUserID, func(tx *database.Tx) *AdminError {
		if targetID != actingUserID {
			if adminErr := s.checkAdminAuthorityByID(ctx, cfg, tx, actingUserID, targetID); adminErr != nil {
				return adminErr
			}
		}
		state := StateActive
		if !enabled {
			state = StateDisabled
		}
		res, err := tx.ExecContext(ctx, fmt.Sprintf(
			"UPDATE `%s` SET state = ?, updated_at = ? WHERE id = ?", cfg.usersTable),
			state, cfg.now(), targetID[:])
		if err != nil {
			return &AdminError{Code: CodeInternal, Err: fmt.Errorf("update state: %w", err)}
		}
		return checkRowsAffected(res)
	})
}

// SetUserRole 实现 §5 的 POST .../{id}/role:只改 is_admin 这一个字段
// (§4.5)。isAdmin=false 且 targetID 等于 actingUserID 时拒绝(防自锁,§4.7)。
// targetID != actingUserID 时目标是管理员账号(admin 或其它管理员)一律走
// checkAdminAuthority,不区分请求体里 isAdmin 的值(docs/slices/05-super-admin-protection.md
// §4:即便是幂等的 isAdmin=true 也一并挡住)。isAdmin=true 且目标当前还不是
// 管理员时,是真正的"授予",额外要求发起者是唯一超级管理员 admin(决策 4)——
// 这条独立于上面那条,即使目标是自己(理论上不会发生,能走到这里说明发起者
// 已经是管理员)也一样检查。
func (s *Service) SetUserRole(ctx context.Context, actingUserID, targetID uuid.UUID, isAdmin bool) *AdminError {
	if !isAdmin && targetID == actingUserID {
		return &AdminError{Code: CodeCannotModifySelf}
	}
	cfg, err := s.resolve()
	if err != nil {
		return &AdminError{Code: CodeInternal, Err: err}
	}
	return adminWrite(ctx, cfg, actingUserID, func(tx *database.Tx) *AdminError {
		targetUsername, targetIsAdmin, adminErr := s.lookupUsernameAndAdmin(ctx, cfg, tx, targetID)
		if adminErr != nil {
			return adminErr
		}
		if targetID != actingUserID {
			if adminErr := s.checkAdminAuthority(ctx, cfg, tx, actingUserID, targetUsername, targetIsAdmin); adminErr != nil {
				return adminErr
			}
		}
		if isAdmin && !targetIsAdmin {
			if adminErr := s.requireSuperAdminActor(ctx, cfg, tx, actingUserID); adminErr != nil {
				return adminErr
			}
		}
		res, err := tx.ExecContext(ctx, fmt.Sprintf(
			"UPDATE `%s` SET is_admin = ?, updated_at = ? WHERE id = ?", cfg.usersTable),
			isAdmin, cfg.now(), targetID[:])
		if err != nil {
			return &AdminError{Code: CodeInternal, Err: fmt.Errorf("update role: %w", err)}
		}
		return checkRowsAffected(res)
	})
}

// ResetUserPassword 实现 §5 的 POST .../{id}/reset-password(§4.6):生成一个
// 随机密码,写回 password_hash,并强制 must_change_password = TRUE(不管重置前
// 是什么值——这是一次性密码,必须逼着换成本人自己设的密码)。返回的明文密码
// 只在这一次调用里出现,函数返回后不再持有,调用方(HTTP 层)也不能落库或写
// 日志。targetID != actingUserID 时目标是管理员账号(admin 或其它管理员)一律
// 拒绝(docs/slices/05-super-admin-protection.md §4);给自己重置密码不受
// 影响,切片 04 起就允许。
func (s *Service) ResetUserPassword(ctx context.Context, actingUserID, targetID uuid.UUID) (string, *AdminError) {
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
	// 随机数和 bcrypt 在事务外计算，权限必须在写事务内重新读取。
	adminErr := adminWrite(ctx, cfg, actingUserID, func(tx *database.Tx) *AdminError {
		if targetID != actingUserID {
			if adminErr := s.checkAdminAuthorityByID(ctx, cfg, tx, actingUserID, targetID); adminErr != nil {
				return adminErr
			}
		}
		res, err := tx.ExecContext(ctx, fmt.Sprintf(
			"UPDATE `%s` SET password_hash = ?, must_change_password = TRUE, updated_at = ? WHERE id = ?",
			cfg.usersTable), string(hash), cfg.now(), targetID[:])
		if err != nil {
			return &AdminError{Code: CodeInternal, Err: fmt.Errorf("update password: %w", err)}
		}
		if adminErr := checkRowsAffected(res); adminErr != nil {
			return adminErr
		}
		return nil
	})
	if adminErr != nil {
		return "", adminErr
	}
	return password, nil
}

// UnlockUser 实现 §5 的 POST .../{id}/unlock(docs/slices/12-admin-unlock.md
// §5):同时清零 locked_until 和 failed_login_count,与账号自然到期后的既有
// 行为一致(§1 决策 2)。目标已经处于未锁定状态时同样成功,是幂等空操作
// (§1 决策 4)。targetID != actingUserID 时目标是管理员账号一律走
// checkAdminAuthorityByID(docs/slices/05-super-admin-protection.md §4);
// 给自己解锁不受影响(§1 决策 3 的澄清,和 ResetUserPassword 同一先例)。
func (s *Service) UnlockUser(ctx context.Context, actingUserID, targetID uuid.UUID) *AdminError {
	cfg, err := s.resolve()
	if err != nil {
		return &AdminError{Code: CodeInternal, Err: err}
	}
	return adminWrite(ctx, cfg, actingUserID, func(tx *database.Tx) *AdminError {
		if targetID != actingUserID {
			if adminErr := s.checkAdminAuthorityByID(ctx, cfg, tx, actingUserID, targetID); adminErr != nil {
				return adminErr
			}
		}
		res, err := tx.ExecContext(ctx, fmt.Sprintf(
			"UPDATE `%s` SET failed_login_count = 0, locked_until = NULL, updated_at = ? WHERE id = ?",
			cfg.usersTable), cfg.now(), targetID[:])
		if err != nil {
			return &AdminError{Code: CodeInternal, Err: fmt.Errorf("unlock user: %w", err)}
		}
		return checkRowsAffected(res)
	})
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

// isDuplicateKeyErr 判断 SQLite 错误是不是主键或唯一键冲突,用来把
// uq_users_username 冲突映射成 CodeUsernameTaken,而不是笼统的 CodeInternal。
func isDuplicateKeyErr(err error) bool {
	return database.IsDuplicateKey(err)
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

// usernameGlob 保留 LIKE 的 %/_/反斜线转义规则，比较仍大小写敏感。
func usernameGlob(query string) string {
	var b strings.Builder
	b.WriteByte('*')
	escaped := false
	for _, r := range query {
		if !escaped && r == '\\' {
			escaped = true
			continue
		}
		if !escaped && r == '%' {
			b.WriteByte('*')
			continue
		}
		if !escaped && r == '_' {
			b.WriteByte('?')
			continue
		}
		switch r {
		case '*', '?', '[':
			b.WriteByte('[')
			b.WriteRune(r)
			b.WriteByte(']')
		default:
			b.WriteRune(r)
		}
		escaped = false
	}
	if escaped {
		b.WriteByte('\\')
	}
	b.WriteByte('*')
	return b.String()
}
