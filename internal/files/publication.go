package files

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"zonevault/internal/database"
)

// InspectTree 在文件树锁内读取子树及关联状态；回调只查询元数据，不能再调用文件服务。
// 一次建立父子索引，避免逐 key 扫描全树。发布回执与本地节点来自同一个发布边界。
func (s *Service) InspectTree(ownerID, rootID uuid.UUID, inspect func(map[string]Node) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInit()
	out := make(map[string]Node)
	root, ok := s.findOwned(ownerID, rootID)
	if !ok || root.Type != TypeFolder {
		return inspect(out)
	}
	children := make(map[uuid.UUID][]Node)
	for _, node := range s.nodes {
		if node.OwnerID == ownerID && node.ParentID != nil {
			children[*node.ParentID] = append(children[*node.ParentID], node)
		}
	}
	var walk func(uuid.UUID, string)
	walk = func(parent uuid.UUID, prefix string) {
		for _, node := range children[parent] {
			key := prefix + node.Name
			out[key] = node
			if node.Type == TypeFolder {
				walk(node.ID, key+"/")
			}
		}
	}
	walk(rootID, "")
	return inspect(out)
}

// PublishConditional 仅在目标仍为入队时的版本（nil 表示不存在）时发布。
// 文件 SQL 与回执回调同事务提交，提交成功后才更新内存树；回调不得调用文件服务。
func (s *Service) PublishConditional(ctx context.Context, ownerID uuid.UUID, parentID *uuid.UUID, name string, sizeBytes int64, contentID uuid.UUID, expectedID, expectedContentID *uuid.UUID, receipt func(*database.Tx) error) (Node, *Error) {
	clean, verr := validateName(name)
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
		if n.OwnerID == ownerID && sameParent(n.ParentID, parentID) && n.Name == clean {
			cp := n
			existing = &cp
			break
		}
	}
	if expectedID == nil {
		if existing != nil {
			return Node{}, &Error{Code: CodeDuplicateName}
		}
	} else if existing == nil || existing.ID != *expectedID || existing.Type != TypeFile || existing.ContentID == nil || expectedContentID == nil || *existing.ContentID != *expectedContentID {
		return Node{}, &Error{Code: CodeInternal, Err: fmt.Errorf("待发布文件的本地版本已改变")}
	}
	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return Node{}, &Error{Code: CodeInternal, Err: err}
	}
	defer tx.Rollback()
	now := s.now()
	var node Node
	if existing == nil {
		id, e := insertFileRow(ctx, tx, cfg.filesTable, ownerID, parentID, clean, TypeFile, sizeBytes, &contentID, now)
		if e != nil {
			return Node{}, &Error{Code: CodeInternal, Err: e}
		}
		node = Node{ID: id, OwnerID: ownerID, ParentID: parentID, Name: clean, Type: TypeFile, SizeBytes: sizeBytes, ContentID: &contentID, ModifiedAt: now}
	} else {
		if _, e := tx.ExecContext(ctx, fmt.Sprintf("UPDATE `%s` SET size_bytes = ?, content_id = ?, modified_at = ? WHERE id = ?", cfg.filesTable), sizeBytes, contentID[:], now, existing.ID[:]); e != nil {
			return Node{}, &Error{Code: CodeInternal, Err: e}
		}
		node = *existing
		node.SizeBytes = sizeBytes
		node.ContentID = &contentID
		node.ModifiedAt = now
	}
	if err := receipt(tx); err != nil {
		return Node{}, &Error{Code: CodeInternal, Err: err}
	}
	if err := tx.Commit(); err != nil {
		return Node{}, &Error{Code: CodeInternal, Err: err}
	}
	s.nodes[node.ID] = node
	return node, nil
}
