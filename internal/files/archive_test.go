package files

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

func archiveNode(owner uuid.UUID, parent *uuid.UUID, name string, typ NodeType) Node {
	n := Node{ID: uuid.New(), OwnerID: owner, ParentID: parent, Name: name, Type: typ, ModifiedAt: time.Unix(100, 0).UTC()}
	if typ == TypeFile {
		id := uuid.New()
		n.ContentID = &id
	}
	return n
}

func TestBuildArchiveKeepsCompleteTreeAndStableSnapshot(t *testing.T) {
	owner := uuid.New()
	folder := archiveNode(owner, nil, "项目文档", TypeFolder)
	sub := archiveNode(owner, &folder.ID, "子目录", TypeFolder)
	empty := archiveNode(owner, &folder.ID, "空目录", TypeFolder)
	a := archiveNode(owner, &folder.ID, "说明.txt", TypeFile)
	b := archiveNode(owner, &sub.ID, "说明.txt", TypeFile)
	root := archiveNode(owner, nil, "零字节.txt", TypeFile)
	out := archiveNode(owner, nil, "未选中.txt", TypeFile)
	other := archiveNode(uuid.New(), &folder.ID, "别人的.txt", TypeFile)
	s := &Service{nodes: map[uuid.UUID]Node{}}
	for _, node := range []Node{folder, sub, empty, a, b, root, out, other} {
		s.nodes[node.ID] = node
	}
	m, err := s.BuildArchive(context.Background(), owner, nil, []uuid.UUID{folder.ID, root.ID})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, entry := range m.Entries {
		paths = append(paths, entry.Path)
	}
	want := []string{"零字节.txt", "项目文档/", "项目文档/子目录/", "项目文档/子目录/说明.txt", "项目文档/空目录/", "项目文档/说明.txt"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	reordered, err := s.BuildArchive(context.Background(), owner, nil, []uuid.UUID{root.ID, folder.ID})
	if err != nil || reordered.Snapshot != m.Snapshot {
		t.Fatalf("selection order changed snapshot: %+v, %v", reordered, err)
	}
	// 修改分享不改变下载内容；修改内容则必须使下一次快照不同。
	b.Share = &Share{Token: "不能进入清单摘要的分享凭据"}
	s.nodes[b.ID] = b
	shared, _ := s.BuildArchive(context.Background(), owner, nil, []uuid.UUID{folder.ID, root.ID})
	if shared.Snapshot != m.Snapshot {
		t.Fatal("sharing changed archive snapshot")
	}
	oldContent := *b.ContentID
	*b.ContentID = uuid.New()
	changed, _ := s.BuildArchive(context.Background(), owner, nil, []uuid.UUID{folder.ID, root.ID})
	if changed.Snapshot == m.Snapshot {
		t.Fatal("content replacement did not change snapshot")
	}
	for _, e := range m.Entries {
		if e.Node.ID == b.ID && *e.Node.ContentID != oldContent {
			t.Fatal("old snapshot retained a mutable content pointer")
		}
	}
}

func TestBuildArchiveRejectsInvalidSelectionAndPaths(t *testing.T) {
	owner := uuid.New()
	folder := archiveNode(owner, nil, "目录", TypeFolder)
	child := archiveNode(owner, &folder.ID, "合法文件", TypeFile)
	foreign := archiveNode(uuid.New(), nil, "其他用户", TypeFile)
	s := &Service{nodes: map[uuid.UUID]Node{folder.ID: folder, child.ID: child, foreign.ID: foreign}}
	for _, tc := range []struct {
		name string
		ids  []uuid.UUID
		code string
	}{
		{"empty", nil, CodeInvalidRequest},
		{"duplicate", []uuid.UUID{folder.ID, folder.ID}, CodeInvalidRequest},
		{"missing", []uuid.UUID{uuid.New()}, CodeNotFound},
		{"foreign", []uuid.UUID{foreign.ID}, CodeNotFound},
		{"overlapping", []uuid.UUID{folder.ID, child.ID}, CodeArchiveSelectionChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.BuildArchive(context.Background(), owner, nil, tc.ids)
			if err == nil || err.Code != tc.code {
				t.Fatalf("error = %v, want %s", err, tc.code)
			}
		})
	}
	for _, name := range []string{"..", ".", "../escape", "/root", `a\b`, "C:escape", "file:stream", "line\nfeed", "nul\x00name"} {
		child.Name = name
		s.nodes[child.ID] = child
		_, err := s.BuildArchive(context.Background(), owner, nil, []uuid.UUID{folder.ID})
		if err == nil || err.Code != CodeUnsafeArchivePath {
			t.Errorf("name %q: error = %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.BuildArchive(ctx, owner, nil, []uuid.UUID{folder.ID})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled build: %v", err)
	}
}
