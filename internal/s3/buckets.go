package s3

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/files"
	"zonevault/internal/idgen"
)

// Bucket 是 buckets 表一行的读出形态。
type Bucket struct {
	ID         uuid.UUID
	OwnerID    uuid.UUID
	Name       string
	RootFileID uuid.UUID
	CreatedAt  time.Time
	PublicRead bool
}

// BucketView 是列表接口返回的形状。RootPath 是实时计算的当前虚拟路径,不是
// 创建时的快照——绑定目录被重命名/移动后(只要不是桶根本身,见
// internal/files.Service.BucketRootFileIDs 的保护范围),这里应该反映最新
// 位置,不是创建那一刻的旧值。
type BucketView struct {
	Bucket
	RootPath string
}

const minBucketNameLength = 3
const maxBucketNameLength = 63

// bucketNamePattern/ipLikeBucketName 和原型页面 validateBucketName() 的
// 校验规则完全对应(docs/slices/25-s3-endpoint-and-buckets.md §1.3)。
var bucketNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
var ipLikeBucketName = regexp.MustCompile(`^\d{1,3}(\.\d{1,3}){3}$`)

func validateBucketName(name string) *Error {
	if len(name) < minBucketNameLength || len(name) > maxBucketNameLength {
		return &Error{Code: CodeInvalidBucketName, Err: fmt.Errorf("桶名称长度需在 %d-%d 位之间", minBucketNameLength, maxBucketNameLength)}
	}
	if !bucketNamePattern.MatchString(name) {
		return &Error{Code: CodeInvalidBucketName, Err: errors.New("只能包含小写字母、数字、连字符或点，且不能以连字符/点开头或结尾")}
	}
	if ipLikeBucketName.MatchString(name) {
		return &Error{Code: CodeInvalidBucketName, Err: errors.New("桶名称不能形如 IP 地址")}
	}
	return nil
}

// pathsConflict 判断两个虚拟路径是否存在包含关系(相等,或一个是另一个的
// 祖先目录)。"/" 特判是因为空字符串拼接会产生错误的双斜杠比较;根目录和
// 任何其它路径必然存在包含关系。
func pathsConflict(a, b string) bool {
	if a == b {
		return true
	}
	if a == "/" || b == "/" {
		return true
	}
	return strings.HasPrefix(a+"/", b+"/") || strings.HasPrefix(b+"/", a+"/")
}

type bucketPath struct {
	rootFileID uuid.UUID
	path       string
}

// getBucketByNameInternal 是 GetBucketByName 和 bucketNameTaken 共用的查询,
// 全局唯一(桶名不分用户,路径风格寻址没有用户前缀)。
func (s *Service) getBucketByNameInternal(ctx context.Context, cfg *resolved, name string) (Bucket, bool, error) {
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT id, owner_id, name, root_file_id, created_at, public_read FROM `%s` WHERE name = ? LIMIT 1", cfg.bucketsTable), name)
	var b Bucket
	if err := row.Scan(&b.ID, &b.OwnerID, &b.Name, &b.RootFileID, &b.CreatedAt, &b.PublicRead); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Bucket{}, false, nil
		}
		return Bucket{}, false, err
	}
	return b, true, nil
}

func (s *Service) bucketNameTaken(ctx context.Context, cfg *resolved, name string) (bool, error) {
	_, found, err := s.getBucketByNameInternal(ctx, cfg, name)
	return found, err
}

// rootFileIDBound 检查这个目录是否已经绑定给了某个桶。全局唯一,不按 owner
// 过滤——files.id 本身跨用户全局唯一,不会有两个不同用户共享同一个 id。
func (s *Service) rootFileIDBound(ctx context.Context, cfg *resolved, rootFileID uuid.UUID) (bool, error) {
	var exists int
	err := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT 1 FROM `%s` WHERE root_file_id = ? LIMIT 1", cfg.bucketsTable), rootFileID[:]).Scan(&exists)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// ownerBucketPaths 返回 ownerID 名下全部已绑定桶各自当前的完整路径,供建桶
// 时的嵌套包含关系校验用(§1.3)。只在同一用户内比较——不同用户的目录树
// 互相独立,路径字符串就算长得像也不构成真正的包含关系。
func (s *Service) ownerBucketPaths(ctx context.Context, cfg *resolved, ownerID uuid.UUID) ([]bucketPath, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT root_file_id FROM `%s` WHERE owner_id = ?", cfg.bucketsTable), ownerID[:])
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var rootFileIDs []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		rootFileIDs = append(rootFileIDs, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	result := make([]bucketPath, 0, len(rootFileIDs))
	for _, id := range rootFileIDs {
		path, ferr := s.Files.FullPath(ctx, ownerID, id)
		if ferr != nil {
			// 目录理论上不该消失——files.Service.BucketRootFileIDs 已经拦住
			// 桶根目录被删除/移动。真出现这种不一致,跳过这一条而不是让
			// 整个建桶请求失败。
			continue
		}
		result = append(result, bucketPath{rootFileID: id, path: path})
	}
	return result, nil
}

// GetBucketByName 供独立监听器上的原生 S3 协议端点使用(HeadBucket/
// ListObjectsV2/DeleteBucket 等都是先按路径里的桶名找到 Bucket 再判断
// OwnerID 是否等于 SigV4 验签出来的用户)。全局查找,不做归属过滤——归属
// 判断留给调用方,因为"存在但不是我的"和"完全不存在"在 S3 协议里要返回不同
// 的错误(前者通常也报 404,和 ZoneVault 自己的惯例一致,但留给协议层决定)。
func (s *Service) GetBucketByName(ctx context.Context, name string) (Bucket, bool, error) {
	cfg, err := s.resolve()
	if err != nil {
		return Bucket{}, false, err
	}
	return s.getBucketByNameInternal(ctx, cfg, name)
}

// CreateBucket 校验桶名格式/唯一性 + 绑定目录归属/类型/唯一绑定/嵌套关系
// 后建桶。rootFileID 必须已经存在、属于 ownerID、且是文件夹(§1.3)。
func (s *Service) CreateBucket(ctx context.Context, ownerID uuid.UUID, name string, rootFileID uuid.UUID) (Bucket, *Error) {
	name = strings.TrimSpace(name)
	if ferr := validateBucketName(name); ferr != nil {
		return Bucket{}, ferr
	}
	if s.Files == nil {
		return Bucket{}, &Error{Code: CodeInternal, Err: errors.New("s3: Files service not configured")}
	}

	node, ferr := s.Files.GetNode(ctx, ownerID, rootFileID)
	if ferr != nil || node.Type != files.TypeFolder {
		return Bucket{}, &Error{Code: CodeFolderNotFound}
	}
	targetPath, ferr := s.Files.FullPath(ctx, ownerID, rootFileID)
	if ferr != nil {
		return Bucket{}, &Error{Code: CodeFolderNotFound}
	}

	cfg, err := s.resolve()
	if err != nil {
		return Bucket{}, &Error{Code: CodeInternal, Err: err}
	}

	if taken, qerr := s.bucketNameTaken(ctx, cfg, name); qerr != nil {
		return Bucket{}, &Error{Code: CodeInternal, Err: qerr}
	} else if taken {
		return Bucket{}, &Error{Code: CodeBucketNameTaken}
	}
	if bound, qerr := s.rootFileIDBound(ctx, cfg, rootFileID); qerr != nil {
		return Bucket{}, &Error{Code: CodeInternal, Err: qerr}
	} else if bound {
		return Bucket{}, &Error{Code: CodeFolderAlreadyBound}
	}
	existing, qerr := s.ownerBucketPaths(ctx, cfg, ownerID)
	if qerr != nil {
		return Bucket{}, &Error{Code: CodeInternal, Err: qerr}
	}
	for _, b := range existing {
		if pathsConflict(targetPath, b.path) {
			return Bucket{}, &Error{Code: CodeFolderNestedConflict}
		}
	}

	now := cfg.now().UTC()
	id := idgen.New()
	_, execErr := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (id, owner_id, name, root_file_id, created_at) VALUES (?, ?, ?, ?, ?)", cfg.bucketsTable),
		id[:], ownerID[:], name, rootFileID[:], now)
	if execErr != nil {
		if isDuplicateKeyErr(execErr) {
			// 竞态:两个并发请求撞上同一个桶名或同一个目录,重新查一遍
			// 判断具体是哪一种,给出准确的错误码而不是笼统的内部错误。
			if taken, _ := s.bucketNameTaken(ctx, cfg, name); taken {
				return Bucket{}, &Error{Code: CodeBucketNameTaken}
			}
			return Bucket{}, &Error{Code: CodeFolderAlreadyBound}
		}
		return Bucket{}, &Error{Code: CodeInternal, Err: fmt.Errorf("create bucket: %w", execErr)}
	}
	return Bucket{ID: id, OwnerID: ownerID, Name: name, RootFileID: rootFileID, CreatedAt: now}, nil
}

// CreateBucketForProtocol 是原生 S3 协议 PUT /{bucket}(CreateBucket)用的
// 入口(§2.2/§4.2):在 ownerID 的根目录下新建一个同名文件夹并绑定。如果
// 这个桶名已经存在且正是 ownerID 自己的,视为幂等成功(created=false),
// 和真实 S3 对"重复创建自己已拥有的桶"的容忍行为一致;属于别人则报
// CodeBucketNameTaken。
func (s *Service) CreateBucketForProtocol(ctx context.Context, ownerID uuid.UUID, name string) (bucket Bucket, created bool, ferr *Error) {
	if ferr := validateBucketName(name); ferr != nil {
		return Bucket{}, false, ferr
	}
	if s.Files == nil {
		return Bucket{}, false, &Error{Code: CodeInternal, Err: errors.New("s3: Files service not configured")}
	}

	if existing, found, err := s.GetBucketByName(ctx, name); err != nil {
		return Bucket{}, false, &Error{Code: CodeInternal, Err: err}
	} else if found {
		if existing.OwnerID == ownerID {
			return existing, false, nil
		}
		return Bucket{}, false, &Error{Code: CodeBucketNameTaken}
	}

	folder, fferr := s.Files.CreateFolder(ctx, ownerID, nil, name)
	if fferr != nil {
		if fferr.Code == files.CodeDuplicateName {
			// 用户根目录下已经有一个同名的普通文件夹(不是通过 S3 建的)。
			// 不静默"收编"这个已有目录——嵌套/所有权语义会变得含糊,直接
			// 报冲突,让用户自己决定改名还是走 Web UI 手动绑定。
			return Bucket{}, false, &Error{Code: CodeBucketNameTaken}
		}
		return Bucket{}, false, &Error{Code: CodeInternal, Err: fferr}
	}

	b, cerr := s.CreateBucket(ctx, ownerID, name, folder.ID)
	if cerr != nil {
		// 极少数场景(比如刚好和另一个桶构成嵌套关系)会在文件夹已建好之后
		// 才失败,留下一个未绑定的空文件夹——这是可接受的代价,不为此引入
		// 跨 files/s3 两个服务的分布式事务;用户能在"全部文件"里看到并
		// 自行删除这个空文件夹。
		return Bucket{}, false, cerr
	}
	return b, true, nil
}

// ListBuckets 返回某用户绑定的全部桶,按创建时间倒序,RootPath 实时计算。
func (s *Service) ListBuckets(ctx context.Context, ownerID uuid.UUID) ([]BucketView, *Error) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}
	rows, qerr := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id, owner_id, name, root_file_id, created_at, public_read FROM `%s` WHERE owner_id = ? ORDER BY created_at DESC", cfg.bucketsTable), ownerID[:])
	if qerr != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("list buckets: %w", qerr)}
	}
	defer rows.Close()

	var items []BucketView
	for rows.Next() {
		var b Bucket
		if serr := rows.Scan(&b.ID, &b.OwnerID, &b.Name, &b.RootFileID, &b.CreatedAt, &b.PublicRead); serr != nil {
			return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("list buckets scan: %w", serr)}
		}
		items = append(items, BucketView{Bucket: b})
	}
	if rerr := rows.Err(); rerr != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("list buckets rows: %w", rerr)}
	}

	if s.Files != nil {
		for i := range items {
			path, ferr := s.Files.FullPath(ctx, ownerID, items[i].RootFileID)
			if ferr == nil {
				items[i].RootPath = path
			}
		}
	}
	return items, nil
}

// SetPublicRead 设置当前用户桶的公开读状态；行锁串行化设置与解绑，重复设置也成功。
func (s *Service) SetPublicRead(ctx context.Context, ownerID, id uuid.UUID, enabled bool) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	defer tx.Rollback()
	var current bool
	err = tx.QueryRowContext(ctx, fmt.Sprintf("SELECT public_read FROM `%s` WHERE id = ? AND owner_id = ? FOR UPDATE", cfg.bucketsTable), id[:], ownerID[:]).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return &Error{Code: CodeNotFound}
	}
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	if current != enabled {
		if _, err = tx.ExecContext(ctx, fmt.Sprintf("UPDATE `%s` SET public_read = ? WHERE id = ? AND owner_id = ?", cfg.bucketsTable), enabled, id[:], ownerID[:]); err != nil {
			return &Error{Code: CodeInternal, Err: err}
		}
	}
	if err = tx.Commit(); err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	return nil
}

// DeleteBucket 是 Web 管理接口的解绑(§4.1):只删 buckets 行,不touch 目录/
// 文件,不要求目录为空——和 §4.2 原生协议的 DeleteBucketRequireEmpty 是两条
// 独立入口,语义刻意不同,见切片文档的分工说明。两条入口都经 deleteBucketTx
// 连带删除依附在桶上的数据(切片 50)。
func (s *Service) DeleteBucket(ctx context.Context, ownerID, id uuid.UUID) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	return s.deleteBucketTx(ctx, cfg, id, fmt.Sprintf(
		"DELETE FROM `%s` WHERE id = ? AND owner_id = ?", cfg.bucketsTable), id[:], ownerID[:])
}

// deleteBucketTx 在一个事务里执行删除 buckets 行的语句,命中 0 行报
// CodeNotFound;命中之后调用 OnDeleteBucket,两者一起提交或一起回滚
// (docs/slices/50-bucket-unbind-sync-cascade.md §4/§5)——不会出现"桶没了、
// 同步目标还在"的中间态。
func (s *Service) deleteBucketTx(ctx context.Context, cfg *resolved, id uuid.UUID, query string, args ...any) *Error {
	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	defer tx.Rollback()

	res, execErr := tx.ExecContext(ctx, query, args...)
	if execErr != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("delete bucket: %w", execErr)}
	}
	n, raErr := res.RowsAffected()
	if raErr != nil {
		return &Error{Code: CodeInternal, Err: raErr}
	}
	if n == 0 {
		return &Error{Code: CodeNotFound}
	}
	if s.OnDeleteBucket != nil {
		if herr := s.OnDeleteBucket(ctx, tx, id); herr != nil {
			return &Error{Code: CodeInternal, Err: fmt.Errorf("delete bucket dependents: %w", herr)}
		}
	}
	if err := tx.Commit(); err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	return nil
}

// DeleteBucketRequireEmpty 是原生 S3 协议 DeleteBucket(§4.2)用的:遵守
// S3 规范,绑定目录下必须没有任何文件/文件夹才能删除。
func (s *Service) DeleteBucketRequireEmpty(ctx context.Context, ownerID, id uuid.UUID) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	if s.Files == nil {
		return &Error{Code: CodeInternal, Err: errors.New("s3: Files service not configured")}
	}

	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT root_file_id FROM `%s` WHERE id = ? AND owner_id = ?", cfg.bucketsTable), id[:], ownerID[:])
	var rootFileID uuid.UUID
	if serr := row.Scan(&rootFileID); serr != nil {
		if errors.Is(serr, sql.ErrNoRows) {
			return &Error{Code: CodeNotFound}
		}
		return &Error{Code: CodeInternal, Err: serr}
	}

	_, _, total, ferr := s.Files.ListChildren(ctx, ownerID, &rootFileID, files.ListChildrenParams{})
	if ferr != nil {
		return &Error{Code: CodeInternal, Err: ferr}
	}
	if total > 0 {
		return &Error{Code: CodeBucketNotEmpty}
	}

	return s.deleteBucketTx(ctx, cfg, id, fmt.Sprintf("DELETE FROM `%s` WHERE id = ?", cfg.bucketsTable), id[:])
}

// BucketRootFileIDs 返回当前全部桶绑定的根目录 file id 集合,供
// internal/files.Service.BucketRootFileIDs 钩子使用(见 internal/files/files.go
// 里 Service.BucketRootFileIDs 字段的说明)。
func (s *Service) BucketRootFileIDs(ctx context.Context) (map[uuid.UUID]struct{}, error) {
	return s.bucketColumnSet(ctx, "root_file_id")
}

// BucketIDs 返回当前全部桶的 id 集合(系统级,不按用户过滤),供
// internal/s3sync 启动时清理已经没有对应桶的同步目标
// (docs/slices/50-bucket-unbind-sync-cascade.md §5)。
func (s *Service) BucketIDs(ctx context.Context) (map[uuid.UUID]struct{}, error) {
	return s.bucketColumnSet(ctx, "id")
}

// bucketColumnSet 把 buckets 表某一个 UUID 列的全部取值读成集合。column 只由
// 本文件内的调用方传常量,不接受外部输入。
func (s *Service) bucketColumnSet(ctx context.Context, column string) (map[uuid.UUID]struct{}, error) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, err
	}
	rows, qerr := cfg.db.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM `%s`", column, cfg.bucketsTable))
	if qerr != nil {
		return nil, fmt.Errorf("s3: bucket %s set: %w", column, qerr)
	}
	defer rows.Close()

	result := make(map[uuid.UUID]struct{})
	for rows.Next() {
		var id uuid.UUID
		if serr := rows.Scan(&id); serr != nil {
			return nil, fmt.Errorf("s3: bucket %s set scan: %w", column, serr)
		}
		result[id] = struct{}{}
	}
	if rerr := rows.Err(); rerr != nil {
		return nil, fmt.Errorf("s3: bucket %s set rows: %w", column, rerr)
	}
	return result, nil
}
