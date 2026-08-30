// files 包实现 docs/slices/08-file-browser.md 第 3-5 节确认的文件管理交互,
// 数据形状按 docs/slices/10-zone-write.md §3 从"纯内存树"改为"节点表 +
// 内存镜像":每个文件夹/文件节点都持久化到 MySQL 的 files 表(parent_id 自
// 引用,0 是根目录哨兵值),内存 map 是它的运行时镜像——每次请求实际读取的
// 仍然是内存,增删改在同一次调用里写穿透到 DB,zonevaultd 启动时用 LoadAll
// 把 DB 内容原样搬回内存(节点 id 跨重启稳定,不再是进程内自增)。
//
// file 类型节点新增 Status(pending/committed)/ContentID 两个字段:上传
// 请求同步插入一行 pending 节点,真正把字节写进 zone、决定 ContentID 的是
// 后台 worker(internal/zonewrite),通过 MarkCommitted/Discard 两个方法回写。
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

// NodeStatus 只对 Type == TypeFile 的节点有意义。
type NodeStatus string

const (
	StatusPending   NodeStatus = "pending"
	StatusCommitted NodeStatus = "committed"
)

// Node 是节点树里的一行(docs/slices/10-zone-write.md §3.2)。ParentID 为 nil
// 表示直属根目录;根目录本身不作为一个 Node 存在或返回(§3.4)。Status/ContentID
// 只有 Type == TypeFile 时才有意义,文件夹节点上是零值。
type Node struct {
	ID         uint64
	OwnerID    uint64
	Name       string
	Type       NodeType
	ParentID   *uint64
	SizeBytes  int64
	Status     NodeStatus
	ContentID  *uint64
	ModifiedAt time.Time
}

// Error 是本包所有方法在非成功情况下返回的错误。
type Error struct {
	Code string
	Err  error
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

// findOwned 返回属于 ownerID 的节点;不存在或属主不匹配都算"找不到"——本包
// 对外从不区分这两种情况,防止把"存在但是别人的"这件事泄露给调用方。
func (s *Service) findOwned(ownerID, id uint64) (Node, bool) {
	n, ok := s.nodes[id]
	if !ok || n.OwnerID != ownerID {
		return Node{}, false
	}
	return n, true
}

func sameParent(a, b *uint64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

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

func (s *Service) nameTaken(ownerID uint64, parentID *uint64, name string, excludeID uint64) bool {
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

// LoadAll 从 files 表整体重建内存镜像,zonevaultd 启动时调用一次(在开始
// 监听 HTTP 之前),之后不再重复运行——运行期间的每一次增删改都已经在写
// 穿透时同步内存,不需要重新加载。
func (s *Service) LoadAll(ctx context.Context) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id, owner_id, parent_id, name, type, size_bytes, status, content_id, modified_at FROM `%s`",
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
			status                sql.NullString
			contentID              sql.NullInt64
			modifiedAt             time.Time
		)
		if err := rows.Scan(&id, &ownerID, &parentID, &name, &typ, &sizeBytes, &status, &contentID, &modifiedAt); err != nil {
			return fmt.Errorf("files: scan row: %w", err)
		}
		n := Node{ID: id, OwnerID: ownerID, Name: name, Type: NodeType(typ), SizeBytes: sizeBytes, ModifiedAt: modifiedAt}
		if parentID != rootParentID {
			pid := parentID
			n.ParentID = &pid
		}
		if status.Valid {
			n.Status = NodeStatus(status.String)
		}
		if contentID.Valid {
			cid := uint64(contentID.Int64)
			n.ContentID = &cid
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

func (cfg *resolved) insertNode(ctx context.Context, ownerID uint64, parentID *uint64, name string, typ NodeType, sizeBytes int64, status *NodeStatus, when time.Time) (uint64, error) {
	var statusVal sql.NullString
	if status != nil {
		statusVal = sql.NullString{String: string(*status), Valid: true}
	}
	res, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (owner_id, parent_id, name, type, size_bytes, status, content_id, created_at, modified_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, NULL, ?, ?)", cfg.filesTable),
		ownerID, parentIDValue(parentID), name, string(typ), sizeBytes, statusVal, when, when)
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
// 是 0 字节,对存储没有意义)。
type FileStats struct {
	Total        int
	Committed    int
	Pending      int
	LogicalBytes uint64
}

// Stats 遍历内存节点树按 Type/Status 计数,供后台看板(docs/slices/
// 11-admin-dashboard.md)聚合展示。不产生任何 SQL——files 表的内存镜像本就是
// 唯一真相来源(见 docs/SCHEMA.md §3.6),和 LoadAll 之后所有读操作同一个
// 数据源。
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
		switch n.Status {
		case StatusCommitted:
			st.Committed++
			st.LogicalBytes += uint64(n.SizeBytes)
		case StatusPending:
			st.Pending++
		}
	}
	return st
}

// ListChildren 实现 §4.1 GET /api/v1/files。parentID 为 nil 时列出根目录,
// folder 返回值随之为 nil。
func (s *Service) ListChildren(_ context.Context, ownerID uint64, parentID *uint64) (folder *Node, items []Node, ferr *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if parentID != nil {
		n, ok := s.findOwned(ownerID, *parentID)
		if !ok || n.Type != TypeFolder {
			return nil, nil, &Error{Code: CodeNotFound}
		}
		folder = &n
	}
	return folder, s.childrenOf(ownerID, parentID), nil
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
		parent, ok := s.findOwned(ownerID, *parentID)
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
// 的落地部分。docs/slices/10-zone-write.md §3.5:节点一律以 status=pending
// 创建,是否真的写进 zone 由后台 worker 决定,通过 MarkCommitted/Discard 回写。
func (s *Service) CreateFile(ctx context.Context, ownerID uint64, parentID *uint64, name string, sizeBytes int64) (Node, *Error) {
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
	if s.nameTaken(ownerID, parentID, cleanName, 0) {
		return Node{}, &Error{Code: CodeDuplicateName}
	}

	now := s.now()
	pending := StatusPending
	id, err := cfg.insertNode(ctx, ownerID, parentID, cleanName, TypeFile, sizeBytes, &pending, now)
	if err != nil {
		if isDuplicateKeyErr(err) {
			return Node{}, &Error{Code: CodeDuplicateName}
		}
		return Node{}, &Error{Code: CodeInternal, Err: fmt.Errorf("insert file: %w", err)}
	}

	node := Node{
		ID: id, OwnerID: ownerID, Name: cleanName, Type: TypeFile, ParentID: parentID,
		SizeBytes: sizeBytes, Status: StatusPending, ModifiedAt: now,
	}
	s.nodes[id] = node
	return node, nil
}

// MarkCommitted 把一个 pending 文件节点转成 committed 并记下它的
// zone_contents 行 id,供 internal/zonewrite 的消费流程调用(docs/slices/
// 10-zone-write.md §3.5)。id 找不到时返回 CodeNotFound——调用方应当把它
// 当作"这个 pending 文件在处理过程中被用户删除了"这个良性场景,不是错误
// (worker 侧继续清理 upload_tasks 那一行即可,不需要回滚已经写好的 zone
// 内容)。
func (s *Service) MarkCommitted(ctx context.Context, id, contentID uint64) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	n, ok := s.nodes[id]
	if !ok || n.Type != TypeFile {
		return &Error{Code: CodeNotFound}
	}

	// 不检查 RowsAffected:上面的 s.nodes[id] 查找已经在同一把锁内确认过这一行
	// 存在(本包是这张表唯一的写者,内存态和 DB 之间不会在锁内出现别的写入),
	// MySQL 默认按"值有没有真的变化"而不是"匹配到几行"计数受影响行数——如果
	// 恰好 status/content_id 和已有值相同,RowsAffected 会是 0,不代表没找到。
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET status = ?, content_id = ? WHERE id = ?", cfg.filesTable),
		string(StatusCommitted), contentID, id); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("mark committed: %w", err)}
	}

	n.Status = StatusCommitted
	cid := contentID
	n.ContentID = &cid
	s.nodes[id] = n
	return nil
}

// Discard 删除一个还没处理完就失败/被抢先删除的 pending 文件节点
// (docs/slices/10-zone-write.md §3.5:静默丢弃路径)。id 已经不存在时静默
// 返回 nil——调用方(worker 失败分支)不需要区分"本来就没有"和"删除成功"。
func (s *Service) Discard(ctx context.Context, id uint64) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if n, ok := s.nodes[id]; !ok || n.Type != TypeFile {
		return nil
	}

	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s` WHERE id = ?", cfg.filesTable), id); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("discard: %w", err)}
	}
	delete(s.nodes, id)
	return nil
}

// VirtualPath 实现 §3.3 的目标虚拟路径:从 parentID 沿内存树向上走到根,
// 拼出形如 "/文档/收据/9月.pdf" 的字符串,同时复用现有的 parentID 校验
// (PARENT_NOT_FOUND)——调用方在真正插入 upload_tasks 行之前用它算出要
// 记录的 path(仅供展示,见 docs/slices/10-zone-write.md §3.4),不需要单独
// 再校验一次 parentID 是否存在。
func (s *Service) VirtualPath(_ context.Context, ownerID uint64, parentID *uint64, name string) (string, *Error) {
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
	for i, j := 0, len(segments)-1; i < j; i, j = i+1, j-1 {
		segments[i], segments[j] = segments[j], segments[i]
	}
	segments = append(segments, name)
	return "/" + strings.Join(segments, "/"), nil
}

// Get 实现 §4.4 下载的定位部分:只有 file 节点可以下载(§3.6)。
func (s *Service) Get(_ context.Context, ownerID, id uint64) (Node, *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	n, ok := s.findOwned(ownerID, id)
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

	node, ok := s.findOwned(ownerID, id)
	if !ok {
		return Node{}, &Error{Code: CodeNotFound}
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

	// 不检查 RowsAffected,理由同 MarkCommitted:findOwned 已经在同一把锁内
	// 确认过这一行存在,no-op 改名(名字、父目录、modified_at 都没变时)会让
	// MySQL 按"值没变"报 0 行受影响,不代表这一行不存在(TestMoveAllowsNoOpRename
	// 覆盖了这个场景)。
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

// Delete 实现 §4.6 DELETE /api/v1/files/{id}:文件夹递归删除全部子孙。
func (s *Service) Delete(ctx context.Context, ownerID, id uint64) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if _, ok := s.findOwned(ownerID, id); !ok {
		return &Error{Code: CodeNotFound}
	}
	doomed := s.collectSubtree(ownerID, id)

	placeholders := make([]string, len(doomed))
	args := make([]any, len(doomed))
	for i, doomedID := range doomed {
		placeholders[i] = "?"
		args[i] = doomedID
	}
	query := fmt.Sprintf("DELETE FROM `%s` WHERE id IN (%s)", cfg.filesTable, strings.Join(placeholders, ","))
	if _, err := cfg.db.ExecContext(ctx, query, args...); err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("delete: %w", err)}
	}
	for _, doomedID := range doomed {
		delete(s.nodes, doomedID)
	}
	return nil
}
