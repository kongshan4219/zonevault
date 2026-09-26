// 本文件实现切片 53 的目录打包清单；只读取节点快照，不读取内容或持有传输锁。
package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	CodeArchiveSelectionChanged = "ARCHIVE_SELECTION_CHANGED"
	CodeUnsafeArchivePath       = "UNSAFE_ARCHIVE_PATH"
)

// ArchiveEntry 保存包内相对路径及节点快照；目录路径以斜杠结尾。
type ArchiveEntry struct {
	Path string
	Node Node
}

// ArchiveManifest 是一次准备或下载所用的不可变清单，不包含物理分段位置。
type ArchiveManifest struct {
	Name     string
	Snapshot string
	Items    []Node
	Entries  []ArchiveEntry
}

// BuildArchive 取得同一目录下所选项的完整子树，不应用文件列表的分页与筛选。
// 摘要只用于比较两次清单；每次调用都重新校验归属，不能作为访问凭证。
func (s *Service) BuildArchive(ctx context.Context, ownerID uuid.UUID, parentID *uuid.UUID, ids []uuid.UUID) (ArchiveManifest, *Error) {
	if len(ids) == 0 {
		return ArchiveManifest{}, invalidRequest("请选择需要打包的文件或文件夹")
	}
	selected := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		if id == uuid.Nil || selected[id] {
			return ArchiveManifest{}, invalidRequest("所选项目不能重复或为空")
		}
		selected[id] = true
	}
	// 只在短锁内复制该用户的节点。索引、遍历、路径检查及摘要计算均在锁外，
	// 不让慢速下载或大目录排序阻塞文件变更，也不把可变指针带出锁。
	nodes := s.archiveNodes(ownerID)
	if parentID != nil {
		parent, ok := nodes[*parentID]
		if !ok || parent.Type != TypeFolder {
			return ArchiveManifest{}, &Error{Code: CodeNotFound}
		}
	}
	manifest := ArchiveManifest{Name: "ZoneVault-所选文件.zip"}
	for _, id := range ids {
		node, ok := nodes[id]
		if !ok {
			return ArchiveManifest{}, &Error{Code: CodeNotFound}
		}
		if !sameArchiveParent(node.ParentID, parentID) {
			return ArchiveManifest{}, &Error{Code: CodeArchiveSelectionChanged}
		}
		manifest.Items = append(manifest.Items, node)
	}
	sort.Slice(manifest.Items, func(i, j int) bool { return manifest.Items[i].Name < manifest.Items[j].Name })
	if len(manifest.Items) == 1 {
		manifest.Name = manifest.Items[0].Name + ".zip"
	}
	children := make(map[uuid.UUID][]Node)
	for _, node := range nodes {
		if err := ctx.Err(); err != nil {
			return ArchiveManifest{}, &Error{Code: CodeInternal, Err: err}
		}
		if node.ParentID != nil {
			children[*node.ParentID] = append(children[*node.ParentID], node)
		}
	}
	var pending []ArchiveEntry
	for _, item := range manifest.Items {
		pending = append(pending, ArchiveEntry{Path: item.Name, Node: item})
	}
	seenIDs := make(map[uuid.UUID]bool)
	seenPaths := make(map[string]bool)
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return ArchiveManifest{}, &Error{Code: CodeInternal, Err: err}
		}
		entry := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if !safeArchiveSegment(entry.Node.Name) || len(entry.Path)+1 > 65535 || seenPaths[entry.Path] || seenIDs[entry.Node.ID] {
			return ArchiveManifest{}, &Error{Code: CodeUnsafeArchivePath}
		}
		seenPaths[entry.Path] = true
		seenIDs[entry.Node.ID] = true
		switch entry.Node.Type {
		case TypeFolder:
			entry.Path += "/"
			for _, child := range children[entry.Node.ID] {
				pending = append(pending, ArchiveEntry{Path: entry.Path + child.Name, Node: child})
			}
		case TypeFile:
			if entry.Node.ContentID == nil || entry.Node.SizeBytes < 0 || len(children[entry.Node.ID]) != 0 {
				return ArchiveManifest{}, &Error{Code: CodeInternal, Err: fmt.Errorf("无效文件节点 %s", entry.Node.ID)}
			}
		default:
			return ArchiveManifest{}, &Error{Code: CodeInternal, Err: fmt.Errorf("无效节点类型 %q", entry.Node.Type)}
		}
		manifest.Entries = append(manifest.Entries, entry)
	}
	sort.Slice(manifest.Entries, func(i, j int) bool { return manifest.Entries[i].Path < manifest.Entries[j].Path })
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	// 节点副本已去除分享信息；分享变化不改变打包清单，也不把分享凭据纳入摘要。
	if err := enc.Encode([]any{ownerID, parentID, manifest.Entries}); err != nil {
		return ArchiveManifest{}, &Error{Code: CodeInternal, Err: err}
	}
	manifest.Snapshot = hex.EncodeToString(hash.Sum(nil))
	return manifest, nil
}

func (s *Service) archiveNodes(ownerID uuid.UUID) map[uuid.UUID]Node {
	s.mu.Lock()
	defer s.mu.Unlock()
	nodes := make(map[uuid.UUID]Node)
	for id, node := range s.nodes {
		if node.OwnerID != ownerID {
			continue
		}
		if node.ParentID != nil {
			parent := *node.ParentID
			node.ParentID = &parent
		}
		if node.ContentID != nil {
			content := *node.ContentID
			node.ContentID = &content
		}
		node.Share = nil
		nodes[id] = node
	}
	return nodes
}

func sameArchiveParent(a, b *uuid.UUID) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func safeArchiveSegment(name string) bool {
	if name == "" || name == "." || name == ".." || !utf8.ValidString(name) || strings.ContainsAny(name, "/\\:") {
		return false
	}
	return strings.IndexFunc(name, unicode.IsControl) < 0
}
