// files 包实现 docs/slices/08-file-browser.md 第 3-5 节确认的文件管理交互,
// 数据形状按 docs/slices/10-zone-write.md §3 从"纯内存树"改为"节点表 +
// 内存镜像":每个文件夹/文件节点都持久化到 MySQL 的 files 表(parent_id 自
// 引用,0 是根目录哨兵值),内存 map 是它的运行时镜像——每次请求实际读取的
// 仍然是内存,增删改在同一次调用里写穿透到 DB,zonevaultd 启动时用 LoadAll
// 把 DB 内容原样搬回内存(节点 id 跨重启稳定,不再是进程内自增)。
//
// docs/slices/16-defer-file-commit.md 推翻了切片 10 的"先插 pending 节点、
// 后台 worker 异步标成 committed"设计:file 类型节点创建时 ContentID 必须
// 已知(即已经真正写进 zone 或命中跨用户去重),不存在中间态,也就没有
// Status 字段——缓存文件在写进 zone 之前根本不会出现在这张表里。
package files

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

// 下面这些是返回给 HTTP 层的错误码,对应 docs/slices/08-file-browser.md §4
// 定义的稳定 ASCII 值。
const (
	CodeInvalidRequest           = "INVALID_REQUEST"
	CodeNotFound                 = "NOT_FOUND"
	CodeParentNotFound           = "PARENT_NOT_FOUND"
	CodeDuplicateName            = "DUPLICATE_NAME"
	CodeCannotMoveIntoDescendant = "CANNOT_MOVE_INTO_DESCENDANT"
	// CodeInternal 是本包变成 DB 支撑的节点表之后才可能出现的失败——纯内存
	// 时代没有这个分支,现在数据库错误也要如实报给调用方(和 devices.CodeInternal
	// 同一个精神)。
	CodeInternal = "INTERNAL_ERROR"
)

// maxNameLength 是文件/文件夹名的长度上限(§3.3),按 rune 计数。
const maxNameLength = 255

const defaultFilesTable = "files"

// rootParentID 是 docs/slices/10-zone-write.md §3.2 确认的根目录哨兵值:
// files.id 从 1 自增,0 永远不是真实节点,用它代替 NULL 是为了让
// uq_files_owner_parent_name 唯一索引能拦住根目录下的重名(MySQL 的唯一索引
// 里 NULL 和 NULL 不相等,拦不住)。
const rootParentID uint64 = 0

// mysqlErrDuplicateEntry 和 internal/devices 同一个数值:MySQL 唯一键冲突。
const mysqlErrDuplicateEntry = 1062

// identifierPattern 和 internal/devices/internal/auth 是同一个思路:防住
// 拼接进 SQL 文本的表名,只有测试 fixture 会覆盖默认值。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// NodeType 区分文件夹和文件。
type NodeType string

const (
	TypeFolder NodeType = "folder"
	TypeFile   NodeType = "file"
)

// Node 是节点树里的一行(docs/slices/10-zone-write.md §3.2)。ParentID 为 nil
// 表示直属根目录;根目录本身不作为一个 Node 存在或返回(§3.4)。ContentID
// 只有 Type == TypeFile 时才有意义,文件夹节点上是 nil。DeletedAt 非 nil 表示
// 这一行在回收站里(docs/slices/23-recycle-bin.md §3):软删除只打时间戳,
// 不物理移除行,也不改变 ParentID——回收站列表按"自身已删除,且不是父节点
// 那次级联删除顺带带进回收站的"筛出顶层项(见 isTopOfTrash),子孙保持原有
// 的父子关系不变。
type Node struct {
	ID         uint64
	OwnerID    uint64
	Name       string
	Type       NodeType
	ParentID   *uint64
	SizeBytes  int64
	ContentID  *uint64
	ModifiedAt time.Time
	DeletedAt  *time.Time
}

// Error 是本包所有方法在非成功情况下返回的错误。
type Error struct {
	Code string
	Err  error
	// ConflictName 只在 BatchMove 产生 CodeDuplicateName 时填充,携带具体冲突
	// 的文件/文件夹名,供 HTTP 层拼出"目标位置已存在同名文件或文件夹（<name>）"
	// 这类更精确的错误文案(docs/slices/22-batch-file-operations.md §4.1)。
	// 单条目 Move 不使用这个字段,继续走 mapFilesError 的通用文案,不改变
	// 既有行为/既有测试预期。
	ConflictName string
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("files: %s: %v", e.Code, e.Err)
	}
	return "files: " + e.Code
}

func (e *Error) Unwrap() error { return e.Err }

func invalidRequest(msg string) *Error { return &Error{Code: CodeInvalidRequest, Err: fmt.Errorf("%s", msg)} }

// Service 持有节点表的内存镜像。DB 必须显式设置才能创建/改名/移动/删除
// (LoadAll/Get/ListChildren 等纯读操作可以在 DB 未设置时工作在已经加载好的
// 内存态上,但生产环境 DB 始终有值)。FilesTable/Now 未设置时取默认值,和
// devices.Service/uploadcache.Service 同一个注入风格,测试用 zvtest_ 前缀表。
type Service struct {
	DB *sql.DB

	// FilesTable 默认是 "files"。测试指向 zvtest_<pid>_<n>_ 前缀表。
	FilesTable string

	// Now 默认是 time.Now。
	Now func() time.Time

	mu    sync.Mutex
	nodes map[uint64]Node
}

type resolved struct {
	db         *sql.DB
	filesTable string
	now        func() time.Time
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
	now := s.Now
	if now == nil {
		now = time.Now
	}
	return &resolved{db: s.DB, filesTable: table, now: now}, nil
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) ensureInit() {
	if s.nodes == nil {
		s.nodes = make(map[uint64]Node)
	}
}

func isDuplicateKeyErr(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == mysqlErrDuplicateEntry
}

func parentIDValue(parentID *uint64) uint64 {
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

// findOwned 返回属于 ownerID 的节点,不区分存活/回收站状态;不存在或属主不
// 匹配都算"找不到"——本包对外从不区分这两种情况,防止把"存在但是别人的"这件
// 事泄露给调用方。回收站相关方法(Restore/PurgeDeleted/ListTrash)需要看到
// 已删除节点,直接用这个;其余正常浏览路径一律用下面的 findLiveOwned。
func (s *Service) findOwned(ownerID, id uint64) (Node, bool) {
	n, ok := s.nodes[id]
	if !ok || n.OwnerID != ownerID {
		return Node{}, false
	}
	return n, true
}

// findLiveOwned 在 findOwned 基础上再排除已进回收站的节点(docs/slices/
// 23-recycle-bin.md §3):正常浏览、创建、改名、移动、下载都只能看到存活
// 节点,回收站里的东西对这些路径必须表现得像"不存在"。
func (s *Service) findLiveOwned(ownerID, id uint64) (Node, bool) {
	n, ok := s.findOwned(ownerID, id)
	if !ok || n.DeletedAt != nil {
		return Node{}, false
	}
	return n, true
}

// isTopOfTrash 判断 n 是否是回收站里的"顶层项":自身已删除,且不是父节点
// 那一次级联删除顺带带进回收站的——父节点不存在、父节点当前存活,或者 n
// 比父节点更早被删除(说明 n 是在父目录被删除之前就已经独立进了回收站),
// 都算顶层项。n 和父节点的 DeletedAt 相等,说明两者是同一次级联删除的
// 产物,n 不单独列出,折叠在父节点这个顶层项下面。子孙保持原有父子关系,
// 只有顶层项在回收站列表里单独出现(docs/slices/23-recycle-bin.md §3)。
func (s *Service) isTopOfTrash(n Node) bool {
	if n.DeletedAt == nil {
		return false
	}
	if n.ParentID == nil {
		return true
	}
	parent, ok := s.nodes[*n.ParentID]
	return !ok || parent.DeletedAt == nil || n.DeletedAt.Before(*parent.DeletedAt)
}

// resolveParentPath 拼出 n 当前父目录的虚拟路径(和 TargetAvailable 同一套
// "/段/段" 记法),供回收站列表展示"原路径"。走的是父节点当前的名字/位置,
// 父目录后续被改名/挪动,这里看到的就是它现在的路径,不是删除那一刻的快照
// ——和本包"不存路径字符串、纯 id 驱动"的一贯做法一致。根目录返回 "/"。
func (s *Service) resolveParentPath(n Node) string {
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

func sameParent(a, b *uint64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// childrenOf 返回 parentID 下全部结构性子节点,不区分存活/回收站状态——
// collectSubtree 靠它做级联(软删除/还原/彻底删除都要沿着完整的父子结构走,
// 不能中途因为某个节点已经在回收站里就断链)。正常浏览用下面的
// liveChildrenOf。
func (s *Service) childrenOf(ownerID uint64, parentID *uint64) []Node {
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

// liveChildrenOf 在 childrenOf 基础上排除已进回收站的节点,是 ListChildren
// 实际使用的版本——回收站里的东西不该出现在正常目录浏览里。
func (s *Service) liveChildrenOf(ownerID uint64, parentID *uint64) []Node {
	all := s.childrenOf(ownerID, parentID)
	items := all[:0:0]
	for _, n := range all {
		if n.DeletedAt == nil {
			items = append(items, n)
		}
	}
	return items
}

// nameTaken 只考虑存活节点是否冲突(docs/slices/23-recycle-bin.md §5):
// 回收站里的同名历史版本不占用这个位置,这也是 uq_files_owner_parent_active_name
// 唯一键在 DB 层要表达的同一个语义。
func (s *Service) nameTaken(ownerID uint64, parentID *uint64, name string, excludeID uint64) bool {
	for _, n := range s.nodes {
		if n.ID == excludeID {
			continue
		}
		if n.DeletedAt != nil {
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
func (s *Service) isSelfOrDescendant(ownerID, id, candidateID uint64) bool {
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
func (s *Service) collectSubtree(ownerID, id uint64) []uint64 {
	ids := []uint64{id}
	children := s.childrenOf(ownerID, &id)
	for _, c := range children {
		ids = append(ids, s.collectSubtree(ownerID, c.ID)...)
	}
	return ids
}

// collectRestoreSubtree 和 collectSubtree 类似地沿父子结构往下走,但只收
// DeletedAt 等于 batchTime 的子孙——即和顶层项同一次级联删除产生的部分。
// 子孙如果比 batchTime 更早被删除,说明它是自己独立进的回收站(见
// isTopOfTrash),连同它自己的整棵子树都要留在回收站里,不能因为还原了
// 这个顶层项就被一起救回来。
func (s *Service) collectRestoreSubtree(ownerID, id uint64, batchTime time.Time) []uint64 {
	ids := []uint64{id}
	children := s.childrenOf(ownerID, &id)
	for _, c := range children {
		if c.DeletedAt == nil || !c.DeletedAt.Equal(batchTime) {
			continue
		}
		ids = append(ids, s.collectRestoreSubtree(ownerID, c.ID, batchTime)...)
	}
	return ids
}

// LoadAll 从 files 表整体重建内存镜像,zonevaultd 启动时调用一次(在开始
// 监听 HTTP 之前),之后不再重复运行——运行期间的每一次增删改都已经在写
// 穿透时同步内存,不需要重新加载。
func (s *Service) LoadAll(ctx context.Context) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id, owner_id, parent_id, name, type, size_bytes, content_id, modified_at, deleted_at FROM `%s`",
		cfg.filesTable))
	if err != nil {
		return fmt.Errorf("files: load all: %w", err)
	}
	defer rows.Close()

	nodes := make(map[uint64]Node)
	for rows.Next() {
		var (
			id, ownerID, parentID uint64
			name, typ             string
			sizeBytes             int64
			contentID             sql.NullInt64
			modifiedAt            time.Time
			deletedAt             sql.NullTime
		)
		if err := rows.Scan(&id, &ownerID, &parentID, &name, &typ, &sizeBytes, &contentID, &modifiedAt, &deletedAt); err != nil {
			return fmt.Errorf("files: scan row: %w", err)
		}
		n := Node{ID: id, OwnerID: ownerID, Name: name, Type: NodeType(typ), SizeBytes: sizeBytes, ModifiedAt: modifiedAt}
		if parentID != rootParentID {
			pid := parentID
			n.ParentID = &pid
		}
		if contentID.Valid {
			cid := uint64(contentID.Int64)
			n.ContentID = &cid
		}
		if deletedAt.Valid {
			t := deletedAt.Time
			n.DeletedAt = &t
		}
		nodes[id] = n
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("files: iterate rows: %w", err)
	}

	s.mu.Lock()
	s.nodes = nodes
	s.mu.Unlock()
	return nil
}

func (cfg *resolved) insertNode(ctx context.Context, ownerID uint64, parentID *uint64, name string, typ NodeType, sizeBytes int64, contentID *uint64, when time.Time) (uint64, error) {
	var contentVal sql.NullInt64
	if contentID != nil {
		contentVal = sql.NullInt64{Int64: int64(*contentID), Valid: true}
	}
	res, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (owner_id, parent_id, name, type, size_bytes, content_id, created_at, modified_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?)", cfg.filesTable),
		ownerID, parentIDValue(parentID), name, string(typ), sizeBytes, contentVal, when, when)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return uint64(id), nil
}

// FileStats 是 Stats() 的聚合结果,只统计 Type == TypeFile 的节点(文件夹恒
// 是 0 字节,对存储没有意义)。docs/slices/16-defer-file-commit.md:文件节点
// 不再有 pending 中间态,不再区分 Committed/Pending,只有一个 Total。
type FileStats struct {
	Total        int
	LogicalBytes uint64
}

// Stats 遍历内存节点树按 Type 计数,供后台看板(docs/slices/
// 11-admin-dashboard.md)聚合展示。不产生任何 SQL——files 表的内存镜像本就是
// 唯一真相来源(见 docs/SCHEMA.md §3.6),和 LoadAll 之后所有读操作同一个
// 数据源。只统计存活文件——回收站里的文件已经不算"当前存储用量",它们的
// 占用单独由 TrashStats 展示(docs/slices/23-recycle-bin.md §5)。
func (s *Service) Stats(_ context.Context) FileStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	var st FileStats
	for _, n := range s.nodes {
		if n.Type != TypeFile || n.DeletedAt != nil {
			continue
		}
		st.Total++
		st.LogicalBytes += uint64(n.SizeBytes)
	}
	return st
}

// TrashStats 是回收站占用统计(docs/slices/23-recycle-bin.md §4 admin
// overview 的 trash 字段),供后台看板展示。Total 同时计入文件夹和文件——
// 站在用户视角"回收站里有几项"不必区分类型;LogicalBytes 只有文件类型节点
// 贡献非零值(文件夹恒为 0,见 FileStats 同款约定),直接对全部已删除节点
// 求和即可,不需要按 Type 过滤。
func (s *Service) TrashStats(_ context.Context) FileStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	var st FileStats
	for _, n := range s.nodes {
		if n.DeletedAt == nil {
			continue
		}
		st.Total++
		st.LogicalBytes += uint64(n.SizeBytes)
	}
	return st
}

// ContentIDsInUse 返回当前文件树里被至少一个节点引用的 content_id 集合,供
// internal/zonewrite 的浅/深 GC 做引用计数——"这份内容还有没有活文件指着"。
// 和 Stats 同一个道理:内存镜像本就是文件树的唯一真相来源,GC 不需要(也不该)
// 自己去 JOIN files 表,那会让 files 表的列名变成两个包共同的秘密。
//
// 返回的是一份快照拷贝,调用方可以在不持有本包锁的情况下慢慢用。GC 与写入
// 消费共用 zonewrite 那把全局锁,拿到快照之后不会有新内容被去重命中,
// 所以快照过期不会导致误删存活内容。
func (s *Service) ContentIDsInUse() map[uint64]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	inUse := make(map[uint64]struct{})
	for _, n := range s.nodes {
		if n.ContentID != nil {
			inUse[*n.ContentID] = struct{}{}
		}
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
}

// ListChildren 实现 §4.1 GET /api/v1/files。parentID 为 nil 时列出根目录,
// folder 返回值随之为 nil。total 是该目录下条目总数,不分页时等于
// len(items)。
func (s *Service) ListChildren(_ context.Context, ownerID uint64, parentID *uint64, params ListChildrenParams) (folder *Node, items []Node, total int, ferr *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if parentID != nil {
		n, ok := s.findLiveOwned(ownerID, *parentID)
		if !ok || n.Type != TypeFolder {
			return nil, nil, 0, &Error{Code: CodeNotFound}
		}
		folder = &n
	}

	all := s.liveChildrenOf(ownerID, parentID)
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

	start := (page - 1) * pageSize
	if start >= total {
		return folder, []Node{}, total, nil
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return folder, all[start:end], total, nil
}

// CreateFolder 实现 §4.2 POST /api/v1/files/folders。
func (s *Service) CreateFolder(ctx context.Context, ownerID uint64, parentID *uint64, name string) (Node, *Error) {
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
		parent, ok := s.findLiveOwned(ownerID, *parentID)
		if !ok || parent.Type != TypeFolder {
			return Node{}, &Error{Code: CodeParentNotFound}
		}
	}
	if s.nameTaken(ownerID, parentID, cleanName, 0) {
		return Node{}, &Error{Code: CodeDuplicateName}
	}

	now := s.now()
	id, err := cfg.insertNode(ctx, ownerID, parentID, cleanName, TypeFolder, 0, nil, now)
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
func (s *Service) CreateFile(ctx context.Context, ownerID uint64, parentID *uint64, name string, sizeBytes int64, contentID uint64) (Node, *Error) {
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
		parent, ok := s.findLiveOwned(ownerID, *parentID)
		if !ok || parent.Type != TypeFolder {
			return Node{}, &Error{Code: CodeParentNotFound}
		}
	}
	if s.nameTaken(ownerID, parentID, cleanName, 0) {
		return Node{}, &Error{Code: CodeDuplicateName}
	}

	now := s.now()
	id, err := cfg.insertNode(ctx, ownerID, parentID, cleanName, TypeFile, sizeBytes, &contentID, now)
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

// TargetAvailable 供 HTTP 上传接口在真正落地之前做前置校验(docs/slices/
// 16-defer-file-commit.md §3.2):校验 name 合法、parentID 存在且属于
// ownerID、目标目录下没有同名节点,通过后返回可以直接写入
// upload_tasks.path 的目标虚拟路径,形如 "/文档/收据/9月.pdf"。这只是"挡住
// 绝大多数冲突"的前置检查——worker 真正调用 CreateFile 时还会再做一次同样
// 的校验,那里才是排队期间竞态的最终兜底。
func (s *Service) TargetAvailable(_ context.Context, ownerID uint64, parentID *uint64, name string) (path string, ferr *Error) {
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
		n, ok := s.findLiveOwned(ownerID, *cur)
		if !ok || n.Type != TypeFolder {
			return "", &Error{Code: CodeParentNotFound}
		}
		segments = append(segments, n.Name)
		cur = n.ParentID
	}
	if s.nameTaken(ownerID, parentID, cleanName, 0) {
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
func (s *Service) ResolvePath(_ context.Context, ownerID uint64, path string) (parentID *uint64, name string, ferr *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segments) == 0 || segments[len(segments)-1] == "" {
		return nil, "", &Error{Code: CodeInvalidRequest}
	}

	var cur *uint64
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

func (s *Service) findFolderByName(ownerID uint64, parentID *uint64, name string) (Node, bool) {
	for _, n := range s.nodes {
		if n.DeletedAt != nil {
			continue
		}
		if n.OwnerID == ownerID && n.Type == TypeFolder && sameParent(n.ParentID, parentID) && n.Name == name {
			return n, true
		}
	}
	return Node{}, false
}

// Get 实现 §4.4 下载的定位部分:只有存活的 file 节点可以下载(§3.6)——已经
// 进回收站的文件下载不了,和"看不见"是一回事。
func (s *Service) Get(_ context.Context, ownerID, id uint64) (Node, *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	n, ok := s.findLiveOwned(ownerID, id)
	if !ok || n.Type != TypeFile {
		return Node{}, &Error{Code: CodeNotFound}
	}
	return n, nil
}

// Move 实现 §4.5 POST /api/v1/files/{id}/move,同时覆盖改名和换目录。
func (s *Service) Move(ctx context.Context, ownerID, id uint64, newName string, newParentID *uint64) (Node, *Error) {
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

	node, ok := s.findLiveOwned(ownerID, id)
	if !ok {
		return Node{}, &Error{Code: CodeNotFound}
	}
	if newParentID != nil {
		parent, ok := s.findLiveOwned(ownerID, *newParentID)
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
	// no-op 改名(名字、父目录、modified_at 都没变时)会让 MySQL 按"值没变"
	// 报 0 行受影响,不代表这一行不存在(TestMoveAllowsNoOpRename 覆盖了
	// 这个场景)。
	now := s.now()
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET parent_id = ?, name = ?, modified_at = ? WHERE id = ?", cfg.filesTable),
		parentIDValue(newParentID), cleanName, now, id); err != nil {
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

// softDeleteIDs 把 ids 里当前存活的节点整体打上 deleted_at(docs/slices/
// 23-recycle-bin.md §5)。WHERE ... AND deleted_at IS NULL 保证已经在回收站
// 里的节点保留自己原来的时间戳,不会被这次操作"续杯"——它们已经不是这次
// 删除动作的一部分,只是结构上仍然挂在这棵子树下面。调用方已持锁,ids 为
// 空时是 no-op。
func (s *Service) softDeleteIDs(ctx context.Context, cfg *resolved, ids []uint64) *Error {
	if len(ids) == 0 {
		return nil
	}
	now := s.now()
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+2)
	args = append(args, now, now)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	query := fmt.Sprintf("UPDATE `%s` SET deleted_at = ?, modified_at = ? WHERE id IN (%s) AND deleted_at IS NULL",
		cfg.filesTable, strings.Join(placeholders, ","))
	if _, err := cfg.db.ExecContext(ctx, query, args...); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("soft delete: %w", err)}
	}
	for _, id := range ids {
		n := s.nodes[id]
		if n.DeletedAt != nil {
			continue
		}
		t := now
		n.DeletedAt = &t
		n.ModifiedAt = now
		s.nodes[id] = n
	}
	return nil
}

// Delete 实现 §4.6 DELETE /api/v1/files/{id}(docs/slices/23-recycle-bin.md
// §4):不再物理删除,改成把子树整体软删除,移入回收站。
func (s *Service) Delete(ctx context.Context, ownerID, id uint64) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if _, ok := s.findLiveOwned(ownerID, id); !ok {
		return &Error{Code: CodeNotFound}
	}
	doomed := s.collectSubtree(ownerID, id)
	return s.softDeleteIDs(ctx, cfg, doomed)
}

// BatchMove 实现 docs/slices/22-batch-file-operations.md §4.1
// POST /api/v1/files/batch/move:把 ids 里的每一项移动到同一个目标目录下,
// 不改名。全部合法才生效——任一 id 不存在/不属于当前用户/会形成自我嵌套/
// 与目标目录下现有项重名,整批都不生效,不做部分成功。和单条目 Move 不同,
// 批量移动本身不支持改名,重名只能算失败,不会静默让调用方二选一。
func (s *Service) BatchMove(ctx context.Context, ownerID uint64, ids []uint64, parentID *uint64) ([]Node, *Error) {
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
		parent, ok := s.findLiveOwned(ownerID, *parentID)
		if !ok || parent.Type != TypeFolder {
			return nil, &Error{Code: CodeNotFound}
		}
	}

	targets := make([]Node, 0, len(ids))
	seen := make(map[uint64]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		node, ok := s.findLiveOwned(ownerID, id)
		if !ok {
			return nil, &Error{Code: CodeNotFound}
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
	args = append(args, parentIDValue(parentID), now)
	for i, n := range targets {
		placeholders[i] = "?"
		args = append(args, n.ID)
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

// BatchDelete 实现 §4.2 POST /api/v1/files/batch/delete(docs/slices/
// 23-recycle-bin.md §4):软删除 ids 里的每一项,移入回收站。批量删除天然
// 幂等——ids 中已被同批次其它项(作为其祖先文件夹)级联覆盖的 id、以及不
// 存在/不属于当前用户/已经在回收站里的 id,都视为已完成,不报错,不影响
// 其余项继续处理。
func (s *Service) BatchDelete(ctx context.Context, ownerID uint64, ids []uint64) *Error {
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

	doomedSet := make(map[uint64]struct{})
	var doomed []uint64
	for _, id := range ids {
		if _, ok := s.findLiveOwned(ownerID, id); !ok {
			continue
		}
		for _, sub := range s.collectSubtree(ownerID, id) {
			if _, exists := doomedSet[sub]; !exists {
				doomedSet[sub] = struct{}{}
				doomed = append(doomed, sub)
			}
		}
	}
	return s.softDeleteIDs(ctx, cfg, doomed)
}

// Restore 实现 docs/slices/23-recycle-bin.md §4 POST /api/v1/files/trash/restore:
// 把 ids 里的每一项从回收站还原回原来的位置(parent_id 本来就没变过,只是
// 清掉 deleted_at)。全部合法才生效——任一 id 不存在/不属于当前用户/不在
// 回收站里/不是回收站顶层项(见 isTopOfTrash),或者原位置已经被别的存活项
// 占用同名,整批都不生效,不做部分成功(和 BatchMove 同一个理由:还原可能
// 撞上这段时间新建的同名文件)。回收站顶层项下面的子孙结构上必然也都是
// 已删除状态(一个已删除文件夹不可能凭空长出存活子节点),但子孙里可能混着
// 比顶层项自己更早独立进回收站的节点(它们自己就是顶层项,只是被顶层项这次
// 的还原操作路过)——这部分要靠 collectRestoreSubtree 按 DeletedAt 是否等于
// 顶层项自己的 DeletedAt 过滤掉,不能不加区分地清空整棵子树的 deleted_at,
// 否则会把用户很久之前单独删除的文件/文件夹跟着救回来。
func (s *Service) Restore(ctx context.Context, ownerID uint64, ids []uint64) ([]Node, *Error) {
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

	targets := make([]Node, 0, len(ids))
	seen := make(map[uint64]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		node, ok := s.findOwned(ownerID, id)
		if !ok || !s.isTopOfTrash(node) {
			return nil, &Error{Code: CodeNotFound}
		}
		if s.nameTaken(ownerID, node.ParentID, node.Name, id) {
			return nil, &Error{Code: CodeDuplicateName, ConflictName: node.Name}
		}
		targets = append(targets, node)
	}

	restoreSet := make(map[uint64]struct{})
	var restoreIDs []uint64
	for _, t := range targets {
		for _, sub := range s.collectRestoreSubtree(ownerID, t.ID, *t.DeletedAt) {
			if _, exists := restoreSet[sub]; !exists {
				restoreSet[sub] = struct{}{}
				restoreIDs = append(restoreIDs, sub)
			}
		}
	}

	now := s.now()
	placeholders := make([]string, len(restoreIDs))
	args := make([]any, 0, len(restoreIDs)+1)
	args = append(args, now)
	for i, id := range restoreIDs {
		placeholders[i] = "?"
		args = append(args, id)
	}
	query := fmt.Sprintf("UPDATE `%s` SET deleted_at = NULL, modified_at = ? WHERE id IN (%s)",
		cfg.filesTable, strings.Join(placeholders, ","))
	if _, err := cfg.db.ExecContext(ctx, query, args...); err != nil {
		if isDuplicateKeyErr(err) {
			return nil, &Error{Code: CodeDuplicateName}
		}
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("restore: %w", err)}
	}

	for _, id := range restoreIDs {
		n := s.nodes[id]
		n.DeletedAt = nil
		n.ModifiedAt = now
		s.nodes[id] = n
	}

	result := make([]Node, len(targets))
	for i, t := range targets {
		result[i] = s.nodes[t.ID]
	}
	return result, nil
}

// PurgeDeleted 实现 docs/slices/23-recycle-bin.md §4 POST /api/v1/files/trash/purge:
// 彻底物理删除 ids 里的每一项(连同它的整棵子树)。语义类比 BatchDelete——
// 幂等,不存在/不属于当前用户/当前不在回收站里的 id 静默跳过,不报错。和
// Restore 不同,彻底删除不要求"顶层项":可以单独彻底删除回收站里嵌套的某个
// 子孙,不影响它仍在回收站里的祖先。不联动 zone_contents/GC——content_id
// 引用消失之后由既有的浅/深 GC 流程(docs/slices/13、17、18)按既定节奏回收,
// 和现有 Delete/BatchDelete 的既定行为一致。
func (s *Service) PurgeDeleted(ctx context.Context, ownerID uint64, ids []uint64) *Error {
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

	doomedSet := make(map[uint64]struct{})
	var doomed []uint64
	for _, id := range ids {
		node, ok := s.findOwned(ownerID, id)
		if !ok || node.DeletedAt == nil {
			continue
		}
		for _, sub := range s.collectSubtree(ownerID, id) {
			if _, exists := doomedSet[sub]; !exists {
				doomedSet[sub] = struct{}{}
				doomed = append(doomed, sub)
			}
		}
	}
	if len(doomed) == 0 {
		return nil
	}

	placeholders := make([]string, len(doomed))
	args := make([]any, len(doomed))
	for i, id := range doomed {
		placeholders[i] = "?"
		args[i] = id
	}
	query := fmt.Sprintf("DELETE FROM `%s` WHERE id IN (%s)", cfg.filesTable, strings.Join(placeholders, ","))
	if _, err := cfg.db.ExecContext(ctx, query, args...); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("purge: %w", err)}
	}
	for _, id := range doomed {
		delete(s.nodes, id)
	}
	return nil
}

// EmptyTrash 实现 docs/slices/23-recycle-bin.md §4 POST /api/v1/files/trash/empty:
// 无条件物理删除该用户回收站里的全部行,回收站本来就是空的也一样成功。
func (s *Service) EmptyTrash(ctx context.Context, ownerID uint64) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE owner_id = ? AND deleted_at IS NOT NULL", cfg.filesTable),
		ownerID); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("empty trash: %w", err)}
	}
	for id, n := range s.nodes {
		if n.OwnerID == ownerID && n.DeletedAt != nil {
			delete(s.nodes, id)
		}
	}
	return nil
}

// TrashEntry 是回收站列表一行,在 Node 基础上附加当前"原路径"展示字段
// (docs/slices/23-recycle-bin.md §4)。
type TrashEntry struct {
	Node
	ParentPath string
}

// ListTrashParams 复用 ListChildrenParams 同一套分页约定:PageSize <= 0
// 表示不分页,原样返回全部顶层回收项;> maxChildrenPageSize 静默截断。
type ListTrashParams struct {
	Page     int
	PageSize int
}

// ListTrash 实现 docs/slices/23-recycle-bin.md §4 GET /api/v1/files/trash:
// 只列出回收站"顶层项"(isTopOfTrash),按 deletedAt 倒序、同时间戳按 id 倒序
// 兜底——和"全部文件"列表"文件夹在前+名称升序"是两套不同的排序,回收站按
// "最近删的排前面"更贴近用户想找回刚删掉的东西这个场景。
func (s *Service) ListTrash(_ context.Context, ownerID uint64, params ListTrashParams) (items []TrashEntry, total int, ferr *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	var all []TrashEntry
	for _, n := range s.nodes {
		if n.OwnerID != ownerID || !s.isTopOfTrash(n) {
			continue
		}
		all = append(all, TrashEntry{Node: n, ParentPath: s.resolveParentPath(n)})
	}
	sort.Slice(all, func(i, j int) bool {
		di, dj := all[i].DeletedAt, all[j].DeletedAt
		if !di.Equal(*dj) {
			return di.After(*dj)
		}
		return all[i].ID > all[j].ID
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

	start := (page - 1) * pageSize
	if start >= total {
		return []TrashEntry{}, total, nil
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return all[start:end], total, nil
}
