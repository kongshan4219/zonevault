// auth 包实现切片 01 的登录能力:对照 users 表校验密码、处理连续失败锁定,
// 以及基于 sessions 表的会话签发/注销。确认过的设计见 docs/slices/01-login.md。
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

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"zonevault/internal/database"
)

// 下面这些是返回给 HTTP 层的错误码。它们是 docs/slices/01-login.md §5 里定义
// 的稳定 ASCII 值;客户端按 Code 分支处理,绝不依赖人类可读的 message。
const (
	CodeInvalidRequest     = "INVALID_REQUEST"
	CodeInvalidCredentials = "INVALID_CREDENTIALS"
	CodeAccountLocked      = "ACCOUNT_LOCKED"
	CodeAccountDisabled    = "ACCOUNT_DISABLED"
	// CodePasswordResetRequired 在切片 19(docs/slices/19-web-change-password.md
	// §4)之前只用在登录阶段;现在含义转移成"受保护接口的强制改密拦截"——
	// 登录本身不再因为这个原因失败,改成受保护接口在会话校验通过之后才检查。
	CodePasswordResetRequired = "PASSWORD_RESET_REQUIRED"
	// CodeNotAuthenticated 是切片 03(docs/slices/03-session-restore.md)里
	// CheckSession 的失败结果:没带 Cookie,或 Cookie 对应的会话不存在/已过期。
	CodeNotAuthenticated = "NOT_AUTHENTICATED"
	// 下面四个是切片 04(docs/slices/04-admin-console.md §5)后台管理接口新增的
	// 错误码。
	CodeForbidden        = "FORBIDDEN"          // 会话有效但 is_admin = FALSE
	CodeUsernameTaken    = "USERNAME_TAKEN"     // 新建用户时用户名已存在
	CodeUserNotFound     = "USER_NOT_FOUND"     // 目标用户 id 不存在
	CodeCannotModifySelf = "CANNOT_MODIFY_SELF" // 停用/取消自己的管理员身份(防自锁,见 §4.7)
	// 下面三个是切片 05(docs/slices/05-super-admin-protection.md §4)新增的
	// 错误码,统称"管理员权限保护"。
	// CodeCannotModifySuperAdmin:目标账号是唯一超级管理员 admin,且发起者不是
	// admin 本人。
	CodeCannotModifySuperAdmin = "CANNOT_MODIFY_SUPER_ADMIN"
	// CodeCannotModifyAdmin:目标账号 is_admin=TRUE 但不是 admin,且发起者既不
	// 是目标本人、也不是 admin 本人——管理员之间不能互相操作,只有 admin 能管
	// 其它管理员。
	CodeCannotModifyAdmin = "CANNOT_MODIFY_ADMIN"
	// CodeCannotGrantAdmin:请求要把目标设为管理员(新建用户 isAdmin=true,或
	// 角色接口把一个当前不是管理员的账号设为管理员),且发起者不是 admin 本人
	// ——授予管理员权限收紧为只有 admin 能做。
	CodeCannotGrantAdmin = "CANNOT_GRANT_ADMIN"
	// CodeInternal 不属于本切片设计好的状态机;它用来描述上面这些有限的登录
	// 结果都无法覆盖的、意料之外的数据库/传输层故障。
	CodeInternal = "INTERNAL_ERROR"
	// CodeOldPasswordIncorrect 是切片 19(docs/slices/19-web-change-password.md
	// §4)新增的错误码,专属 ChangePassword:currentPassword 与当前
	// password_hash 不匹配。
	CodeOldPasswordIncorrect = "OLD_PASSWORD_INCORRECT"
)

// 账号状态,存在 users.state 里。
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

	// sessionTokenBytes 是会话 token 底层随机字节的长度;32 字节的熵和这个
	// 代码库里 migrate.go 那种校验和风格的十六进制字段是同一个量级。
	sessionTokenBytes = 32
)

// identifierPattern 用来防住拼接进 SQL 文本的表名;它和 internal/migrate 的
// 检查是一样的思路,因为表名是标识符,没法用绑定参数。只有测试 fixture 会覆盖
// 默认值,但这个检查还是留着,这样一旦写错就会立刻报错,而不是拼出畸形 SQL。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// LoginError 是 Login 在任何非成功结果下返回的错误。
type LoginError struct {
	Code        string
	LockedUntil time.Time // 只有 Code == CodeAccountLocked 时才有意义
	Err         error     // 只有 Code == CodeInternal 时才有意义
}

func (e *LoginError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("auth: %s: %v", e.Code, e.Err)
	}
	return "auth: " + e.Code
}

func (e *LoginError) Unwrap() error { return e.Err }

// LoginResult 是 Login 成功时返回的结果。
type LoginResult struct {
	SessionToken string // 原始 token;服务端只存它的 SHA-256
	ExpiresAt    time.Time
	IsAdmin      bool // 对应 users.is_admin,决定 Web 端是否展示后台管理入口
	IsSuperAdmin bool // 用户名是唯一超级管理员 admin;不新增角色字段
	// MustChangePassword 对应 users.must_change_password(切片 19,
	// docs/slices/19-web-change-password.md §1):为 true 时前端要强制跳转到
	// 改密页,登录本身不再因为这个原因拒发会话。
	MustChangePassword bool
}

// Service 实现 docs/slices/01-login.md 里描述的登录/登出业务逻辑。
type Service struct {
	DB *database.DB

	// UsersTable 和 SessionsTable 默认是 "users" 和 "sessions"。测试会把它们
	// 指向 zvtest_<pid>_<n>_ 前缀的表,这样就不会碰到真正的业务表
	// (AGENTS.md §6)。
	UsersTable    string
	SessionsTable string

	// Now 默认是 time.Now。测试会覆盖它来控制锁定相关的时间判断。
	Now func() time.Time

	// LockThreshold、LockDuration 和 SessionTTL 默认取
	// docs/slices/01-login.md §4/§1 确认过的值:连续失败 5 次、锁定 15
	// 分钟、会话 12 小时。
	LockThreshold uint
	LockDuration  time.Duration
	SessionTTL    time.Duration
}

type resolved struct {
	db            *database.DB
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

// Login 实现 docs/slices/01-login.md §5 的 POST /api/v1/auth/login 以及 §4
// 的锁定规则。username/password 会先去掉首尾空白;去空白后为空一律是服务端的
// INVALID_REQUEST,不管客户端有没有先做过校验。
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

	// bcrypt 不持有 SQLite 写事务。哈希变化时重新验证，避免凭旧密码创建会话。
	for attempt := 0; attempt < 3; attempt++ {
		var expectedHash string
		err := cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT password_hash FROM `%s` WHERE username = ?", cfg.usersTable), username).Scan(&expectedHash)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, &LoginError{Code: CodeInvalidCredentials}
		}
		if err != nil {
			return nil, &LoginError{Code: CodeInternal, Err: err}
		}
		matches := bcrypt.CompareHashAndPassword([]byte(expectedHash), []byte(password)) == nil
		result, loginErr := loginWithHash(ctx, cfg, username, expectedHash, matches)
		if loginErr == nil || !errors.Is(loginErr.Err, errPasswordChanged) {
			return result, loginErr
		}
	}
	return nil, &LoginError{Code: CodeInternal, Err: errPasswordChanged}
}

var errPasswordChanged = errors.New("password changed during authentication")

// loginWithHash 在短写事务内核对计算依据，并读取最新账号状态和失败次数。
func loginWithHash(ctx context.Context, cfg *resolved, username, expectedHash string, matches bool) (*LoginResult, *LoginError) {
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
		id           uuid.UUID
		passwordHash string
		state        string
		mustChange   bool
		isAdmin      bool
		failedCount  uint
		lockedUntil  sql.NullTime
	)
	row := tx.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT id, password_hash, state, must_change_password, is_admin, failed_login_count, locked_until"+
			" FROM `%s` WHERE username = ?", cfg.usersTable), username)
	if err := row.Scan(&id, &passwordHash, &state, &mustChange, &isAdmin, &failedCount, &lockedUntil); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// 和密码错误返回同样的结果:不能让调用方从响应里判断出这个
			// 用户名是否存在(§5)。
			return nil, &LoginError{Code: CodeInvalidCredentials}
		}
		return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("look up %s: %w", username, err)}
	}

	if passwordHash != expectedHash {
		return nil, &LoginError{Code: CodeInternal, Err: errPasswordChanged}
	}

	now := cfg.now()

	if lockedUntil.Valid && lockedUntil.Time.After(now) {
		return nil, &LoginError{Code: CodeAccountLocked, LockedUntil: lockedUntil.Time}
	}
	if lockedUntil.Valid {
		// 锁定已经过期:在判断这次尝试之前先重置,这样它拿到的是完整的
		// 机会次数,而不是接着一个陈旧的计数继续算。
		failedCount = 0
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			"UPDATE `%s` SET failed_login_count = 0, locked_until = NULL, updated_at = ? WHERE id = ?",
			cfg.usersTable), now, id[:]); err != nil {
			return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("clear expired lock: %w", err)}
		}
	}

	if !matches {
		failedCount++
		if failedCount >= cfg.lockThreshold {
			until := now.Add(cfg.lockDuration)
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(
				"UPDATE `%s` SET failed_login_count = ?, locked_until = ?, updated_at = ? WHERE id = ?",
				cfg.usersTable), failedCount, until, now, id[:]); err != nil {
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
			cfg.usersTable), failedCount, now, id[:]); err != nil {
			return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("record failure: %w", err)}
		}
		if err := tx.Commit(); err != nil {
			return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("commit: %w", err)}
		}
		committed = true
		return nil, &LoginError{Code: CodeInvalidCredentials}
	}

	// 密码匹配。不管接下来走哪个分支,上面暂存的锁定重置都要提交:
	// 锁定本来就是自然过期的,所以不管账号处于什么状态,把这次重置落盘
	// 都是对的。
	if state == StateDisabled {
		if err := tx.Commit(); err != nil {
			return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("commit: %w", err)}
		}
		committed = true
		return nil, &LoginError{Code: CodeAccountDisabled}
	}
	token, tokenHash, err := newSessionToken()
	if err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: err}
	}
	expiresAt := now.Add(cfg.sessionTTL)

	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET failed_login_count = 0, locked_until = NULL, last_login_at = ?, updated_at = ? WHERE id = ?",
		cfg.usersTable), now, now, id[:]); err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("record success: %w", err)}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)",
		cfg.sessionsTable), tokenHash, id[:], expiresAt, now); err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("create session: %w", err)}
	}
	if err := tx.Commit(); err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("commit: %w", err)}
	}
	committed = true
	return &LoginResult{
		SessionToken:       token,
		ExpiresAt:          expiresAt,
		IsAdmin:            isAdmin,
		IsSuperAdmin:       username == superAdminUsername,
		MustChangePassword: mustChange,
	}, nil
}

// SessionResult 是 CheckSession 成功时返回的结果。
type SessionResult struct {
	UserID       uuid.UUID // 对应 users.id;切片 04(docs/slices/04-admin-console.md §5)的后台管理接口用它做鉴权和防自锁判断,HTTP 响应体不下发这个字段
	Username     string    // 对应 users.username,登录响应本身不带,只有刷新场景需要
	IsAdmin      bool
	IsSuperAdmin bool // 由同一次查询得到的 username 与唯一超级管理员用户名比较得出
	// MustChangePassword 见 LoginResult 同名字段;requireAuthenticated/
	// requireAdmin 系列辅助函数(切片 19)靠这个字段决定要不要拦截。
	MustChangePassword bool
}

// CheckSession 实现 docs/slices/03-session-restore.md §5 的
// GET /api/v1/auth/session:校验 token 对应的 sessions 行是否存在且未过期。
// 这是纯只读校验——不刷新 expires_at,也不删除/修改任何行。切片 38
// (docs/slices/38-disabled-account-session-revocation.md)在这里补上了
// users.state 检查:账号被禁用后,下一次携带旧会话 Cookie 的请求会被这里
// 直接拦下,不需要等 12 小时自然过期,也不需要主动删除 sessions 行。
func (s *Service) CheckSession(ctx context.Context, token string) (*SessionResult, *LoginError) {
	if token == "" {
		return nil, &LoginError{Code: CodeNotAuthenticated}
	}

	cfg, err := s.resolve()
	if err != nil {
		return nil, &LoginError{Code: CodeInternal, Err: err}
	}

	var (
		userID     uuid.UUID
		username   string
		state      string
		isAdmin    bool
		mustChange bool
		expiresAt  time.Time
	)
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT u.id, u.username, u.state, u.is_admin, u.must_change_password, s.expires_at"+
			" FROM `%s` s JOIN `%s` u ON u.id = s.user_id WHERE s.token_hash = ?",
		cfg.sessionsTable, cfg.usersTable), hashToken(token))
	if err := row.Scan(&userID, &username, &state, &isAdmin, &mustChange, &expiresAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, &LoginError{Code: CodeNotAuthenticated}
		}
		return nil, &LoginError{Code: CodeInternal, Err: fmt.Errorf("check session: %w", err)}
	}
	if !expiresAt.After(cfg.now()) {
		return nil, &LoginError{Code: CodeNotAuthenticated}
	}
	if state != StateActive {
		return nil, &LoginError{Code: CodeAccountDisabled}
	}
	return &SessionResult{
		UserID:             userID,
		Username:           username,
		IsAdmin:            isAdmin,
		IsSuperAdmin:       username == superAdminUsername,
		MustChangePassword: mustChange,
	}, nil
}

// Logout 实现 docs/slices/01-login.md §5 的 POST /api/v1/auth/logout:如果
// 有对应的会话行就删掉。token 为空或查无此会话都不算错误,符合这个接口
// "永远返回 200" 的约定。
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

// SessionSweepBatchSize 是 PurgeExpiredSessions 单条 DELETE 的行数上限
// (docs/slices/49-session-expiry-sweep.md §2)。分批删而不是一条语句删光,是
// 为了避免首次启动时积压的大量历史行造成一次长事务、长时间占用写连接。
const SessionSweepBatchSize = 1000

// PurgeExpiredSessions 删除全部已过期的会话行,返回本次删掉的总行数
// (docs/slices/49-session-expiry-sweep.md §2)。判定用的 cfg.now() 和
// CheckSession 里 expiresAt.After(cfg.now()) 是同一把时钟、同一个边界——被删
// 掉的行一定是 CheckSession 已经会判成 NOT_AUTHENTICATED 的行,不可能删掉任何
// 一个当前仍然有效的会话;expires_at 恰好等于当前时刻的行按严格小于保留,留给
// 下一轮。
func (s *Service) PurgeExpiredSessions(ctx context.Context) (int64, error) {
	cfg, err := s.resolve()
	if err != nil {
		return 0, err
	}
	query := fmt.Sprintf("DELETE FROM `%s` WHERE token_hash IN (SELECT token_hash FROM `%s` WHERE expires_at < ? ORDER BY expires_at LIMIT %d)", cfg.sessionsTable, cfg.sessionsTable, SessionSweepBatchSize)
	var total int64
	for {
		res, execErr := cfg.db.ExecContext(ctx, query, cfg.now())
		if execErr != nil {
			return total, fmt.Errorf("auth: purge expired sessions: %w", execErr)
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			return total, fmt.Errorf("auth: purge expired sessions: %w", raErr)
		}
		total += n
		// 没删满一批说明已经删干净了,再来一轮只会是一次删到 0 行的空跑。
		if n < SessionSweepBatchSize {
			return total, nil
		}
	}
}

// RunSessionSweep 阻塞运行直到 ctx 被取消,每隔 scanInterval 调一次
// PurgeExpiredSessions,和 internal/files.Service.RunTrashRetentionSweep、
// internal/s3sync.Service.RunScheduler 同一种 "go xxx.Run(ctx, interval)" 的
// 启动方式(cmd/zonevaultd/main.go)。单轮失败安静跳过,下一轮再试,不能让后台
// 协程的一次性错误变成整个进程的阻断。
func (s *Service) RunSessionSweep(ctx context.Context, scanInterval time.Duration) {
	ticker := time.NewTicker(scanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = s.PurgeExpiredSessions(ctx)
		}
	}
}

// ChangePassword 实现 docs/slices/19-web-change-password.md §4/§5 的
// POST /api/v1/auth/change-password。currentToken 是发起这次请求的会话
// token,改密成功后 DELETE 其它会话时要排除它,让当前这次请求继续有效。
// 主动改密和强制改密(must_change_password=TRUE)走同一条 UPDATE 语句,不
// 分支判断改密前的值——改密成功后统一置 FALSE。
func (s *Service) ChangePassword(ctx context.Context, userID uuid.UUID, currentPassword, newPassword, currentToken string) *LoginError {
	if currentPassword == "" || len(newPassword) < minPasswordLength {
		return &LoginError{Code: CodeInvalidRequest}
	}

	cfg, err := s.resolve()
	if err != nil {
		return &LoginError{Code: CodeInternal, Err: err}
	}

	// 新密码的计算同样在写事务外完成。每次提交都核对旧哈希，不能覆盖并发改密。
	var newHash []byte
	for attempt := 0; attempt < 3; attempt++ {
		var expectedHash string
		if err := cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT password_hash FROM `%s` WHERE id = ?", cfg.usersTable), userID[:]).Scan(&expectedHash); err != nil {
			return &LoginError{Code: CodeInternal, Err: err}
		}
		if bcrypt.CompareHashAndPassword([]byte(expectedHash), []byte(currentPassword)) != nil {
			return &LoginError{Code: CodeOldPasswordIncorrect}
		}
		if newHash == nil {
			newHash, err = bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
			if err != nil {
				return &LoginError{Code: CodeInternal, Err: err}
			}
		}
		changeErr := changePasswordWithHash(ctx, cfg, userID, currentToken, expectedHash, string(newHash))
		if changeErr == nil || !errors.Is(changeErr.Err, errPasswordChanged) {
			return changeErr
		}
	}
	return &LoginError{Code: CodeInternal, Err: errPasswordChanged}
}

// changePasswordWithHash 将密码更新与其它会话撤销原子提交。
func changePasswordWithHash(ctx context.Context, cfg *resolved, userID uuid.UUID, currentToken, expectedHash, newHash string) *LoginError {
	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return &LoginError{Code: CodeInternal, Err: fmt.Errorf("begin: %w", err)}
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()

	var passwordHash string
	row := tx.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT password_hash FROM `%s` WHERE id = ?", cfg.usersTable), userID[:])
	if err := row.Scan(&passwordHash); err != nil {
		return &LoginError{Code: CodeInternal, Err: fmt.Errorf("look up user %s: %w", userID, err)}
	}
	if passwordHash != expectedHash {
		return &LoginError{Code: CodeInternal, Err: errPasswordChanged}
	}
	now := cfg.now()
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET password_hash = ?, must_change_password = FALSE, updated_at = ? WHERE id = ?",
		cfg.usersTable), string(newHash), now, userID[:]); err != nil {
		return &LoginError{Code: CodeInternal, Err: fmt.Errorf("update password: %w", err)}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE user_id = ? AND token_hash != ?",
		cfg.sessionsTable), userID[:], hashToken(currentToken)); err != nil {
		return &LoginError{Code: CodeInternal, Err: fmt.Errorf("clear other sessions: %w", err)}
	}
	if err := tx.Commit(); err != nil {
		return &LoginError{Code: CodeInternal, Err: fmt.Errorf("commit: %w", err)}
	}
	committed = true
	return nil
}

// newSessionToken 返回一个新的随机 token,以及它在 sessions 表里对应存的哈希。
// 原始 token 只会出现在响应的 Cookie 里。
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
