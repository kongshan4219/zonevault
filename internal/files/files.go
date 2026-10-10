// files 包实现 docs/slices/08-file-browser.md 第 3-5 节确认的文件管理交互,
// 数据形状按 docs/slices/10-zone-write.md §3 从"纯内存树"改为"节点表 +
// 内存镜像":每个文件夹/文件节点都持久化到 SQLite 的 files 表(parent_id 自
// 引用,0 是根目录哨兵值),内存 map 是它的运行时镜像——每次请求实际读取的
// 仍然是内存,增删改在同一次调用里写穿透到 DB,zonevaultd 启动时用 LoadAll
// 把 DB 内容原样搬回内存(节点 id 跨重启稳定,不再是进程内自增)。
//
// docs/slices/16-defer-file-commit.md 推翻了切片 10 的"先插 pending 节点、
// 后台 worker 异步标成 committed"设计:file 类型节点创建时 ContentID 必须
// 已知(即已经真正写进 zone 或命中跨用户去重),不存在中间态,也就没有
// Status 字段——缓存文件在写进 zone 之前根本不会出现在这张表里。
//
// docs/slices/23-recycle-bin.md §4 第二版设计:回收站和 files 表完全解耦。
// files 表只装存活节点(没有 deleted_at,parent_id 永远指向另一个存活节点或
// 根目录哨兵值);删除时把节点物理移出 files 表,文件各自写一行到独立的
// trashed_files 表(存完整路径字符串、内容 id、删除时间等,不维护父子结构);
// 还原时按存下来的路径在 files 表里重新建出所需的目录结构。这样"回收站里
// 混着独立删除的子孙"这整类问题(合并显示、还原悬空引用、彻底删除的祖先
// 保留)在数据模型上就不存在——每一次删除动作产生的记录天然互不干扰。
package files

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/database"
	"zonevault/internal/idgen"
)

// 下面这些是返回给 HTTP 层的错误码,对应 docs/slices/08-file-browser.md §4
// 定义的稳定 ASCII 值。
const (
	CodeInvalidRequest           = "INVALID_REQUEST"
	CodeNotFound                 = "NOT_FOUND"
	CodeParentNotFound           = "PARENT_NOT_FOUND"
	CodeDuplicateName            = "DUPLICATE_NAME"
	CodeCannotMoveIntoDescendant = "CANNOT_MOVE_INTO_DESCENDANT"
	// CodeFolderBoundAsBucket 是切片 25 新增的保护:目标节点当前是某个 S3
	// 桶的绑定根目录,删除/移动会让桶悬空(docs/slices/25-s3-endpoint-and-buckets.md
	// §3.4),一律拒绝。
	CodeFolderBoundAsBucket = "FOLDER_BOUND_AS_BUCKET"
	// CodeNameIsFile/CodeNameIsFolder 是切片 26(docs/slices/26-s3-object-read-write.md
	// §3.1)新增,给 EnsureFolderPath/PutFile 用:S3 是扁平命名空间,不存在
	// "这一段本该是文件夹但已经是文件"这类冲突,真实 S3 找不到对应的标准错误码,
	// 这里各自命名,由 internal/s3api 统一翻译成标准 S3 的 400 InvalidArgument。
	CodeNameIsFile   = "NAME_IS_FILE"
	CodeNameIsFolder = "NAME_IS_FOLDER"
	// CodeInternal 是本包变成 DB 支撑的节点表之后才可能出现的失败——纯内存
	// 时代没有这个分支,现在数据库错误也要如实报给调用方(和 devices.CodeInternal
	// 同一个精神)。
	CodeInternal = "INTERNAL_ERROR"
)

// maxNameLength 是文件/文件夹名的长度上限(§3.3),按 rune 计数。
const maxNameLength = 255

const defaultFilesTable = "files"
const defaultTrashTable = "trashed_files"
const defaultSharesTable = "file_shares"

// rootParentID 是 docs/slices/10-zone-write.md §3.2 确认的根目录哨兵值,改用
// UUID 主键(docs/slices/29 之后的分支)后延续同一个思路:全零 UUID 永远不是
// idgen.New() 会生成的真实值,用它代替 NULL 是为了让
// uq_files_owner_parent_name 唯一索引能拦住根目录下的重名(SQLite 的唯一索引
// 里 NULL 和 NULL 不相等,拦不住)。
var rootParentID = uuid.Nil

// identifierPattern 和 internal/devices/internal/auth 是同一个思路:防住
// 拼接进 SQL 文本的表名,只有测试 fixture 会覆盖默认值。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// NodeType 区分文件夹和文件,也复用作 TrashRow.EntryType 的取值。
type NodeType string

const (
	TypeFolder NodeType = "folder"
	TypeFile   NodeType = "file"
)

// Node 是 files 表里的一行(docs/slices/10-zone-write.md §3.2)。ParentID 为
// nil 表示直属根目录;根目录本身不作为一个 Node 存在或返回(§3.4)。
// ContentID 只有 Type == TypeFile 时才有意义,文件夹节点上是 nil。files 表
// 只装存活节点——一个节点被删除时会物理从这张表移出(见 TrashRow),不存在
// "已删除但还在这张表里"的中间态。
type Node struct {
	ID         uuid.UUID
	OwnerID    uuid.UUID
	Name       string
	Type       NodeType
	ParentID   *uuid.UUID
	SizeBytes  int64
	ContentID  *uuid.UUID
	ModifiedAt time.Time
	// Share 非 nil 表示当前有一条活跃分享记录(docs/slices/33-file-share-links.md
	// §3.1);文件、文件夹节点都可能非 nil(docs/slices/34-folder-share-links.md
	// §3.1 起文件夹也能分享),但绑定为 S3 桶根目录的文件夹由 SetShare 入口处
	// 拒绝,不加 DB 层 CHECK 约束。"活跃"不含过期判断——过期是读的时候才算,见
	// Node.ActiveShare。
	Share *Share
}

// Share 是 file_shares 表一行的内存镜像(docs/slices/33-file-share-links.md §3.1)。
type Share struct {
	// Token 是 64 位十六进制字符串,GET /public/s/{Token} 的路径参数。
	Token string
	// ExpiresAt 为 nil 表示永久有效(UTC)。
	ExpiresAt *time.Time
}

// ActiveShare 在 Share 已过期时返回 nil,否则原样返回——过期是读的时候才
// 判定,不做后台清理(docs/slices/33-file-share-links.md §3.2),所有对外
// 可见的地方(列表响应、公开内容路由)都要经过这个函数,不能直接读
// n.Share。
func (n Node) ActiveShare(now time.Time) *Share {
	if n.Share == nil {
		return nil
	}
	if n.Share.ExpiresAt != nil && !n.Share.ExpiresAt.After(now) {
		return nil
	}
	return n.Share
}

// TrashRow 是 trashed_files 表的一行(docs/slices/23-recycle-bin.md §4 第二版
// 设计),内存镜像的元素类型,和 Node 对应 files 表是同一个思路。只有文件会
// 产生行——删除一个目录时,目录本身不留任何痕迹,只有它子树里的文件各自
// 写一行:BatchID 是这次删除操作的标识(单独删文件时是文件自己原来的
// files.id,删目录时是目录原来的 files.id),同一个 BatchID 下的所有行共享
// EntryType/DisplayName/OriginParentPath,前台按 BatchID 分组合并显示。
// FullPath 是这个文件删除那一刻的完整原始路径(含文件名),还原时按它重建
// 目录结构。
type TrashRow struct {
	ID               uuid.UUID
	OwnerID          uuid.UUID
	BatchID          uuid.UUID
	ContentID        uuid.UUID
	SizeBytes        int64
	ModifiedAt       time.Time
	FullPath         string
	OriginParentPath string
	EntryType        NodeType
	DisplayName      string
	DeletedAt        time.Time
}

// Error 是本包所有方法在非成功情况下返回的错误。
type Error struct {
	Code string
	Err  error
	// ConflictName 在 BatchMove/Restore 产生 CodeDuplicateName 时填充,携带
	// 具体冲突的文件/文件夹名,供 HTTP 层拼出"目标位置已存在同名文件或文件夹
	// （<name>）"这类更精确的错误文案(docs/slices/22-batch-file-operations.md
	// §4.1)。单条目 Move 不使用这个字段,继续走 mapFilesError 的通用文案,
	// 不改变既有行为/既有测试预期。
	ConflictName string
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("files: %s: %v", e.Code, e.Err)
	}
	return "files: " + e.Code
}

func (e *Error) Unwrap() error { return e.Err }

func invalidRequest(msg string) *Error {
	return &Error{Code: CodeInvalidRequest, Err: fmt.Errorf("%s", msg)}
}

// Service 持有 files 表和 trashed_files 表的内存镜像。DB 必须显式设置才能
// 创建/改名/移动/删除(LoadAll/Get/ListChildren 等纯读操作可以在 DB 未设置
// 时工作在已经加载好的内存态上,但生产环境 DB 始终有值)。FilesTable/
// TrashTable/Now 未设置时取默认值,和 devices.Service/uploadcache.Service
// 同一个注入风格,测试用 zvtest_ 前缀表。
type Service struct {
	DB *database.DB

	// FilesTable 默认是 "files"。测试指向 zvtest_<pid>_<n>_ 前缀表。
	FilesTable string
	// TrashTable 默认是 "trashed_files"。测试指向 zvtest_<pid>_<n>_ 前缀表。
	TrashTable string
	// SharesTable 默认是 "file_shares"。测试指向 zvtest_<pid>_<n>_ 前缀表。
	SharesTable string

	// Now 默认是 time.Now。
	Now func() time.Time

	// BucketRootFileIDs 可选:返回当前所有 S3 桶绑定的根目录 file id 集合。
	// 非 nil 时,Move/BatchMove/Delete/BatchDelete 在改变节点存在性或位置前
	// 会调用它,命中的节点一律拒绝(CodeFolderBoundAsBucket)。用函数值而不是
	// 直接依赖 internal/s3 包,是因为 s3 包反过来要依赖本包做目录归属/类型
	// 校验,双向 import 会成环;做法和 zonewrite.Service 持有 Files/Devices
	// 依赖是同一个注入风格,只是这里换成了函数值。nil 时(测试、未启用 S3
	// 功能)完全跳过这项检查,不改变既有行为。
	BucketRootFileIDs func(ctx context.Context) (map[uuid.UUID]struct{}, error)

	mu    sync.Mutex
	nodes map[uuid.UUID]Node
	trash map[uuid.UUID]TrashRow
	// shareTokens 是 token -> file id 的反向索引,给 GetSharedContent 用
	// (docs/slices/33-file-share-links.md §3.1):这条路由无认证、高频,不能
	// 每次都线性扫 nodes 找 Share.Token 匹配的那一个。和 nodes 用同一把 mu
	// 保护,在 LoadAll/SetShare/RevokeShare/trashOne 四处一起维护。
	shareTokens map[string]uuid.UUID
}

type resolved struct {
	db          *database.DB
	filesTable  string
	trashTable  string
	sharesTable string
	now         func() time.Time
}

// execer 是 *database.DB 和 *database.Tx 的公共子集,让写入 SQL 的辅助函数既能直接用
// 单条语句的隐式提交(CreateFolder/CreateFile 这类一步到位的写入),也能在
// Restore/trashOne 这类需要多条语句一起成功或者一起作废的场景里传入
// *database.Tx,不用为两种调用方各写一份。
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Service) resolve() (*resolved, error) {
	if s.DB == nil {
		return nil, errors.New("files: no database handle")
	}
	table := s.FilesTable
	if table == "" {
		table = defaultFilesTable
	}
	if !identifierPattern.MatchString(table) {
		return nil, fmt.Errorf("files: invalid files table name %q", table)
	}
	trashTable := s.TrashTable
	if trashTable == "" {
		trashTable = defaultTrashTable
	}
	if !identifierPattern.MatchString(trashTable) {
		return nil, fmt.Errorf("files: invalid trash table name %q", trashTable)
	}
	sharesTable := s.SharesTable
	if sharesTable == "" {
		sharesTable = defaultSharesTable
	}
	if !identifierPattern.MatchString(sharesTable) {
		return nil, fmt.Errorf("files: invalid shares table name %q", sharesTable)
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	return &resolved{db: s.DB, filesTable: table, trashTable: trashTable, sharesTable: sharesTable, now: now}, nil
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Clock 返回该 Service 当前使用的时钟(注入的 Now,或者默认 time.Now)。
// 供 internal/httpapi 序列化响应时判断分享是否已过期用(docs/slices/
// 33-file-share-links.md §3.2 的"读时判定"要在 HTTP 层复用同一个时钟,
// 不能各自各的,否则测试注入的固定时间在这里就失效了)。
func (s *Service) Clock() time.Time {
	return s.now()
}

func (s *Service) ensureInit() {
	if s.nodes == nil {
		s.nodes = make(map[uuid.UUID]Node)
	}
	if s.trash == nil {
		s.trash = make(map[uuid.UUID]TrashRow)
	}
	if s.shareTokens == nil {
		s.shareTokens = make(map[string]uuid.UUID)
	}
}

func isDuplicateKeyErr(err error) bool {
	return database.IsDuplicateKey(err)
}

func parentIDValue(parentID *uuid.UUID) uuid.UUID {
	if parentID == nil {
		return rootParentID
	}
	return *parentID
}

func validateName(name string) (string, *Error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", invalidRequest("名称不能为空")
	}
	if len([]rune(trimmed)) > maxNameLength {
		return "", invalidRequest("名称过长")
	}
	return trimmed, nil
}

// checkNotBucketRoot 见 Service.BucketRootFileIDs 的说明;调用方已持有 s.mu。
func (s *Service) checkNotBucketRoot(ctx context.Context, ids ...uuid.UUID) *Error {
	if s.BucketRootFileIDs == nil {
		return nil
	}
	roots, err := s.BucketRootFileIDs(ctx)
	if err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("check bucket root: %w", err)}
	}
	for _, id := range ids {
		if _, ok := roots[id]; ok {
			return &Error{Code: CodeFolderBoundAsBucket}
		}
	}
	return nil
}

// findOwned 返回属于 ownerID 的存活节点;不存在或属主不匹配都算"找不到"
// ——本包对外从不区分这两种情况,防止把"存在但是别人的"这件事泄露给调用方。
func (s *Service) findOwned(ownerID, id uuid.UUID) (Node, bool) {
	n, ok := s.nodes[id]
	if !ok || n.OwnerID != ownerID {
		return Node{}, false
	}
	return n, true
}

// parentPathOf 拼出 n 当前父目录的虚拟路径(和 TargetAvailable 同一套
// "/段/段" 记法)。根目录返回 "/"。
func (s *Service) parentPathOf(n Node) string {
	var segments []string
	cur := n.ParentID
	for cur != nil {
		p, ok := s.nodes[*cur]
		if !ok {
			break
		}
		segments = append(segments, p.Name)
		cur = p.ParentID
	}
	for i, j := 0, len(segments)-1; i < j; i, j = i+1, j-1 {
		segments[i], segments[j] = segments[j], segments[i]
	}
	return "/" + strings.Join(segments, "/")
}

// fullPathOf 拼出 n 自己的完整虚拟路径(含它自己的名字),供删除时写进
// TrashRow.FullPath。
func (s *Service) fullPathOf(n Node) string {
	parent := s.parentPathOf(n)
	if parent == "/" {
		return "/" + n.Name
	}
	return parent + "/" + n.Name
}

func sameParent(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// childrenOf 返回 parentID 下全部存活子节点。
func (s *Service) childrenOf(ownerID uuid.UUID, parentID *uuid.UUID) []Node {
	var items []Node
	for _, n := range s.nodes {
		if n.OwnerID == ownerID && sameParent(n.ParentID, parentID) {
			items = append(items, n)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Type != items[j].Type {
			return items[i].Type == TypeFolder
		}
		return items[i].Name < items[j].Name
	})
	return items
}

// filterAndSortChildren 只服务于 ListChildren(docs/slices/
// 42-file-list-search-sort-filter.md §5):在 childrenOf 已经按"文件夹在前+
// 名称升序"排好序的结果上,先按 Search/Type 过滤,再按 SortBy/SortDir 重新
// 排序。不改 childrenOf 本身——它还被 nameTaken/isDescendant/
// collectSubtree/移动目录选择器等多处复用,那些调用点只需要"全部子项、
// 现状默认排序",不需要过滤/排序参数。
func filterAndSortChildren(items []Node, params ListChildrenParams) []Node {
	search := strings.ToLower(strings.TrimSpace(params.Search))
	filtered := make([]Node, 0, len(items))
	for _, n := range items {
		if params.Type == "folder" && n.Type != TypeFolder {
			continue
		}
		if params.Type == "file" && n.Type != TypeFile {
			continue
		}
		if search != "" && !strings.Contains(strings.ToLower(n.Name), search) {
			continue
		}
		filtered = append(filtered, n)
	}

	dir := 1
	if params.SortDir == "desc" {
		dir = -1
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		// 文件夹恒排最前,且文件夹彼此之间恒按名称排序——大小/修改时间对
		// 文件夹没有意义,跟着排序设置一起变化反而让人困惑(docs/slices/
		// 42-file-list-search-sort-filter.md §1 决策 3)。
		if a.Type != b.Type {
			return a.Type == TypeFolder
		}
		if a.Type == TypeFolder {
			return a.Name < b.Name
		}
		var primary int
		switch params.SortBy {
		case "size":
			switch {
			case a.SizeBytes < b.SizeBytes:
				primary = -1
			case a.SizeBytes > b.SizeBytes:
				primary = 1
			}
		case "modified":
			switch {
			case a.ModifiedAt.Before(b.ModifiedAt):
				primary = -1
			case a.ModifiedAt.After(b.ModifiedAt):
				primary = 1
			}
		default:
			primary = strings.Compare(a.Name, b.Name)
		}
		if dir < 0 {
			primary = -primary
		}
		if primary != 0 {
			return primary < 0
		}
		return a.Name < b.Name // 并列时按名称升序兜底,不受 SortDir 影响
	})
	return filtered
}

// GlobalSearchLimit 是 GET /api/v1/files/search 单次最多返回的条数
// (docs/slices/43-global-file-search.md §4),和原型 GLOBAL_SEARCH_LIMIT 取值一致。
const GlobalSearchLimit = 8

// SearchResult 是 SearchNodes 的一条命中项:节点本身 + 它所在目录的虚拟路径。
type SearchResult struct {
	Node Node
	Path string // 复用 parentPathOf,根目录下是 "/"
}

// SearchNodes 在 ownerID 名下全部存活节点(不含回收站——s.nodes 本来就不含
// 已删除项)里按 name 做大小写不敏感子串匹配,不限于某个父目录
// (docs/slices/43-global-file-search.md §4)。排序规则和 filterAndSortChildren
// 一致:文件夹恒排最前,各自按名称升序。query 为空(含仅空白)时直接返回空结果,
// 不当错误处理——调用方(handleSearchFiles)本来就不会在空关键字时发这个请求,
// 但这里不假设调用方一定守规矩。total 是未截断的真实命中数,items 截断到
// GlobalSearchLimit 条。
func (s *Service) SearchNodes(_ context.Context, ownerID uuid.UUID, query string) (items []SearchResult, total int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, 0
	}

	var matched []Node
	for _, n := range s.nodes {
		if n.OwnerID != ownerID {
			continue
		}
		if strings.Contains(strings.ToLower(n.Name), q) {
			matched = append(matched, n)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].Type != matched[j].Type {
			return matched[i].Type == TypeFolder
		}
		return matched[i].Name < matched[j].Name
	})

	total = len(matched)
	if len(matched) > GlobalSearchLimit {
		matched = matched[:GlobalSearchLimit]
	}
	items = make([]SearchResult, len(matched))
	for i, n := range matched {
		items[i] = SearchResult{Node: n, Path: s.parentPathOf(n)}
	}
	return items, total
}

// nameTaken 判断 ownerID 名下 parentID 目录下是否已经存在叫 name 的节点
// (excludeID 排除掉自己,给 Move 的"改名但父目录不变"这种 no-op 场景用)。
func (s *Service) nameTaken(ownerID uuid.UUID, parentID *uuid.UUID, name string, excludeID uuid.UUID) bool {
	for _, n := range s.nodes {
		if n.ID == excludeID {
			continue
		}
		if n.OwnerID == ownerID && sameParent(n.ParentID, parentID) && n.Name == name {
			return true
		}
	}
	return false
}

// isSelfOrDescendant 判断 id 本身或它的某个祖先链是否会因为把某节点的父目录
// 设成 candidateID 而形成环——调用方传入 candidateID == id 或
// candidateID 是 id 的子孙时都应该拒绝(§4.5 CANNOT_MOVE_INTO_DESCENDANT)。
func (s *Service) isSelfOrDescendant(ownerID, id, candidateID uuid.UUID) bool {
	if id == candidateID {
		return true
	}
	// 从 candidateID 往上走,如果能走到 id,说明 candidateID 是 id 的子孙。
	cur, ok := s.findOwned(ownerID, candidateID)
	for ok {
		if cur.ParentID == nil {
			return false
		}
		if *cur.ParentID == id {
			return true
		}
		cur, ok = s.findOwned(ownerID, *cur.ParentID)
	}
	return false
}

// collectSubtree 返回 id 自身加上它全部子孙的 id 列表,调用方已持锁。
func (s *Service) collectSubtree(ownerID, id uuid.UUID) []uuid.UUID {
	ids := []uuid.UUID{id}
	children := s.childrenOf(ownerID, &id)
	for _, c := range children {
		ids = append(ids, s.collectSubtree(ownerID, c.ID)...)
	}
	return ids
}

// LoadAll 从 files 表和 trashed_files 表整体重建内存镜像,zonevaultd 启动时
// 调用一次(在开始监听 HTTP 之前),之后不再重复运行——运行期间的每一次
// 增删改都已经在写穿透时同步内存,不需要重新加载。
func (s *Service) LoadAll(ctx context.Context) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	nodes, err := loadFilesTable(ctx, cfg)
	if err != nil {
		return err
	}
	trash, err := loadTrashTable(ctx, cfg)
	if err != nil {
		return err
	}
	shareTokens, err := loadFileShares(ctx, cfg, nodes)
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.nodes = nodes
	s.trash = trash
	s.shareTokens = shareTokens
	s.mu.Unlock()
	return nil
}

func loadFilesTable(ctx context.Context, cfg *resolved) (map[uuid.UUID]Node, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id, owner_id, parent_id, name, type, size_bytes, content_id, modified_at FROM `%s`",
		cfg.filesTable))
	if err != nil {
		return nil, fmt.Errorf("files: load all: %w", err)
	}
	defer rows.Close()

	nodes := make(map[uuid.UUID]Node)
	for rows.Next() {
		var (
			id, ownerID, parentID uuid.UUID
			name, typ             string
			sizeBytes             int64
			contentID             uuid.NullUUID
			modifiedAt            time.Time
		)
		if err := rows.Scan(&id, &ownerID, &parentID, &name, &typ, &sizeBytes, &contentID, &modifiedAt); err != nil {
			return nil, fmt.Errorf("files: scan row: %w", err)
		}
		n := Node{ID: id, OwnerID: ownerID, Name: name, Type: NodeType(typ), SizeBytes: sizeBytes, ModifiedAt: modifiedAt}
		if parentID != rootParentID {
			pid := parentID
			n.ParentID = &pid
		}
		if contentID.Valid {
			cid := contentID.UUID
			n.ContentID = &cid
		}
		nodes[id] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("files: iterate rows: %w", err)
	}
	return nodes, nil
}

// loadFileShares 读出 file_shares 全表,填进对应节点的 Share 字段(不判断
// 过期——过期是读的时候才算,见 Node.ActiveShare),并返回 token -> file id
// 的反向索引。悬空行(file_id 在 nodes 里已经不存在)理论上不该出现——
// 删除文件时 file_shares 行和 files 行在同一个事务里一起清理(trashOne)
// ——出现时直接跳过,不阻塞启动。
func loadFileShares(ctx context.Context, cfg *resolved, nodes map[uuid.UUID]Node) (map[string]uuid.UUID, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT file_id, token, expires_at FROM `%s`", cfg.sharesTable))
	if err != nil {
		return nil, fmt.Errorf("files: load shares: %w", err)
	}
	defer rows.Close()

	shareTokens := make(map[string]uuid.UUID)
	for rows.Next() {
		var (
			fileID    uuid.UUID
			token     string
			expiresAt sql.NullTime
		)
		if err := rows.Scan(&fileID, &token, &expiresAt); err != nil {
			return nil, fmt.Errorf("files: scan share row: %w", err)
		}
		n, ok := nodes[fileID]
		if !ok {
			continue
		}
		share := &Share{Token: token}
		if expiresAt.Valid {
			t := expiresAt.Time
			share.ExpiresAt = &t
		}
		n.Share = share
		nodes[fileID] = n
		shareTokens[token] = fileID
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("files: iterate share rows: %w", err)
	}
	return shareTokens, nil
}

func loadTrashTable(ctx context.Context, cfg *resolved) (map[uuid.UUID]TrashRow, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id, owner_id, batch_id, content_id, size_bytes, modified_at, full_path, origin_parent_path, entry_type, display_name, deleted_at FROM `%s`",
		cfg.trashTable))
	if err != nil {
		return nil, fmt.Errorf("files: load trash: %w", err)
	}
	defer rows.Close()

	trash := make(map[uuid.UUID]TrashRow)
	for rows.Next() {
		var r TrashRow
		var entryType string
		if err := rows.Scan(&r.ID, &r.OwnerID, &r.BatchID, &r.ContentID, &r.SizeBytes, &r.ModifiedAt,
			&r.FullPath, &r.OriginParentPath, &entryType, &r.DisplayName, &r.DeletedAt); err != nil {
			return nil, fmt.Errorf("files: scan trash row: %w", err)
		}
		r.EntryType = NodeType(entryType)
		trash[r.ID] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("files: iterate trash rows: %w", err)
	}
	return trash, nil
}

// insertFileRow 往 files 表插一行,ex 可以是 *database.DB(独立写入)也可以是
// *database.Tx(和其它写入绑在同一个事务里,比如 Restore 重建目录结构)。
func insertFileRow(ctx context.Context, ex execer, table string, ownerID uuid.UUID, parentID *uuid.UUID, name string, typ NodeType, sizeBytes int64, contentID *uuid.UUID, when time.Time) (uuid.UUID, error) {
	var contentVal any
	if contentID != nil {
		b := *contentID
		contentVal = b[:]
	}
	id := idgen.New()
	parentVal := parentIDValue(parentID)
	_, err := ex.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (id, owner_id, parent_id, name, type, size_bytes, content_id, created_at, modified_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)", table),
		id[:], ownerID[:], parentVal[:], name, string(typ), sizeBytes, contentVal, when, when)
	if err != nil {
		return uuid.UUID{}, err
	}
	return id, nil
}

// insertTrashRow 往 trashed_files 表插一行,返回分配到的新主键。
func insertTrashRow(ctx context.Context, ex execer, table string, r TrashRow) (uuid.UUID, error) {
	id := idgen.New()
	_, err := ex.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (id, owner_id, batch_id, content_id, size_bytes, modified_at, full_path, origin_parent_path, entry_type, display_name, deleted_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)", table),
		id[:], r.OwnerID[:], r.BatchID[:], r.ContentID[:], r.SizeBytes, r.ModifiedAt, r.FullPath, r.OriginParentPath,
		string(r.EntryType), r.DisplayName, r.DeletedAt)
	if err != nil {
		return uuid.UUID{}, err
	}
	return id, nil
}

// FileStats 是 Stats()/TrashStats() 的聚合结果。docs/slices/16-defer-file-commit.md:
// 文件节点不再有 pending 中间态,不再区分 Committed/Pending,只有一个 Total。
type FileStats struct {
	Total        int
	LogicalBytes uint64
}

// Stats 遍历内存节点树按 Type 计数,供后台看板(docs/slices/
// 11-admin-dashboard.md)聚合展示,只统计文件(文件夹恒为 0 字节,对存储没有
// 意义)。不产生任何 SQL——files 表的内存镜像本就是唯一真相来源。
func (s *Service) Stats(_ context.Context) FileStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	var st FileStats
	for _, n := range s.nodes {
		if n.Type != TypeFile {
			continue
		}
		st.Total++
		st.LogicalBytes += uint64(n.SizeBytes)
	}
	return st
}

// TrashStats 是回收站占用统计(docs/slices/23-recycle-bin.md §4 admin
// overview 的 trash 字段),供后台看板展示,统计全部用户。Total 是分组后的
// 条目数(按 BatchID 去重)——一个删除的目录不管里面有几个文件都只算一项,
// 和 ListTrash 展示的粒度保持一致。LogicalBytes 是全部行 size_bytes 求和。
func (s *Service) TrashStats(_ context.Context) FileStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	batches := make(map[uuid.UUID]struct{})
	var st FileStats
	for _, r := range s.trash {
		batches[r.BatchID] = struct{}{}
		st.LogicalBytes += uint64(r.SizeBytes)
	}
	st.Total = len(batches)
	return st
}

// UserStats 和 Stats() 同一套"遍历内存节点树求和"逻辑,但按 ownerID 过滤到
// 一个用户,供 GET /api/v1/files/stats(docs/slices/
// 44-storage-stats-and-trash-retention.md §4)展示"我的存储用量"用。只统计
// 文件(文件夹恒为 0 字节),天然不含回收站——s.nodes 本来就只装存活节点。
func (s *Service) UserStats(_ context.Context, ownerID uuid.UUID) FileStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	var st FileStats
	for _, n := range s.nodes {
		if n.Type != TypeFile || n.OwnerID != ownerID {
			continue
		}
		st.Total++
		st.LogicalBytes += uint64(n.SizeBytes)
	}
	return st
}

// TrashRetentionDuration 是回收站条目的固定保留期限(docs/slices/
// 44-storage-stats-and-trash-retention.md §1:用户明确要求固定 30 天,不做成
// 可配置项)。
const TrashRetentionDuration = 30 * 24 * time.Hour

// PurgeExpiredTrash 物理删除 deleted_at 早于 TrashRetentionDuration 的全部
// trashed_files 行(跨全部用户——和 s3sync.scanOnce 同一种"系统级后台扫描"
// 范围,不是只扫某个用户)。和 EmptyTrash/PurgeDeleted 同一套"直接 DELETE
// trashed_files 行"逻辑,不触碰 zone_contents——物理 zone 回收由独立的 Deep GC
// 环节(切片 17/18)负责。
func (s *Service) PurgeExpiredTrash(ctx context.Context) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	cutoff := cfg.now().Add(-TrashRetentionDuration)
	var doomed []uuid.UUID
	for id, r := range s.trash {
		if r.DeletedAt.Before(cutoff) {
			doomed = append(doomed, id)
		}
	}
	if len(doomed) == 0 {
		return nil
	}

	placeholders := make([]string, len(doomed))
	args := make([]any, len(doomed))
	for i, id := range doomed {
		placeholders[i] = "?"
		args[i] = id[:]
	}
	query := fmt.Sprintf("DELETE FROM `%s` WHERE id IN (%s)", cfg.trashTable, strings.Join(placeholders, ","))
	if _, err := cfg.db.ExecContext(ctx, query, args...); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("purge expired trash: %w", err)}
	}
	for _, id := range doomed {
		delete(s.trash, id)
	}
	return nil
}

// RunTrashRetentionSweep 阻塞运行直到 ctx 被取消,每隔 scanInterval 调一次
// PurgeExpiredTrash,和 internal/s3sync.Service.RunScheduler 同一种
// "go xxx.Run(ctx, interval)"启动方式(cmd/zonevaultd/main.go)。单次扫描
// 失败安静跳过,下一轮再试,不能让后台协程的一次性错误变成整个进程的阻断
// (同 s3sync.scanOnce)。
func (s *Service) RunTrashRetentionSweep(ctx context.Context, scanInterval time.Duration) {
	ticker := time.NewTicker(scanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.PurgeExpiredTrash(ctx)
		}
	}
}

// ContentIDsInUse 返回当前被至少一个节点引用的 content_id 集合,供
// internal/zonewrite 的浅/深 GC 做引用计数——"这份内容还有没有人指着"。
// 回收站里的文件虽然已经从 files 表移出,它们在 trashed_files 里的记录仍然
// 引用着自己的 content_id,同样要算"在用",不能被 GC 误回收(和旧版软删除
// 设计下"不联动 GC"是同一个精神,只是引用现在来自两张表)。
//
// 返回的是一份快照拷贝,调用方可以在不持有本包锁的情况下慢慢用。
func (s *Service) ContentIDsInUse() map[uuid.UUID]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	inUse := make(map[uuid.UUID]struct{})
	for _, n := range s.nodes {
		if n.ContentID != nil {
			inUse[*n.ContentID] = struct{}{}
		}
	}
	for _, r := range s.trash {
		inUse[r.ContentID] = struct{}{}
	}
	return inUse
}

// maxChildrenPageSize 是 docs/slices/20-file-list-pagination.md §4 确认的
// pageSize 上限,和前端下拉框的最大档位一致,超出静默截断,不报错。
const maxChildrenPageSize = 200

// ListChildrenParams 是 §4 确认的分页参数。PageSize <= 0 表示不分页,原样
// 返回目录下全部条目(和分页功能上线前的行为完全一致)——这是
// uploadLanded()/既有调用点零改动兼容的关键,不能改成"省略时套用默认值"。
type ListChildrenParams struct {
	Page     int // <= 0 按 1 处理
	PageSize int // <= 0 表示不分页;> maxChildrenPageSize 截断
	// Search/Type/SortBy/SortDir 是切片 42(docs/slices/42-file-list-search-sort-filter.md
	// §4)新增的搜索/类型筛选/排序参数,全部可选、省略时行为和这几个字段引入前完全
	// 一致(不过滤、按 childrenOf 既有的"文件夹在前+名称升序"排序)。
	Search  string // 大小写不敏感子串匹配 Name;空=不过滤
	Type    string // "folder" | "file";其它值(含空)=不筛选
	SortBy  string // "name"(默认) | "size" | "modified";不认识的值按 "name" 处理
	SortDir string // "asc"(默认) | "desc";不认识的值按 "asc" 处理
}

// ListChildren 实现 §4.1 GET /api/v1/files。parentID 为 nil 时列出根目录,
// folder 返回值随之为 nil。total 是该目录下条目总数,不分页时等于
// len(items)。
func (s *Service) ListChildren(_ context.Context, ownerID uuid.UUID, parentID *uuid.UUID, params ListChildrenParams) (folder *Node, items []Node, total int, ferr *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if parentID != nil {
		n, ok := s.findOwned(ownerID, *parentID)
		if !ok || n.Type != TypeFolder {
			return nil, nil, 0, &Error{Code: CodeNotFound}
		}
		folder = &n
	}

	all := filterAndSortChildren(s.childrenOf(ownerID, parentID), params)
	total = len(all)
	if params.PageSize <= 0 {
		return folder, all, total, nil
	}

	pageSize := params.PageSize
	if pageSize > maxChildrenPageSize {
		pageSize = maxChildrenPageSize
	}
	page := params.Page
	if page <= 0 {
		page = 1
	}

	start, end := pageBounds(total, page, pageSize)
	if start == total {
		return folder, []Node{}, total, nil
	}
	return folder, all[start:end], total, nil
}

// CreateFolder 实现 §4.2 POST /api/v1/files/folders。
func (s *Service) CreateFolder(ctx context.Context, ownerID uuid.UUID, parentID *uuid.UUID, name string) (Node, *Error) {
	cleanName, verr := validateName(name)
	if verr != nil {
		return Node{}, verr
	}
	cfg, err := s.resolve()
	if err != nil {
		return Node{}, &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if parentID != nil {
		parent, ok := s.findOwned(ownerID, *parentID)
		if !ok || parent.Type != TypeFolder {
			return Node{}, &Error{Code: CodeParentNotFound}
		}
	}
	if s.nameTaken(ownerID, parentID, cleanName, uuid.Nil) {
		return Node{}, &Error{Code: CodeDuplicateName}
	}

	now := s.now()
	id, err := insertFileRow(ctx, cfg.db, cfg.filesTable, ownerID, parentID, cleanName, TypeFolder, 0, nil, now)
	if err != nil {
		if isDuplicateKeyErr(err) {
			return Node{}, &Error{Code: CodeDuplicateName}
		}
		return Node{}, &Error{Code: CodeInternal, Err: fmt.Errorf("insert folder: %w", err)}
	}

	node := Node{ID: id, OwnerID: ownerID, Name: cleanName, Type: TypeFolder, ParentID: parentID, SizeBytes: 0, ModifiedAt: now}
	s.nodes[id] = node
	return node, nil
}

// CreateFile 实现 §4.3/§4.4 POST /api/v1/files/upload(以及免传的 .../commit)
// 的落地部分。docs/slices/16-defer-file-commit.md §3.1:只有内容已经真正写
// 进 zone(或命中跨用户去重)、contentID 已知时才会调用这个方法——调用方是
// internal/zonewrite 的消费流程,不再是上传请求本身(上传请求现在只插一行
// upload_tasks,见 TargetAvailable)。
func (s *Service) CreateFile(ctx context.Context, ownerID uuid.UUID, parentID *uuid.UUID, name string, sizeBytes int64, contentID uuid.UUID) (Node, *Error) {
	cleanName, verr := validateName(name)
	if verr != nil {
		return Node{}, verr
	}
	cfg, err := s.resolve()
	if err != nil {
		return Node{}, &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if parentID != nil {
		parent, ok := s.findOwned(ownerID, *parentID)
		if !ok || parent.Type != TypeFolder {
			return Node{}, &Error{Code: CodeParentNotFound}
		}
	}
	if s.nameTaken(ownerID, parentID, cleanName, uuid.Nil) {
		return Node{}, &Error{Code: CodeDuplicateName}
	}

	now := s.now()
	id, err := insertFileRow(ctx, cfg.db, cfg.filesTable, ownerID, parentID, cleanName, TypeFile, sizeBytes, &contentID, now)
	if err != nil {
		if isDuplicateKeyErr(err) {
			return Node{}, &Error{Code: CodeDuplicateName}
		}
		return Node{}, &Error{Code: CodeInternal, Err: fmt.Errorf("insert file: %w", err)}
	}

	cid := contentID
	node := Node{
		ID: id, OwnerID: ownerID, Name: cleanName, Type: TypeFile, ParentID: parentID,
		SizeBytes: sizeBytes, ContentID: &cid, ModifiedAt: now,
	}
	s.nodes[id] = node
	return node, nil
}

// FindChild 只读查找 parentID 目录下是否有叫 name 的存活节点(文件或文件夹都
// 可能),供切片 26(docs/slices/26-s3-object-read-write.md §3.1)的
// EnsureFolderPath/S3 对象解析复用,不用各自重新实现一遍 nameTaken 那套遍历。
func (s *Service) FindChild(_ context.Context, ownerID uuid.UUID, parentID *uuid.UUID, name string) (Node, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	for _, n := range s.nodes {
		if n.OwnerID == ownerID && sameParent(n.ParentID, parentID) && n.Name == name {
			return n, true
		}
	}
	return Node{}, false
}

// EnsureFolderPath 是 S3 PutObject 独有的隐式建目录("mkdir -p"，docs/slices/
// 26-s3-object-read-write.md §1.5/§3.1):从 startParentID 开始，对 segments
// 里每一段——已存在且是文件夹就下钻，已存在且是文件就报 CodeNameIsFile，不
// 存在就新建。不在整个调用过程中持有一把锁跨段——每一段各自的查找/创建都是
// 独立的原子操作，两个并发请求争抢同一段目录时，后到的一方会在 CreateFolder
// 撞上 CodeDuplicateName 后重新 FindChild 一次，success 语义等同于"这段目录
// 已经存在，直接复用"，不是新错误。Web 端 CreateFolder 本身的"必须先建父
// 目录"语义不受影响，这个方法不给 Web 端用。
func (s *Service) EnsureFolderPath(ctx context.Context, ownerID uuid.UUID, startParentID *uuid.UUID, segments []string) (*uuid.UUID, *Error) {
	parentID := startParentID
	for _, seg := range segments {
		if node, ok := s.FindChild(ctx, ownerID, parentID, seg); ok {
			if node.Type != TypeFolder {
				return nil, &Error{Code: CodeNameIsFile}
			}
			id := node.ID
			parentID = &id
			continue
		}

		node, ferr := s.CreateFolder(ctx, ownerID, parentID, seg)
		if ferr != nil {
			if ferr.Code != CodeDuplicateName {
				return nil, ferr
			}
			// 竞态:在 FindChild 没找到和 CreateFolder 之间，另一个请求先建好
			// 了同名目录。重新查一次，能找到且是文件夹就当作复用成功。
			existing, ok := s.FindChild(ctx, ownerID, parentID, seg)
			if !ok || existing.Type != TypeFolder {
				return nil, &Error{Code: CodeNameIsFile}
			}
			id := existing.ID
			parentID = &id
			continue
		}
		parentID = &node.ID
	}
	return parentID, nil
}

// PutFile 是 S3 PutObject 的覆盖写入口(docs/slices/26-s3-object-read-write.md
// §1.4 决策 3/§3.1):目标不存在时行为等同 CreateFile；目标存在且是文件时
// 原地 UPDATE size_bytes/content_id/modified_at，节点 id 不变，旧 content_id
// 不特殊处理，变孤儿后交给既有 GC 回收(不进回收站，决策 3 已确认)；目标存在
// 且是文件夹时报 CodeNameIsFolder。CreateFile 本身不改行为，继续给 Web 端用。
func (s *Service) PutFile(ctx context.Context, ownerID uuid.UUID, parentID *uuid.UUID, name string, sizeBytes int64, contentID uuid.UUID) (Node, *Error) {
	cleanName, verr := validateName(name)
	if verr != nil {
		return Node{}, verr
	}
	cfg, err := s.resolve()
	if err != nil {
		return Node{}, &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if parentID != nil {
		parent, ok := s.findOwned(ownerID, *parentID)
		if !ok || parent.Type != TypeFolder {
			return Node{}, &Error{Code: CodeParentNotFound}
		}
	}

	var existing *Node
	for _, n := range s.nodes {
		if n.OwnerID == ownerID && sameParent(n.ParentID, parentID) && n.Name == cleanName {
			cp := n
			existing = &cp
			break
		}
	}

	now := s.now()
	if existing != nil {
		if existing.Type != TypeFile {
			return Node{}, &Error{Code: CodeNameIsFolder}
		}
		if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
			"UPDATE `%s` SET size_bytes = ?, content_id = ?, modified_at = ? WHERE id = ?", cfg.filesTable),
			sizeBytes, contentID[:], now, existing.ID[:]); err != nil {
			return Node{}, &Error{Code: CodeInternal, Err: fmt.Errorf("put file: %w", err)}
		}
		existing.SizeBytes = sizeBytes
		cid := contentID
		existing.ContentID = &cid
		existing.ModifiedAt = now
		s.nodes[existing.ID] = *existing
		return *existing, nil
	}

	id, err := insertFileRow(ctx, cfg.db, cfg.filesTable, ownerID, parentID, cleanName, TypeFile, sizeBytes, &contentID, now)
	if err != nil {
		if isDuplicateKeyErr(err) {
			// 竞态:两个并发 PutObject 打到同一个 key，后到的一方在这里撞上
			// DB 唯一索引——不是失败，重新走一次原地覆盖分支即可，S3 对并发
			// 写同一个 key 本来就不承诺顺序，谁后落地谁生效。已经持有 s.mu，
			// 不能再调用会自己加锁的 FindChild(会自锁死锁)，直接查内存 map。
			var node Node
			var ok bool
			for _, n := range s.nodes {
				if n.OwnerID == ownerID && sameParent(n.ParentID, parentID) && n.Name == cleanName {
					node, ok = n, true
					break
				}
			}
			if !ok || node.Type != TypeFile {
				return Node{}, &Error{Code: CodeNameIsFolder}
			}
			if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
				"UPDATE `%s` SET size_bytes = ?, content_id = ?, modified_at = ? WHERE id = ?", cfg.filesTable),
				sizeBytes, contentID[:], now, node.ID[:]); err != nil {
				return Node{}, &Error{Code: CodeInternal, Err: fmt.Errorf("put file: retry after race: %w", err)}
			}
			cid := contentID
			node.SizeBytes = sizeBytes
			node.ContentID = &cid
			node.ModifiedAt = now
			s.nodes[node.ID] = node
			return node, nil
		}
		return Node{}, &Error{Code: CodeInternal, Err: fmt.Errorf("put file: %w", err)}
	}

	cid := contentID
	node := Node{
		ID: id, OwnerID: ownerID, Name: cleanName, Type: TypeFile, ParentID: parentID,
		SizeBytes: sizeBytes, ContentID: &cid, ModifiedAt: now,
	}
	s.nodes[id] = node
	return node, nil
}

// TargetAvailable 供 HTTP 上传接口在真正落地之前做前置校验(docs/slices/
// 16-defer-file-commit.md §3.2):校验 name 合法、parentID 存在且属于
// ownerID、目标目录下没有同名节点,通过后返回可以直接写入
// upload_tasks.path 的目标虚拟路径,形如 "/文档/收据/9月.pdf"。这只是"挡住
// 绝大多数冲突"的前置检查——worker 真正调用 CreateFile 时还会再做一次同样
// 的校验,那里才是排队期间竞态的最终兜底。
func (s *Service) TargetAvailable(_ context.Context, ownerID uuid.UUID, parentID *uuid.UUID, name string) (path string, ferr *Error) {
	cleanName, verr := validateName(name)
	if verr != nil {
		return "", verr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	var segments []string
	cur := parentID
	for cur != nil {
		n, ok := s.findOwned(ownerID, *cur)
		if !ok || n.Type != TypeFolder {
			return "", &Error{Code: CodeParentNotFound}
		}
		segments = append(segments, n.Name)
		cur = n.ParentID
	}
	if s.nameTaken(ownerID, parentID, cleanName, uuid.Nil) {
		return "", &Error{Code: CodeDuplicateName}
	}
	for i, j := 0, len(segments)-1; i < j; i, j = i+1, j-1 {
		segments[i], segments[j] = segments[j], segments[i]
	}
	segments = append(segments, cleanName)
	return "/" + strings.Join(segments, "/"), nil
}

// ResolvePath 是 TargetAvailable 拼出的虚拟路径的逆运算:把形如
// "/文档/收据/9月.pdf" 的字符串按 "/" 切分,沿 ownerID 的节点树逐级找到
// 父目录,供 internal/zonewrite 消费 upload_tasks.path 时定位真正要创建
// 节点的位置(docs/slices/16-defer-file-commit.md §3.2)。中途某一级文件夹
// 已经不存在(用户在 worker 处理前删除/改名了目标目录)返回
// CodeParentNotFound。
func (s *Service) ResolvePath(_ context.Context, ownerID uuid.UUID, path string) (parentID *uuid.UUID, name string, ferr *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segments) == 0 || segments[len(segments)-1] == "" {
		return nil, "", &Error{Code: CodeInvalidRequest}
	}

	var cur *uuid.UUID
	for _, seg := range segments[:len(segments)-1] {
		n, ok := s.findFolderByName(ownerID, cur, seg)
		if !ok {
			return nil, "", &Error{Code: CodeParentNotFound}
		}
		id := n.ID
		cur = &id
	}
	return cur, segments[len(segments)-1], nil
}

func (s *Service) findFolderByName(ownerID uuid.UUID, parentID *uuid.UUID, name string) (Node, bool) {
	for _, n := range s.nodes {
		if n.OwnerID == ownerID && n.Type == TypeFolder && sameParent(n.ParentID, parentID) && n.Name == name {
			return n, true
		}
	}
	return Node{}, false
}

// Get 实现 §4.4 下载的定位部分:只有存活的 file 节点可以下载——回收站里的
// 文件已经不在 files 表里,自然也就"看不见"、下载不了。
func (s *Service) Get(_ context.Context, ownerID, id uuid.UUID) (Node, *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	n, ok := s.findOwned(ownerID, id)
	if !ok || n.Type != TypeFile {
		return Node{}, &Error{Code: CodeNotFound}
	}
	return n, nil
}

// GetNode 返回 id 对应的存活节点,文件或文件夹都可以——和 Get 不同,Get 是
// 给下载用的只接受文件。切片 25 的 S3 桶管理用这个校验"绑定目录"存在、
// 属于当前用户、且确实是文件夹。
func (s *Service) GetNode(_ context.Context, ownerID, id uuid.UUID) (Node, *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	n, ok := s.findOwned(ownerID, id)
	if !ok {
		return Node{}, &Error{Code: CodeNotFound}
	}
	return n, nil
}

// GetSharedContent 返回 token 对应的、当前处于活跃分享状态的存活文件节点,
// 给无认证的 GET /public/s/{token} 用(docs/slices/33-file-share-links.md
// §4.3),替代切片 29 的 GetPublic。token 不存在、对应节点不是文件、分享
// 已过期三种情况统一返回 CodeNotFound,不区分——避免通过错误差异探测出
// "这个 token 曾经有效"(沿用切片 29 §1.6 的思路)。
func (s *Service) GetSharedContent(_ context.Context, token string) (Node, *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	id, ok := s.shareTokens[token]
	if !ok {
		return Node{}, &Error{Code: CodeNotFound}
	}
	n, ok := s.nodes[id]
	if !ok || n.ActiveShare(s.now()) == nil {
		return Node{}, &Error{Code: CodeNotFound}
	}
	return n, nil
}

// ResolveSharedPath 在 GetSharedContent 定位到的分享根节点基础上,按
// segments 逐级在子节点里按名字查找(docs/slices/34-folder-share-links.md
// §1.5 选定的递归浏览)。segments 为空时 root 和 target 是同一个节点,等价
// 于 GetSharedContent 本身。中途任何一段找不到、或者路径没走完就在一个
// 文件上(文件没有子节点)——统一按"token 本身无效"同一种 404 处理,不额外
// 区分,理由和切片 29/33 里"不区分不存在/已过期"一致:都是为了不让访问者
// 从错误类型反推出"这个路径以前存在过"这类信息。每一步都是"在当前节点的
// 子节点里按名字找",天然把访问者限制在分享出去的子树内,不需要额外的越权
// 检查。
//
// 同时返回 root 是因为访问者浏览到子文件夹时,面包屑要显示"分享根目录的
// 真实名字 / .../ 当前目录",而分享根目录的名字不会出现在 URL 路径里
// (URL 路径只由 segments 这些"往下钻"的子节点名字组成,根节点本身只由
// token 代表)——调用方(httpapi)不用再单独发一次 GetSharedContent 来问
// 根目录叫什么。
func (s *Service) ResolveSharedPath(ctx context.Context, token string, segments []string) (root Node, target Node, ferr *Error) {
	root, ferr = s.GetSharedContent(ctx, token)
	if ferr != nil {
		return Node{}, Node{}, ferr
	}
	target = root
	for _, seg := range segments {
		if target.Type != TypeFolder {
			return Node{}, Node{}, &Error{Code: CodeNotFound}
		}
		child, ok := s.FindChild(ctx, target.OwnerID, &target.ID, seg)
		if !ok {
			return Node{}, Node{}, &Error{Code: CodeNotFound}
		}
		target = child
	}
	return root, target, nil
}

// SetShare 生成或重新生成一个文件/文件夹节点的分享链接(docs/slices/
// 33-file-share-links.md §4.1,docs/slices/34-folder-share-links.md
// §3.1 扩展到文件夹):不管调用前是否已有活跃分享,效果都是换发一个新
// token、按 expiresAt 覆盖过期时间,旧 token(如果有)立刻失效——对
// file_shares 按 file_id 做 upsert,不是"先查状态再决定报错还是覆盖"。
// expiresAt 为 nil 表示永久有效,非 nil 时必须晚于当前时间。文件夹如果是
// 某个 S3 桶的根目录直接拒绝(FOLDER_BOUND_AS_BUCKET),避免和切片 31 的
// 桶公开读机制重叠。
func (s *Service) SetShare(ctx context.Context, ownerID, id uuid.UUID, expiresAt *time.Time) (Node, *Error) {
	cfg, err := s.resolve()
	if err != nil {
		return Node{}, &Error{Code: CodeInternal, Err: err}
	}
	if expiresAt != nil && !expiresAt.After(s.now()) {
		return Node{}, invalidRequest("expiresAt 必须晚于当前时间")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	n, ok := s.findOwned(ownerID, id)
	if !ok {
		return Node{}, &Error{Code: CodeNotFound}
	}
	if ferr := s.checkNotBucketRoot(ctx, id); ferr != nil {
		return Node{}, ferr
	}

	token, terr := newShareToken()
	if terr != nil {
		return Node{}, &Error{Code: CodeInternal, Err: fmt.Errorf("generate share token: %w", terr)}
	}

	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (file_id, token, expires_at, created_at) VALUES (?, ?, ?, ?) "+
			"ON CONFLICT(file_id) DO UPDATE SET token = excluded.token, expires_at = excluded.expires_at, created_at = excluded.created_at",
		cfg.sharesTable),
		id[:], token, expiresAt, s.now()); err != nil {
		return Node{}, &Error{Code: CodeInternal, Err: fmt.Errorf("set share: %w", err)}
	}

	if n.Share != nil {
		delete(s.shareTokens, n.Share.Token)
	}
	n.Share = &Share{Token: token, ExpiresAt: expiresAt}
	s.nodes[id] = n
	s.shareTokens[token] = id
	return n, nil
}

// RevokeShare 取消一个文件/文件夹节点的分享(docs/slices/
// 33-file-share-links.md §4.2,docs/slices/34-folder-share-links.md §3.1
// 扩展到文件夹)。幂等:没有活跃分享(含从没分享过、分享已过期但记录还没
// 被覆盖)时再调用同样直接成功,不报错、不写库。桶根目录检查和 SetShare
// 保持一致(即使桶根目录理论上不可能已经有分享记录)。
func (s *Service) RevokeShare(ctx context.Context, ownerID, id uuid.UUID) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	n, ok := s.findOwned(ownerID, id)
	if !ok {
		return &Error{Code: CodeNotFound}
	}
	if ferr := s.checkNotBucketRoot(ctx, id); ferr != nil {
		return ferr
	}
	if n.Share == nil {
		return nil
	}

	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE file_id = ?", cfg.sharesTable),
		id[:]); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("revoke share: %w", err)}
	}

	delete(s.shareTokens, n.Share.Token)
	n.Share = nil
	s.nodes[id] = n
	return nil
}

// newShareToken 生成一个 64 位十六进制的分享 token,和 internal/auth 的
// 会话 token、internal/s3 的访问密钥用同一套 crypto/rand + hex 办法
// (docs/slices/33-file-share-links.md §1.8/§5.1:明文存储,不像会话 token
// 那样哈希——分享链接要能在"已分享"弹窗里随时原样再展示给用户)。
func newShareToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// FullPath 返回 id 当前的完整虚拟路径(含它自己的名字),和 TrashRow.FullPath
// 是同一套记法,但读的是存活树的实时位置,不是删除时的路径快照。切片 25 的
// S3 桶管理用它计算"绑定目录"的当前显示路径,以及建桶时的嵌套包含关系校验
// (两个桶的根路径互为前缀即视为嵌套,见 docs/slices/25-s3-endpoint-and-buckets.md §1.3)。
func (s *Service) FullPath(_ context.Context, ownerID, id uuid.UUID) (string, *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	n, ok := s.findOwned(ownerID, id)
	if !ok {
		return "", &Error{Code: CodeNotFound}
	}
	return s.fullPathOf(n), nil
}

// Move 实现 §4.5 POST /api/v1/files/{id}/move,同时覆盖改名和换目录。
func (s *Service) Move(ctx context.Context, ownerID, id uuid.UUID, newName string, newParentID *uuid.UUID) (Node, *Error) {
	cleanName, verr := validateName(newName)
	if verr != nil {
		return Node{}, verr
	}
	cfg, err := s.resolve()
	if err != nil {
		return Node{}, &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	node, ok := s.findOwned(ownerID, id)
	if !ok {
		return Node{}, &Error{Code: CodeNotFound}
	}
	if ferr := s.checkNotBucketRoot(ctx, id); ferr != nil {
		return Node{}, ferr
	}
	if newParentID != nil {
		parent, ok := s.findOwned(ownerID, *newParentID)
		if !ok || parent.Type != TypeFolder {
			return Node{}, &Error{Code: CodeNotFound}
		}
		if node.Type == TypeFolder && s.isSelfOrDescendant(ownerID, id, *newParentID) {
			return Node{}, &Error{Code: CodeCannotMoveIntoDescendant}
		}
	}
	if s.nameTaken(ownerID, newParentID, cleanName, id) {
		return Node{}, &Error{Code: CodeDuplicateName}
	}

	// 不检查 RowsAffected:findOwned 已经在同一把锁内确认过这一行存在,
	// no-op 改名同样成功，不能用某个驱动的更新计数表达业务存在性。
	// TestMoveAllowsNoOpRename 覆盖该场景。
	now := s.now()
	newParentVal := parentIDValue(newParentID)
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET parent_id = ?, name = ?, modified_at = ? WHERE id = ?", cfg.filesTable),
		newParentVal[:], cleanName, now, id[:]); err != nil {
		if isDuplicateKeyErr(err) {
			return Node{}, &Error{Code: CodeDuplicateName}
		}
		return Node{}, &Error{Code: CodeInternal, Err: fmt.Errorf("move: %w", err)}
	}

	node.Name = cleanName
	node.ParentID = newParentID
	node.ModifiedAt = now
	s.nodes[id] = node
	return node, nil
}

// BatchMove 实现 docs/slices/22-batch-file-operations.md §4.1
// POST /api/v1/files/batch/move:把 ids 里的每一项移动到同一个目标目录下,
// 不改名。全部合法才生效——任一 id 不存在/不属于当前用户/会形成自我嵌套/
// 与目标目录下现有项重名,整批都不生效,不做部分成功。和单条目 Move 不同,
// 批量移动本身不支持改名,重名只能算失败,不会静默让调用方二选一。
func (s *Service) BatchMove(ctx context.Context, ownerID uuid.UUID, ids []uuid.UUID, parentID *uuid.UUID) ([]Node, *Error) {
	if len(ids) == 0 {
		return nil, invalidRequest("ids 不能为空")
	}
	cfg, err := s.resolve()
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if parentID != nil {
		parent, ok := s.findOwned(ownerID, *parentID)
		if !ok || parent.Type != TypeFolder {
			return nil, &Error{Code: CodeNotFound}
		}
	}

	targets := make([]Node, 0, len(ids))
	seen := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		node, ok := s.findOwned(ownerID, id)
		if !ok {
			return nil, &Error{Code: CodeNotFound}
		}
		if ferr := s.checkNotBucketRoot(ctx, id); ferr != nil {
			return nil, ferr
		}
		if parentID != nil && node.Type == TypeFolder && s.isSelfOrDescendant(ownerID, id, *parentID) {
			return nil, &Error{Code: CodeCannotMoveIntoDescendant}
		}
		if s.nameTaken(ownerID, parentID, node.Name, id) {
			return nil, &Error{Code: CodeDuplicateName, ConflictName: node.Name}
		}
		targets = append(targets, node)
	}

	now := s.now()
	placeholders := make([]string, len(targets))
	args := make([]any, 0, len(targets)+2)
	parentVal := parentIDValue(parentID)
	args = append(args, parentVal[:], now)
	for i, n := range targets {
		placeholders[i] = "?"
		args = append(args, n.ID[:])
	}
	query := fmt.Sprintf("UPDATE `%s` SET parent_id = ?, modified_at = ? WHERE id IN (%s)",
		cfg.filesTable, strings.Join(placeholders, ","))
	if _, err := cfg.db.ExecContext(ctx, query, args...); err != nil {
		if isDuplicateKeyErr(err) {
			return nil, &Error{Code: CodeDuplicateName}
		}
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("batch move: %w", err)}
	}

	for i := range targets {
		targets[i].ParentID = parentID
		targets[i].ModifiedAt = now
		s.nodes[targets[i].ID] = targets[i]
	}
	return targets, nil
}

// trashPlan 算出把 target 移入回收站需要的两件事:doomed 是要从 files 表
// 物理删除的整棵子树(target 自身 + 全部子孙),rows 是要写进 trashed_files
// 的行——只有文件会产生行,目录本身不留任何痕迹。子树里的每个文件各自算
// 出自己的 FullPath,但 EntryType/DisplayName/OriginParentPath 统一用
// target 自己的类型、名字和父路径,不是每个文件各自的(docs/slices/
// 23-recycle-bin.md §4 第二版设计:前台按这几个字段分组合并显示)。
func (s *Service) trashPlan(ownerID uuid.UUID, target Node, batchTime time.Time) (doomed []uuid.UUID, rows []TrashRow) {
	originParentPath := s.parentPathOf(target)
	for _, id := range s.collectSubtree(ownerID, target.ID) {
		doomed = append(doomed, id)
		n := s.nodes[id]
		if n.Type != TypeFile {
			continue
		}
		rows = append(rows, TrashRow{
			OwnerID:          ownerID,
			BatchID:          target.ID,
			ContentID:        *n.ContentID,
			SizeBytes:        n.SizeBytes,
			ModifiedAt:       n.ModifiedAt,
			FullPath:         s.fullPathOf(n),
			OriginParentPath: originParentPath,
			EntryType:        target.Type,
			DisplayName:      target.Name,
			DeletedAt:        batchTime,
		})
	}
	return doomed, rows
}

// trashOne 把 target(已确认属于 ownerID)连同它的整棵子树移入回收站:子树
// 里的文件各自写一行 trashed_files,整棵子树物理从 files 表移除。目录如果
// 递归下来一个文件都没有,不产生任何 trashed_files 行——这个目录删除后在
// 回收站里没有任何痕迹,无法还原,这是这版设计接受的代价(docs/slices/
// 23-recycle-bin.md §4)。写入 trashed_files 和物理删除 files 行绑在同一个
// 事务里,防止中途失败留下"trashed_files 多了几行但对应的 files 行还在"
// 这种不一致状态。调用方已持锁。
func (s *Service) trashOne(ctx context.Context, cfg *resolved, ownerID uuid.UUID, target Node) *Error {
	now := s.now()
	doomed, rows := s.trashPlan(ownerID, target, now)

	// 整棵子树都要检查,不只是 target 自己——删除一个文件夹会连带物理移除
	// 它全部的子孙节点,子孙里任何一个是桶根都会让那个桶悬空。
	if ferr := s.checkNotBucketRoot(ctx, doomed...); ferr != nil {
		return ferr
	}

	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("delete: begin tx: %w", err)}
	}
	defer tx.Rollback()

	for i := range rows {
		id, err := insertTrashRow(ctx, tx, cfg.trashTable, rows[i])
		if err != nil {
			return &Error{Code: CodeInternal, Err: fmt.Errorf("delete: insert trash row: %w", err)}
		}
		rows[i].ID = id
	}

	placeholders := make([]string, len(doomed))
	args := make([]any, len(doomed))
	for i, id := range doomed {
		placeholders[i] = "?"
		args[i] = id[:]
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s` WHERE id IN (%s)",
		cfg.filesTable, strings.Join(placeholders, ",")), args...); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("delete: %w", err)}
	}
	// 分享记录跟着一起清理(docs/slices/33-file-share-links.md §5.3):
	// file_shares 没有外键,靠这里在同一个事务里手动删除,无条件删——不管
	// doomed 里的每个 id 当初有没有分享过。
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s` WHERE file_id IN (%s)",
		cfg.sharesTable, strings.Join(placeholders, ",")), args...); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("delete: clear shares: %w", err)}
	}

	if err := tx.Commit(); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("delete: commit: %w", err)}
	}

	for _, r := range rows {
		s.trash[r.ID] = r
	}
	for _, id := range doomed {
		if n, ok := s.nodes[id]; ok && n.Share != nil {
			delete(s.shareTokens, n.Share.Token)
		}
		delete(s.nodes, id)
	}
	return nil
}

// Delete 实现 §4.6 DELETE /api/v1/files/{id}(docs/slices/23-recycle-bin.md
// §4 第二版设计):把节点连同其子树移入回收站,files 表里物理移除。
func (s *Service) Delete(ctx context.Context, ownerID, id uuid.UUID) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	target, ok := s.findOwned(ownerID, id)
	if !ok {
		return &Error{Code: CodeNotFound}
	}
	return s.trashOne(ctx, cfg, ownerID, target)
}

// BatchDelete 实现 §4.2 POST /api/v1/files/batch/delete(docs/slices/
// 23-recycle-bin.md §4):把 ids 里的每一项移入回收站。批量删除天然幂等——
// ids 中已被同批次其它项(作为其祖先文件夹)级联覆盖的 id、以及不存在/不
// 属于当前用户的 id,都视为已完成,不报错,不影响其余项继续处理。每个
// 请求到的 id 各自独立生成一条回收站批次(batch_id = 它自己的原 id),不会
// 因为在同一次调用里被一起删除就合并成一条。
func (s *Service) BatchDelete(ctx context.Context, ownerID uuid.UUID, ids []uuid.UUID) *Error {
	if len(ids) == 0 {
		return invalidRequest("ids 不能为空")
	}
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	for _, id := range ids {
		target, ok := s.findOwned(ownerID, id)
		if !ok {
			continue
		}
		if ferr := s.trashOne(ctx, cfg, ownerID, target); ferr != nil {
			return ferr
		}
	}
	return nil
}

// pathKey 是路径重建时"某个父目录下某个名字"的查找键,同时覆盖存活树和
// 一次 Restore 调用里刚决定新建、还没提交的节点。
func pathKey(parentID *uuid.UUID, name string) string {
	return fmt.Sprintf("%s\x00%s", parentIDValue(parentID), name)
}

// splitPath 把 "/项目文档/2026-Q3/旧笔记.txt" 这样的虚拟路径切成非空段,
// 最后一段是文件名,前面的是逐级目录名。
func splitPath(p string) []string {
	trimmed := strings.Trim(p, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

// Restore 实现 docs/slices/23-recycle-bin.md §4 POST /api/v1/files/trash/restore
// (第二版设计):按 batch_id 把回收站里的文件重新建回 files 表,按每一行的
// FullPath 重建所需的目录结构——路径上某一段当前有同名存活文件夹就复用,
// 没有就新建;同一次调用里后面处理的文件如果用得到前面刚建的目录会直接
// 复用,不会重复建。路径上某一段该是文件夹的位置被同名的存活文件占用,或者
// 最终要落地的位置已经有同名的存活节点,都算冲突(DUPLICATE_NAME)。全部
// 合法才生效——任一 batch_id 不存在/不属于当前用户,或者任何一处冲突,
// 整个请求都不生效,不做部分成功;全程在一个 SQL 事务里进行,防止处理到
// 一半失败留下"新建了一部分目录但没能清掉对应回收站行"这种不一致状态。
//
// 响应数组按请求里各 batch_id 的顺序,每个 batch_id 对应一个"代表节点":
// entry_type=file 的批次就是那一个文件;entry_type=folder 的批次是
// origin_parent_path+display_name 那一层目录(不管是复用的存活目录还是这次
// 刚建的)——和第一版设计"响应只包含请求中的顶层项,不包含被一并还原的
// 子孙"是同一个约定,调用方(HTTP 层)不用感知内部实现的变化。
func (s *Service) Restore(ctx context.Context, ownerID uuid.UUID, ids []uuid.UUID) ([]Node, *Error) {
	if len(ids) == 0 {
		return nil, invalidRequest("ids 不能为空")
	}
	cfg, err := s.resolve()
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	type batchPlan struct {
		batchID uuid.UUID
		rows    []TrashRow
	}
	var plans []batchPlan
	seenBatch := make(map[uuid.UUID]struct{}, len(ids))
	for _, batchID := range ids {
		if _, dup := seenBatch[batchID]; dup {
			continue
		}
		seenBatch[batchID] = struct{}{}
		var rows []TrashRow
		for _, r := range s.trash {
			if r.OwnerID == ownerID && r.BatchID == batchID {
				rows = append(rows, r)
			}
		}
		if len(rows) == 0 {
			return nil, &Error{Code: CodeNotFound}
		}
		sort.Slice(rows, func(i, j int) bool {
			return len(splitPath(rows[i].FullPath)) < len(splitPath(rows[j].FullPath))
		})
		plans = append(plans, batchPlan{batchID: batchID, rows: rows})
	}

	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("restore: begin tx: %w", err)}
	}
	defer tx.Rollback()

	now := s.now()
	resolvedPaths := make(map[string]Node, len(s.nodes))
	for _, n := range s.nodes {
		if n.OwnerID == ownerID {
			resolvedPaths[pathKey(n.ParentID, n.Name)] = n
		}
	}
	var pending []Node
	var consumed []uuid.UUID
	tops := make(map[uuid.UUID]uuid.UUID, len(plans))

	for _, plan := range plans {
		for i, row := range plan.rows {
			segments := splitPath(row.FullPath)
			if len(segments) == 0 {
				return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("restore: empty full_path on trash row %s", row.ID)}
			}
			originDepth := len(splitPath(row.OriginParentPath))

			var parentID *uuid.UUID
			var topID uuid.UUID
			for depth, seg := range segments[:len(segments)-1] {
				key := pathKey(parentID, seg)
				if existing, ok := resolvedPaths[key]; ok {
					if existing.Type != TypeFolder {
						return nil, &Error{Code: CodeDuplicateName, ConflictName: seg}
					}
					id := existing.ID
					parentID = &id
				} else {
					folderID, ierr := insertFileRow(ctx, tx, cfg.filesTable, ownerID, parentID, seg, TypeFolder, 0, nil, now)
					if ierr != nil {
						if isDuplicateKeyErr(ierr) {
							return nil, &Error{Code: CodeDuplicateName, ConflictName: seg}
						}
						return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("restore: create folder: %w", ierr)}
					}
					folder := Node{ID: folderID, OwnerID: ownerID, Name: seg, Type: TypeFolder, ParentID: parentID, ModifiedAt: now}
					resolvedPaths[key] = folder
					pending = append(pending, folder)
					parentID = &folderID
				}
				if depth == originDepth {
					topID = *parentID
				}
			}

			name := segments[len(segments)-1]
			key := pathKey(parentID, name)
			if _, conflict := resolvedPaths[key]; conflict {
				return nil, &Error{Code: CodeDuplicateName, ConflictName: name}
			}
			contentID := row.ContentID
			fileID, ierr := insertFileRow(ctx, tx, cfg.filesTable, ownerID, parentID, name, TypeFile, row.SizeBytes, &contentID, now)
			if ierr != nil {
				if isDuplicateKeyErr(ierr) {
					return nil, &Error{Code: CodeDuplicateName, ConflictName: name}
				}
				return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("restore: create file: %w", ierr)}
			}
			cid := contentID
			file := Node{ID: fileID, OwnerID: ownerID, Name: name, Type: TypeFile, ParentID: parentID, SizeBytes: row.SizeBytes, ContentID: &cid, ModifiedAt: now}
			resolvedPaths[key] = file
			pending = append(pending, file)
			consumed = append(consumed, row.ID)

			if i == 0 {
				if row.EntryType == TypeFolder {
					tops[plan.batchID] = topID
				} else {
					tops[plan.batchID] = fileID
				}
			}
		}
	}

	placeholders := make([]string, len(consumed))
	args := make([]any, len(consumed))
	for i, id := range consumed {
		placeholders[i] = "?"
		args[i] = id[:]
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s` WHERE id IN (%s)",
		cfg.trashTable, strings.Join(placeholders, ",")), args...); err != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("restore: clear trash rows: %w", err)}
	}

	if err := tx.Commit(); err != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("restore: commit: %w", err)}
	}

	for _, n := range pending {
		s.nodes[n.ID] = n
	}
	for _, id := range consumed {
		delete(s.trash, id)
	}

	result := make([]Node, len(plans))
	for i, plan := range plans {
		result[i] = s.nodes[tops[plan.batchID]]
	}
	return result, nil
}

// PurgeDeleted 实现 docs/slices/23-recycle-bin.md §4 POST /api/v1/files/trash/purge
// (第二版设计):物理删除 trashed_files 里 batch_id 属于 ids 的全部行,不可
// 撤销。天然幂等——不存在/不属于当前用户的 batch_id 静默跳过,不报错。
func (s *Service) PurgeDeleted(ctx context.Context, ownerID uuid.UUID, ids []uuid.UUID) *Error {
	if len(ids) == 0 {
		return invalidRequest("ids 不能为空")
	}
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	batchSet := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		batchSet[id] = struct{}{}
	}
	var doomed []uuid.UUID
	for _, r := range s.trash {
		if r.OwnerID != ownerID {
			continue
		}
		if _, match := batchSet[r.BatchID]; match {
			doomed = append(doomed, r.ID)
		}
	}
	if len(doomed) == 0 {
		return nil
	}

	placeholders := make([]string, len(doomed))
	args := make([]any, len(doomed))
	for i, id := range doomed {
		placeholders[i] = "?"
		args[i] = id[:]
	}
	query := fmt.Sprintf("DELETE FROM `%s` WHERE id IN (%s)", cfg.trashTable, strings.Join(placeholders, ","))
	if _, err := cfg.db.ExecContext(ctx, query, args...); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("purge: %w", err)}
	}
	for _, id := range doomed {
		delete(s.trash, id)
	}
	return nil
}

// EmptyTrash 实现 docs/slices/23-recycle-bin.md §4 POST /api/v1/files/trash/empty:
// 无条件物理删除该用户回收站里的全部行,回收站本来就是空的也一样成功。
func (s *Service) EmptyTrash(ctx context.Context, ownerID uuid.UUID) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE owner_id = ?", cfg.trashTable), ownerID[:]); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("empty trash: %w", err)}
	}
	for id, r := range s.trash {
		if r.OwnerID == ownerID {
			delete(s.trash, id)
		}
	}
	return nil
}

// TrashEntry 是回收站列表一行,按 batch_id 分组后的展示形态(docs/slices/
// 23-recycle-bin.md §4 第二版设计):entry_type=folder 的分组把组内全部文件
// 合并成一条,SizeBytes 是组内文件大小之和,ModifiedAt 取组内最大值。
type TrashEntry struct {
	ID         uuid.UUID
	Name       string
	Type       NodeType
	SizeBytes  int64
	ModifiedAt time.Time
	DeletedAt  time.Time
	ParentPath string
}

// ListTrashParams 复用 ListChildrenParams 同一套分页约定:PageSize <= 0
// 表示不分页,原样返回全部条目;> maxChildrenPageSize 静默截断。
type ListTrashParams struct {
	Page     int
	PageSize int
}

// ListTrash 实现 docs/slices/23-recycle-bin.md §4 GET /api/v1/files/trash
// (第二版设计):按 batch_id 把 trashed_files 分组,entry_type=folder 的组
// 合并成一条(名字/原路径取组内共同的 display_name/origin_parent_path,
// 大小是组内求和,修改时间取组内最大值),entry_type=file 的行各自单独一条。
// 按 deletedAt 倒序、同时间戳按 batch_id 倒序兜底——和"全部文件"列表
// "文件夹在前+名称升序"是两套不同的排序,回收站按"最近删的排前面"更贴近
// 用户想找回刚删掉的东西这个场景。
func (s *Service) ListTrash(_ context.Context, ownerID uuid.UUID, params ListTrashParams) (items []TrashEntry, total int, ferr *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	groups := make(map[uuid.UUID]*TrashEntry)
	for _, r := range s.trash {
		if r.OwnerID != ownerID {
			continue
		}
		g, ok := groups[r.BatchID]
		if !ok {
			g = &TrashEntry{
				ID:         r.BatchID,
				Name:       r.DisplayName,
				Type:       r.EntryType,
				ParentPath: r.OriginParentPath,
				DeletedAt:  r.DeletedAt,
			}
			groups[r.BatchID] = g
		}
		g.SizeBytes += r.SizeBytes
		if r.ModifiedAt.After(g.ModifiedAt) {
			g.ModifiedAt = r.ModifiedAt
		}
	}

	all := make([]TrashEntry, 0, len(groups))
	for _, g := range groups {
		all = append(all, *g)
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].DeletedAt.Equal(all[j].DeletedAt) {
			return all[i].DeletedAt.After(all[j].DeletedAt)
		}
		// UUID 不是有序类型,退化到按字符串形式比较——只是为了让时间戳相同时
		// 排序结果稳定、可复现,不再像自增 id 时代那样有"更晚创建"的语义。
		return all[i].ID.String() > all[j].ID.String()
	})

	total = len(all)
	if params.PageSize <= 0 {
		return all, total, nil
	}

	pageSize := params.PageSize
	if pageSize > maxChildrenPageSize {
		pageSize = maxChildrenPageSize
	}
	page := params.Page
	if page <= 0 {
		page = 1
	}

	start, end := pageBounds(total, page, pageSize)
	if start == total {
		return []TrashEntry{}, total, nil
	}
	return all[start:end], total, nil
}

// pageBounds 接收非负总数及正页码/页长，先判断末页再乘法，并用剩余数量限制加法。
func pageBounds(total, page, pageSize int) (start, end int) {
	if total == 0 || page-1 > (total-1)/pageSize {
		return total, total
	}
	start = (page - 1) * pageSize
	end = total
	if pageSize < total-start {
		end = start + pageSize
	}
	return
}
