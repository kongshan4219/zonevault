// s3sync 包实现 docs/slices/36-s3-bucket-sync.md 的业务逻辑层:让 ZoneVault
// 反过来作为 S3 客户端,把某个已绑定的本地桶(见 internal/s3)和一个外部
// S3 兼容端点(AWS S3/MinIO/Ceph RGW 等)做双向镜像同步。
//
// 本包依赖 internal/s3 判断桶归属、internal/files 读写本地文件树、
// internal/uploadcache 复用既有的"暂存+入队"落盘路径、internal/zonewrite
// 读取本地内容的 MD5/分段位置——同步这一侧的本地写入不直接碰 zone,和
// 切片 26 的 S3 PutObject 走同一条异步链路(§3.2)。
//
// 外部端点的比对/传输用 github.com/aws/aws-sdk-go-v2(docs/slices/
// 36-s3-bucket-sync.md §1.5 方案 B,用户已确认引入这个运行时依赖);双向
// 镜像删除、基线快照、冲突处理(§1.4)是本包自己的业务逻辑,不属于 SDK
// 范围。
package s3sync

import (
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"

	"zonevault/internal/database"
	"zonevault/internal/files"
	"zonevault/internal/messages"
	"zonevault/internal/s3"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// 下面这些是返回给 HTTP 层的错误码,对应 docs/slices/36-s3-bucket-sync.md
// §4.4 的错误码表。
const (
	CodeInvalidRequest         = "INVALID_REQUEST"
	CodeBucketNotFound         = "BUCKET_NOT_FOUND"
	CodeBucketAlreadyHasTarget = "BUCKET_ALREADY_HAS_TARGET"
	CodeTargetNotFound         = "TARGET_NOT_FOUND"
	CodeSyncAlreadyRunning     = "SYNC_ALREADY_RUNNING"
	CodeUpstreamUnreachable    = "UPSTREAM_UNREACHABLE"
	CodeUpstreamAuthFailed     = "UPSTREAM_AUTH_FAILED"
	CodeUpstreamBucketNotFound = "UPSTREAM_BUCKET_NOT_FOUND"
	CodeInternal               = "INTERNAL_ERROR"
)

// Error 是本包所有方法在非成功情况下返回的错误。
type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("s3sync: %s: %v", e.Code, e.Err)
	}
	return "s3sync: " + e.Code
}

func (e *Error) Unwrap() error { return e.Err }

func invalidRequest(msg string) *Error { return &Error{Code: CodeInvalidRequest, Err: errors.New(msg)} }

// identifierPattern 和其它包同名变量是同一个思路:防住拼接进 SQL 文本的
// 表名,只有测试 fixture 会覆盖默认值。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

const defaultTargetsTable = "s3_sync_targets"
const defaultBaselineTable = "s3_sync_baseline_entries"

// Service 持有本包读写要用到的依赖。DB/Files/UploadCache/ZoneWrite/S3
// 必须显式设置;TargetsTable/BaselineTable/Now 未设置时取默认值,
// MaxObjectBytes 未设置即不设独立上限,测试用 zvtest_ 前缀表。
type Service struct {
	DB          *database.DB
	Files       *files.Service
	UploadCache *uploadcache.Service
	ZoneWrite   *zonewrite.Service
	S3          *s3.Service
	// Messages 是后台定时同步协程(scheduler.go)失败时推送消息通知用的依赖
	// (docs/slices/37-s3-scheduled-sync.md §4.3/§5.3);为 nil 时安静跳过通知,
	// 不影响 Run/Preview 等既有能力,兼容还没接上 Messages 的测试 fixture。
	Messages *messages.Service

	// TargetsTable 默认是 "s3_sync_targets"。
	TargetsTable string
	// BaselineTable 默认是 "s3_sync_baseline_entries"。
	BaselineTable string

	// Now 默认是 time.Now。
	Now func() time.Time

	// MaxObjectBytes 是从外部桶拉取单个对象的显式上限(config.json 的
	// s3.sync_max_object_bytes)。0 表示不设独立上限:能不能拉取完全由上传
	// 缓存配额决定,因为 downloadToLocal 在下载前要按对象声明大小预占整份
	// 配额(docs/slices/51-sync-large-object-pull.md §1 决策 2)。
	// 推送到远端那一侧不受这个值约束——那是 manager.Uploader 自动分段上传
	// 的范围。
	MaxObjectBytes uint64

	// ClientOptions 是实例级客户端装配选项，供隔离集成验证注入 HTTP 故障。
	// 生产装配留空，保持 SDK 的默认传输、签名与重试行为；不读取运行配置。
	ClientOptions []func(*awss3.Options)

	// running/runningTargets 是 docs/slices/36-s3-bucket-sync.md §3.2 确认
	// 的进程内并发保护:同一个 targetID 同时只允许一次 Run,不落库、不跨
	// 重启持久化,zonevaultd 重启自然清空。用普通 map+互斥锁而不是 DB 行锁,
	// 因为"运行中"这件事本身就不是需要跨进程可见的持久状态。
	running        sync.Mutex
	runningTargets map[uuid.UUID]struct{}
}

type resolved struct {
	db            *database.DB
	targetsTable  string
	baselineTable string
	now           func() time.Time
	// maxObjectSize 为 0 表示不设独立上限,见 Service.MaxObjectBytes。
	maxObjectSize uint64
}

func defaultOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func (s *Service) resolve() (*resolved, error) {
	if s.DB == nil {
		return nil, errors.New("s3sync: no database handle")
	}
	targetsTable := defaultOr(s.TargetsTable, defaultTargetsTable)
	if !identifierPattern.MatchString(targetsTable) {
		return nil, fmt.Errorf("s3sync: invalid targets table name %q", targetsTable)
	}
	baselineTable := defaultOr(s.BaselineTable, defaultBaselineTable)
	if !identifierPattern.MatchString(baselineTable) {
		return nil, fmt.Errorf("s3sync: invalid baseline table name %q", baselineTable)
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	// maxObjectSize 原样透传:0 就是"不设独立上限",不再兜底成某个默认值。
	return &resolved{db: s.DB, targetsTable: targetsTable, baselineTable: baselineTable, now: now, maxObjectSize: s.MaxObjectBytes}, nil
}

func isDuplicateKeyErr(err error) bool {
	return database.IsDuplicateKey(err)
}

// Target 是 s3_sync_targets 一行的读出形态,对应 docs/slices/
// 36-s3-bucket-sync.md §3.1。BucketName 是列表接口拼接时从
// internal/s3.ListBuckets 查出来一起带上的,不单独存储、也不实时反查
// bucket 表(和 s3.BucketView.RootPath 的"实时计算"思路一致,只是这里的
// "实时"体现在每次 List 调用时联查一次,不是每一行单独查)。
type Target struct {
	ID                      uuid.UUID
	OwnerID                 uuid.UUID
	BucketID                uuid.UUID
	BucketName              string
	Endpoint                string
	RemoteBucket            string
	Region                  string
	ScheduleEnabled         bool
	ScheduleIntervalMinutes int
	AccessKeyID             string
	SecretAccessKey         string
	LastSyncAt              *time.Time
	LastSyncFailed          bool
	CreatedAt               time.Time
}

// IsFirstSync 判断这个目标是否从未成功执行过同步(§3.2/§1.4.2 的判定依据)。
func (t Target) IsFirstSync() bool { return t.LastSyncAt == nil }

// ConflictEntry/FailedEntry/RunResult 对应 §3.4 运行结果字段。
type ConflictEntry struct {
	Key             string `json:"key"`
	ConflictCopyKey string `json:"conflictCopyKey"`
}

type FailedEntry struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// RunResult 是 POST .../run 的响应体(§3.4/§4.1 决策 1:同步阻塞至完成,
// 响应体直接带最终结果)。
type RunResult struct {
	IsFirstSync   bool            `json:"isFirstSync"`
	Uploaded      int             `json:"uploaded"`
	Downloaded    int             `json:"downloaded"`
	DeletedLocal  int             `json:"deletedLocal"`
	DeletedRemote int             `json:"deletedRemote"`
	Conflicts     []ConflictEntry `json:"conflicts"`
	Failed        []FailedEntry   `json:"failed"`
}

// formatBytes 把字节数写成人能直接读的样子,只用在同步失败原因文案里
// (docs/slices/51-sync-large-object-pull.md §2)。按 1024 进制,保留一位
// 小数,不足 1 KiB 时直接写字节数——运维在 config.json 里写的也是
// "20G" 这种 1024 进制口径,两边对得上。
func formatBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value := float64(n)
	for _, suffix := range []string{"KiB", "MiB", "GiB", "TiB", "PiB"} {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.1f %s", value, suffix)
		}
	}
	return fmt.Sprintf("%.1f EiB", value/unit)
}
