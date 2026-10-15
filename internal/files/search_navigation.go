package files

import (
	"context"
	"sort"
	"strings"

	"github.com/google/uuid"
)

// GlobalSearchLimit 是省略页长时的兼容值，供顶部快速搜索使用。
const GlobalSearchLimit = 8

// SearchParams 控制全局名称搜索的分页；不支持目录内筛选和自定义排序。
type SearchParams struct{ Page, PageSize int }

// SearchResult 包含命中节点和经过归属校验的父目录路径。
type SearchResult struct {
	Node Node
	Path string
}

// SearchNodes 在同一锁内完成过滤、稳定排序、计数、分页及当前页路径校验。
// 稳定数据集按文件夹优先、名称升序、UUID 升序分页，不承诺跨请求快照。
func (s *Service) SearchNodes(_ context.Context, ownerID uuid.UUID, query string, params SearchParams) ([]SearchResult, int, *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return []SearchResult{}, 0, nil
	}
	matched := make([]Node, 0)
	for _, n := range s.nodes {
		if n.OwnerID == ownerID && strings.Contains(strings.ToLower(n.Name), q) {
			matched = append(matched, n)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.Type != b.Type {
			return a.Type == TypeFolder
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID.String() < b.ID.String()
	})
	page, size := params.Page, params.PageSize
	if page <= 0 {
		page = 1
	}
	if size <= 0 {
		size = GlobalSearchLimit
	}
	if size > maxChildrenPageSize {
		size = maxChildrenPageSize
	}
	total := len(matched)
	start, end := pageBounds(total, page, size)
	items := make([]SearchResult, 0, end-start)
	for _, n := range matched[start:end] {
		crumbs, err := s.breadcrumbsLocked(ownerID, n.ParentID)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, SearchResult{Node: n, Path: breadcrumbPath(crumbs)})
	}
	return items, total, nil
}

// breadcrumbsLocked 校验完整祖先链，不输出残缺路径或其他账号的名称。
// 返回顺序为根目录直属子项到当前目录，虚拟根目录本身不占一个节点。
func (s *Service) breadcrumbsLocked(ownerID uuid.UUID, folderID *uuid.UUID) ([]Node, *Error) {
	crumbs := make([]Node, 0)
	seen := make(map[uuid.UUID]bool)
	for folderID != nil {
		n, ok := s.findOwned(ownerID, *folderID)
		if !ok || n.Type != TypeFolder || seen[*folderID] {
			return nil, &Error{Code: CodeInternal}
		}
		seen[*folderID] = true
		crumbs = append(crumbs, n)
		folderID = n.ParentID
	}
	for i, j := 0, len(crumbs)-1; i < j; i, j = i+1, j-1 {
		crumbs[i], crumbs[j] = crumbs[j], crumbs[i]
	}
	return crumbs, nil
}

func breadcrumbPath(crumbs []Node) string {
	names := make([]string, len(crumbs))
	for i, n := range crumbs {
		names[i] = n.Name
	}
	return "/" + strings.Join(names, "/")
}

// Directory 包含同一视图下的目录、完整路径及分页列表。
type Directory struct {
	Folder      *Node
	Breadcrumbs []Node
	Items       []Node
	Total       int
}

// ListDirectory 为 HTTP 列表增加完整路径；内部调用方仍可使用 ListChildren。
func (s *Service) ListDirectory(_ context.Context, ownerID uuid.UUID, parentID *uuid.UUID, params ListChildrenParams) (Directory, *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()
	folder, items, total, err := s.listChildrenLocked(ownerID, parentID, params)
	if err != nil {
		return Directory{}, err
	}
	crumbs, err := s.breadcrumbsLocked(ownerID, parentID)
	if err != nil {
		return Directory{}, err
	}
	return Directory{Folder: folder, Breadcrumbs: crumbs, Items: items, Total: total}, nil
}

// Location 在点击搜索命中项时重新解析其当前落点。
type Location struct {
	Target      SearchResult
	Folder      *Node
	Breadcrumbs []Node
}

// ResolveLocation 只解析当前账号的存活节点；文件夹进入自身，文件进入父目录。
func (s *Service) ResolveLocation(_ context.Context, ownerID, id uuid.UUID) (Location, *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()
	target, ok := s.findOwned(ownerID, id)
	if !ok {
		return Location{}, &Error{Code: CodeNotFound}
	}
	crumbs, err := s.breadcrumbsLocked(ownerID, target.ParentID)
	if err != nil {
		return Location{}, err
	}
	path := breadcrumbPath(crumbs)
	if target.Type == TypeFolder {
		crumbs = append(crumbs, target)
	}
	var folder *Node
	if len(crumbs) > 0 {
		n := crumbs[len(crumbs)-1]
		folder = &n
	}
	return Location{Target: SearchResult{Node: target, Path: path}, Folder: folder, Breadcrumbs: crumbs}, nil
}
