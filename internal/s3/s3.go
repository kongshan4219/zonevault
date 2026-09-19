// s3 包实现 docs/slices/25-s3-endpoint-and-buckets.md 的业务逻辑层:访问密钥
// (s3_credentials 表)和桶绑定(buckets 表)的增删查,供两处调用方共用——
// internal/httpapi 的 JSON 管理接口(§4.1)和独立监听器上的原生 S3 协议
// 端点(§4.2,后续实现)。
//
// 本包依赖 internal/files 做目录归属/类型校验和路径计算;反过来
// internal/files.Service.BucketRootFileIDs 需要知道"这个 file id 是不是
// 某个桶的根目录",但不能直接依赖本包(会和上面的依赖方向成环),所以那边
// 换成了函数值注入,由组装层(cmd/zonevaultd)用 Service.BucketRootFileIDs
// 方法接上。
package s3

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"zonevault/internal/files"
)

// 下面这些是返回给调用方的错误码,JSON 接口原样透传给 HTTP 层
// (docs/slices/25-s3-endpoint-and-buckets.md §4.1),原生 S3 协议层会再翻译
// 成标准的 S3 XML 错误码(§4.2)。
const (
	CodeInvalidRequest       = "INVALID_REQUEST"
	CodeInvalidBucketName    = "INVALID_BUCKET_NAME"
	CodeFolderNotFound       = "FOLDER_NOT_FOUND"
	CodeBucketNameTaken      = "BUCKET_NAME_TAKEN"
	CodeFolderAlreadyBound   = "FOLDER_ALREADY_BOUND"
	CodeFolderNestedConflict = "FOLDER_NESTED_CONFLICT"
	CodeNotFound             = "NOT_FOUND"
	// CodeBucketNotEmpty 只在原生 S3 协议的 DeleteBucket 用到:该操作遵守
	// S3 规范要求桶必须为空,和 Web 管理接口的解绑(不要求空)是两条独立
	// 入口,见 §4.1/§4.2 的分工说明。
	CodeBucketNotEmpty = "BUCKET_NOT_EMPTY"
	CodeInternal       = "INTERNAL_ERROR"
)

// Error 是本包所有方法在非成功情况下返回的错误。
type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("s3: %s: %v", e.Code, e.Err)
	}
	return "s3: " + e.Code
}

func (e *Error) Unwrap() error { return e.Err }

func invalidRequest(msg string) *Error { return &Error{Code: CodeInvalidRequest, Err: errors.New(msg)} }

// identifierPattern 和其它包同名变量是同一个思路:防住拼接进 SQL 文本的
// 表名,只有测试 fixture 会覆盖默认值。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

const defaultCredentialsTable = "s3_credentials"
const defaultBucketsTable = "buckets"
const defaultMultipartUploadsTable = "s3_multipart_uploads"
const defaultMultipartPartsTable = "s3_multipart_parts"

// mysqlErrDuplicateEntry 和 internal/files/internal/devices 同一个数值:
// MySQL 唯一键冲突。
const mysqlErrDuplicateEntry = 1062

// Service 持有本包读写要用到的依赖。DB/Files 必须显式设置;
// CredentialsTable/BucketsTable/Now 未设置时取默认值,测试用 zvtest_ 前缀表。
type Service struct {
	DB    *sql.DB
	Files *files.Service

	// CredentialsTable 默认是 "s3_credentials"。
	CredentialsTable string
	// BucketsTable 默认是 "buckets"。
	BucketsTable string
	// MultipartUploadsTable 默认是 "s3_multipart_uploads"(切片
	// 39-s3-multipart-upload.md §5.1)。
	MultipartUploadsTable string
	// MultipartPartsTable 默认是 "s3_multipart_parts"(切片
	// 39-s3-multipart-upload.md §5.2)。
	MultipartPartsTable string

	// OnDeleteBucket 在删除 buckets 行的同一个事务里被调用,用来连带删除依附
	// 在这个桶上的数据(docs/slices/50-bucket-unbind-sync-cascade.md §5:同步
	// 目标及其基线)。返回错误时整个事务回滚,桶也不会被删除。本包不能依赖
	// internal/s3sync(方向相反会成环),由 cmd/zonevaultd 在组装层接上,和
	// files.Service.BucketRootFileIDs 同一个做法;为 nil 时跳过。
	OnDeleteBucket func(ctx context.Context, tx *sql.Tx, bucketID uuid.UUID) error

	// Now 默认是 time.Now。
	Now func() time.Time
}

type resolved struct {
	db                    *sql.DB
	credentialsTable      string
	bucketsTable          string
	multipartUploadsTable string
	multipartPartsTable   string
	now                   func() time.Time
}

func defaultOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// resolve 和 internal/files/internal/messages 同一个约定:返回的是普通
// error,调用方自己按各自的调用场景包成 *Error(通常是 CodeInternal)。
func (s *Service) resolve() (*resolved, error) {
	if s.DB == nil {
		return nil, errors.New("s3: no database handle")
	}
	credentialsTable := defaultOr(s.CredentialsTable, defaultCredentialsTable)
	if !identifierPattern.MatchString(credentialsTable) {
		return nil, fmt.Errorf("s3: invalid credentials table name %q", credentialsTable)
	}
	bucketsTable := defaultOr(s.BucketsTable, defaultBucketsTable)
	if !identifierPattern.MatchString(bucketsTable) {
		return nil, fmt.Errorf("s3: invalid buckets table name %q", bucketsTable)
	}
	multipartUploadsTable := defaultOr(s.MultipartUploadsTable, defaultMultipartUploadsTable)
	if !identifierPattern.MatchString(multipartUploadsTable) {
		return nil, fmt.Errorf("s3: invalid multipart uploads table name %q", multipartUploadsTable)
	}
	multipartPartsTable := defaultOr(s.MultipartPartsTable, defaultMultipartPartsTable)
	if !identifierPattern.MatchString(multipartPartsTable) {
		return nil, fmt.Errorf("s3: invalid multipart parts table name %q", multipartPartsTable)
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	return &resolved{
		db: s.DB, credentialsTable: credentialsTable, bucketsTable: bucketsTable,
		multipartUploadsTable: multipartUploadsTable, multipartPartsTable: multipartPartsTable,
		now: now,
	}, nil
}

func isDuplicateKeyErr(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == mysqlErrDuplicateEntry
}
