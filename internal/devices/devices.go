// devices 包实现 docs/slices/06-device-discovery.md 第 4 节的设备发现与
// 登记业务逻辑:调用 internal/storage 做只读操作系统探测,读写第 5 节确认的
// devices 表。这一层不直接碰 /sys、/proc——它只认识 internal/storage 暴露的
// Scanner 接口,真实探测细节全部封装在那个包里。
package devices

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/go-sql-driver/mysql"

	"zonevault/internal/storage"
)

// 下面这些是返回给 HTTP 层的错误码,对应 docs/slices/06-device-discovery.md
// §4 里定义的稳定 ASCII 值。
const (
	CodeInvalidRequest             = "INVALID_REQUEST"
	CodeDeviceNotFound             = "DEVICE_NOT_FOUND"
	CodeNotHostManaged             = "NOT_HOST_MANAGED"
	CodeDeviceIDUnavailable        = "DEVICE_ID_UNAVAILABLE"
	CodeDeviceIdentityMismatch     = "DEVICE_IDENTITY_MISMATCH"
	CodeDeviceAlreadyRegistered    = "DEVICE_ALREADY_REGISTERED"
	CodeDeviceNotEligibleForFormat = "DEVICE_NOT_ELIGIBLE_FOR_FORMAT"
	CodeMkzonefsNotFound           = "MKZONEFS_NOT_FOUND"
	CodeFormatFailed               = "FORMAT_FAILED"
	CodeInternal                   = "INTERNAL_ERROR"
)

const (
	defaultDevicesTable = "devices"

	// mysqlErrDuplicateEntry 是 MySQL 唯一键冲突的错误码,用来把
	// uq_devices_device_id 冲突映射成 CodeDeviceAlreadyRegistered。
	mysqlErrDuplicateEntry = 1062
)

// identifierPattern 和 internal/auth 里的同名变量是同一个思路:防住拼接进
// SQL 文本的表名,只有测试 fixture 会覆盖默认值。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// Error 是本包所有方法在非成功情况下返回的错误,形状对齐 auth.AdminError。
type Error struct {
	Code    string
	Message string // 格式化前置校验或 mkzonefs 失败时需要原样交给 HTTP 层的消息
	Err     error  // 内部故障或命令执行错误的底层原因,不直接暴露给客户端
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("devices: %s: %v", e.Code, e.Err)
	}
	return "devices: " + e.Code
}

func (e *Error) Unwrap() error { return e.Err }

// Service 实现设备发现与登记的业务逻辑,shape 对齐 auth.Service
// (DB/表名/时钟都可注入,测试用 zvtest_ 前缀表和固定时钟)。
type Service struct {
	DB *sql.DB

	// DevicesTable 默认是 "devices"。测试会把它指向 zvtest_<pid>_<n>_
	// 前缀的表(AGENTS.md §6)。
	DevicesTable string

	// Storage 默认是 &storage.Scanner{}(真实的 /sys/class/block 与
	// /proc/mounts)。测试会注入指向 t.TempDir() 合成目录树的 Scanner。
	Storage *storage.Scanner

	// Now 默认是 time.Now。测试会覆盖它来控制 registered_at 的值。
	Now func() time.Time
}

type resolved struct {
	db           *sql.DB
	devicesTable string
	storage      *storage.Scanner
	now          func() time.Time
}

func (s *Service) resolve() (*resolved, error) {
	if s.DB == nil {
		return nil, errors.New("devices: no database handle")
	}
	table := s.DevicesTable
	if table == "" {
		table = defaultDevicesTable
	}
	if !identifierPattern.MatchString(table) {
		return nil, fmt.Errorf("devices: invalid devices table name %q", table)
	}
	sc := s.Storage
	if sc == nil {
		sc = &storage.Scanner{}
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	return &resolved{db: s.DB, devicesTable: table, storage: sc, now: now}, nil
}

// isRegistered 按 deviceID 查已登记表(3.4/3.6 节:判重和 registered 派生
// 字段都按 deviceId,不按 devicePath)。deviceID 为空时直接返回 false,不
// 查询——一个空字符串不该被当成"和某一行的空 device_id 匹配"(device_id 列
// 是 NOT NULL,也不会真的存在空字符串)。
func (cfg *resolved) isRegistered(ctx context.Context, deviceID string) (bool, *Error) {
	if deviceID == "" {
		return false, nil
	}
	var n int
	err := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT COUNT(*) FROM `%s` WHERE device_id = ?", cfg.devicesTable), deviceID).Scan(&n)
	if err != nil {
		return false, &Error{Code: CodeInternal, Err: fmt.Errorf("check registered: %w", err)}
	}
	return n > 0, nil
}

func isDuplicateKeyErr(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == mysqlErrDuplicateEntry
}

func nullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func nullStringPtr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	v := n.String
	return &v
}

// checkRowsAffected 把"UPDATE/DELETE 影响 0 行"翻译成 CodeDeviceNotFound——
// 目标 id 不存在是这几个按 id 操作的接口唯一会导致零行受影响的原因。
func checkRowsAffected(res sql.Result) *Error {
	n, err := res.RowsAffected()
	if err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("rows affected: %w", err)}
	}
	if n == 0 {
		return &Error{Code: CodeDeviceNotFound}
	}
	return nil
}
