// files 包实现 docs/slices/08-file-browser.md 第 3-5 节的文件管理占位后端:
// 按登录用户隔离的内存目录树,不落库、不接触真实 zonefs 读写。真实存储引擎
// (zone 分配、跨 zone 拼接、崩溃恢复)留给后续切片,这里只负责把"我的文件"
// 页面的增删查改交互跑通,进程重启即清空重建(§3.2 已确认的取舍)。
package files

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// 下面这些是返回给 HTTP 层的错误码,对应 docs/slices/08-file-browser.md §4
// 定义的稳定 ASCII 值。
const (
	CodeInvalidRequest           = "INVALID_REQUEST"
	CodeNotFound                 = "NOT_FOUND"
	CodeParentNotFound           = "PARENT_NOT_FOUND"
	CodeDuplicateName            = "DUPLICATE_NAME"
	CodeCannotMoveIntoDescendant = "CANNOT_MOVE_INTO_DESCENDANT"
)

// maxNameLength 是文件/文件夹名的长度上限(§3.3),按 rune 计数。
const maxNameLength = 255

// NodeType 区分文件夹和文件。
type NodeType string

const (
	TypeFolder NodeType = "folder"
	TypeFile   NodeType = "file"
)

// Node 是目录树里的一行(§3.3)。ParentID 为 nil 表示直属根目录;根目录本身
// 不作为一个 Node 存在或返回(§3.4)。
type Node struct {
	ID         uint64
	OwnerID    uint64
	Name       string
	Type       NodeType
	ParentID   *uint64
	SizeBytes  int64
	ModifiedAt time.Time
}

// Error 是本包所有方法在非成功情况下返回的错误,形状对齐 devices.Error。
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

// Service 持有内存目录树。零值可用:互斥锁和内部 map 都在首次使用时惰性初始化,
// 和 auth.Service/devices.Service 一样支持字段注入(测试覆盖 Now)。
type Service struct {
	// Now 默认是 time.Now。测试用它固定 ModifiedAt。
	Now func() time.Time

	mu       sync.Mutex
	nodes    map[uint64]Node
	nextID   uint64
	cacheRef map[uint64]cacheRef // node ID -> 切片 09 的缓存文件定位信息,仅内部使用
}

// cacheRef 记录一个 file 节点对应的上传缓存文件(docs/slices/09-upload-cache.md
// §3.4)。不作为 Node 的导出字段,避免被误当成 API 契约的一部分——只有
// CacheRef 方法能读到它,专供下载 handler 使用。
type cacheRef struct {
	SHA256 string
	UserID uint64
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// resolve 在持有锁的前提下惰性初始化内部 map;调用方必须已经 lock。
func (s *Service) ensureInit() {
	if s.nodes == nil {
		s.nodes = make(map[uint64]Node)
	}
	if s.cacheRef == nil {
		s.cacheRef = make(map[uint64]cacheRef)
	}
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
func (s *Service) CreateFolder(_ context.Context, ownerID uint64, parentID *uint64, name string) (Node, *Error) {
	cleanName, verr := validateName(name)
	if verr != nil {
		return Node{}, verr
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

	s.nextID++
	node := Node{
		ID: s.nextID, OwnerID: ownerID, Name: cleanName, Type: TypeFolder,
		ParentID: parentID, SizeBytes: 0, ModifiedAt: s.now(),
	}
	s.nodes[node.ID] = node
	return node, nil
}

// CreateFile 实现 §4.2/§4.3 POST /api/v1/files/upload(以及免传的 .../commit)
// 的落地部分——调用方(HTTP 层)已经把字节流式落进上传缓存目录、算出真实
// sizeBytes 和 cacheSHA256(docs/slices/09-upload-cache.md §3.5),这里只记录
// 元数据和缓存文件的内部关联,不接触任何字节。
func (s *Service) CreateFile(_ context.Context, ownerID uint64, parentID *uint64, name string, sizeBytes int64, cacheSHA256 string) (Node, *Error) {
	cleanName, verr := validateName(name)
	if verr != nil {
		return Node{}, verr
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

	s.nextID++
	node := Node{
		ID: s.nextID, OwnerID: ownerID, Name: cleanName, Type: TypeFile,
		ParentID: parentID, SizeBytes: sizeBytes, ModifiedAt: s.now(),
	}
	s.nodes[node.ID] = node
	s.cacheRef[node.ID] = cacheRef{SHA256: cacheSHA256, UserID: ownerID}
	return node, nil
}

// CacheRef 返回 file 节点在上传缓存目录里的定位信息(§3.4),专供下载 handler
// 使用;文件夹节点或找不到时按 Get 同样的判断返回 CodeNotFound。
func (s *Service) CacheRef(_ context.Context, ownerID, id uint64) (sha256Hex string, userID uint64, ferr *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	n, ok := s.findOwned(ownerID, id)
	if !ok || n.Type != TypeFile {
		return "", 0, &Error{Code: CodeNotFound}
	}
	ref, ok := s.cacheRef[id]
	if !ok {
		return "", 0, &Error{Code: CodeNotFound}
	}
	return ref.SHA256, ref.UserID, nil
}

// VirtualPath 实现 §3.3 的目标虚拟路径:从 parentID 沿内存树向上走到根,
// 拼出形如 "/文档/收据/9月.pdf" 的字符串,同时复用现有的 parentID 校验
// (PARENT_NOT_FOUND)——调用方在真正落缓存/建 upload_tasks 行之前用它算出
// 要记录的 path,不需要单独再校验一次 parentID 是否存在。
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
func (s *Service) Move(_ context.Context, ownerID, id uint64, newName string, newParentID *uint64) (Node, *Error) {
	cleanName, verr := validateName(newName)
	if verr != nil {
		return Node{}, verr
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

	node.Name = cleanName
	node.ParentID = newParentID
	node.ModifiedAt = s.now()
	s.nodes[id] = node
	return node, nil
}

// Delete 实现 §4.6 DELETE /api/v1/files/{id}:文件夹递归删除全部子孙。
func (s *Service) Delete(_ context.Context, ownerID, id uint64) *Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()

	if _, ok := s.findOwned(ownerID, id); !ok {
		return &Error{Code: CodeNotFound}
	}
	for _, doomed := range s.collectSubtree(ownerID, id) {
		delete(s.nodes, doomed)
		delete(s.cacheRef, doomed)
	}
	return nil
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
