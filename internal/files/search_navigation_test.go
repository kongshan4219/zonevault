package files

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"sort"
	"testing"

	"github.com/google/uuid"
)

func TestSearchPaginationStableComplete(t *testing.T) {
	s := newTestService(t, testEpoch)
	ctx := context.Background()
	var expected []Node
	for i := 0; i < 25; i++ {
		folder := mustFolder(t, s, testOwnerID, nil, fmt.Sprintf("目录-%02d", i))
		for j := 0; j < 5; j++ {
			expected = append(expected, mustFile(t, s, testOwnerID, &folder.ID, fmt.Sprintf("Match-%d.txt", j), 1))
		}
	}
	expected = append(expected, mustFolder(t, s, testOwnerID, nil, "Match-B"), mustFolder(t, s, testOwnerID, nil, "Match-A"))
	mustFile(t, s, testOwnerID2, nil, "Match-other", 1)
	deleted := mustFile(t, s, testOwnerID, nil, "Match-deleted", 1)
	if err := s.Delete(ctx, testOwnerID, deleted.ID); err != nil {
		t.Fatal(err)
	}
	sort.Slice(expected, func(i, j int) bool {
		a, b := expected[i], expected[j]
		if a.Type != b.Type {
			return a.Type == TypeFolder
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID.String() < b.ID.String()
	})
	for _, size := range []int{1, 8, 10, 50, 200} {
		for repeat := 0; repeat < 3; repeat++ {
			var got []uuid.UUID
			for page := 1; page <= (len(expected)+size-1)/size; page++ {
				items, total, err := s.SearchNodes(ctx, testOwnerID, " MATCH ", SearchParams{Page: page, PageSize: size})
				if err != nil || total != 127 {
					t.Fatalf("size %d page %d: total %d err %v", size, page, total, err)
				}
				for _, item := range items {
					got = append(got, item.Node.ID)
					if item.Path == "" {
						t.Fatal("empty path")
					}
				}
			}
			if len(got) != len(expected) {
				t.Fatalf("got %d expected %d", len(got), len(expected))
			}
			for i, n := range expected {
				if got[i] != n.ID {
					t.Fatalf("unstable page at %d", i)
				}
			}
		}
	}
	for _, params := range []SearchParams{{Page: math.MaxInt, PageSize: 200}, {Page: 129, PageSize: 1}} {
		got, total, err := s.SearchNodes(ctx, testOwnerID, "match", params)
		if err != nil || len(got) != 0 || total != 127 {
			t.Fatalf("overflow page: %v %d %v", got, total, err)
		}
	}
	got, _, err := s.SearchNodes(ctx, testOwnerID, "match", SearchParams{Page: -1, PageSize: -1})
	if err != nil || len(got) != 8 {
		t.Fatalf("defaults: %d %v", len(got), err)
	}
	got, _, err = s.SearchNodes(ctx, testOwnerID, "match", SearchParams{PageSize: math.MaxInt})
	if err != nil || len(got) != 127 {
		t.Fatalf("size clamp: %d %v", len(got), err)
	}
}

func TestLocationAndDirectoryFollowCurrentAncestors(t *testing.T) {
	s := newTestService(t, testEpoch)
	ctx := context.Background()
	a := mustFolder(t, s, testOwnerID, nil, "项目")
	b := mustFolder(t, s, testOwnerID, &a.ID, "设计")
	c := mustFolder(t, s, testOwnerID, &b.ID, "架构")
	file := mustFile(t, s, testOwnerID, &c.ID, "说明.md", 1)
	other := mustFolder(t, s, testOwnerID, nil, "归档")
	assertLocation := func(id uuid.UUID, wantFolder *uuid.UUID, wantPath string, wantIDs []uuid.UUID) {
		t.Helper()
		loc, err := s.ResolveLocation(ctx, testOwnerID, id)
		if err != nil {
			t.Fatal(err)
		}
		var gotID *uuid.UUID
		if loc.Folder != nil {
			gotID = &loc.Folder.ID
		}
		if !sameParent(gotID, wantFolder) || loc.Target.Path != wantPath {
			t.Fatalf("location: %+v", loc)
		}
		got := make([]uuid.UUID, 0)
		for _, n := range loc.Breadcrumbs {
			got = append(got, n.ID)
		}
		if !reflect.DeepEqual(got, wantIDs) {
			t.Fatalf("crumbs %v want %v", got, wantIDs)
		}
		directory, err := s.ListDirectory(ctx, testOwnerID, wantFolder, ListChildrenParams{PageSize: 1})
		if err != nil || !reflect.DeepEqual(directory.Breadcrumbs, loc.Breadcrumbs) {
			t.Fatalf("directory %+v %v", directory, err)
		}
	}
	assertLocation(file.ID, &c.ID, "/项目/设计/架构", []uuid.UUID{a.ID, b.ID, c.ID})
	assertLocation(c.ID, &c.ID, "/项目/设计", []uuid.UUID{a.ID, b.ID, c.ID})
	if _, err := s.Move(ctx, testOwnerID, b.ID, "新设计", &other.ID); err != nil {
		t.Fatal(err)
	}
	assertLocation(file.ID, &c.ID, "/归档/新设计/架构", []uuid.UUID{other.ID, b.ID, c.ID})
	if _, err := s.Move(ctx, testOwnerID, file.ID, "新的说明.md", nil); err != nil {
		t.Fatal(err)
	}
	assertLocation(file.ID, nil, "/", []uuid.UUID{})
	for _, id := range []uuid.UUID{uuid.New(), mustFile(t, s, testOwnerID2, nil, "他人.txt", 1).ID} {
		if _, err := s.ResolveLocation(ctx, testOwnerID, id); err == nil || err.Code != CodeNotFound {
			t.Fatalf("isolation: %v", err)
		}
	}
	if err := s.Delete(ctx, testOwnerID, file.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveLocation(ctx, testOwnerID, file.ID); err == nil || err.Code != CodeNotFound {
		t.Fatalf("trash: %v", err)
	}
	if _, err := s.ListDirectory(ctx, testOwnerID2, &c.ID, ListChildrenParams{}); err == nil || err.Code != CodeNotFound {
		t.Fatalf("other folder: %v", err)
	}
}

func TestSearchNavigationRejectsBrokenAncestors(t *testing.T) {
	for _, kind := range []string{"missing", "foreign", "file", "cycle"} {
		t.Run(kind, func(t *testing.T) {
			s := newTestService(t, testEpoch)
			ctx := context.Background()
			parent := mustFolder(t, s, testOwnerID, nil, "parent")
			child := mustFolder(t, s, testOwnerID, &parent.ID, "match-child")
			// 仅修改本 fixture 的镜像以模拟异常祖先，不触碰正式数据。
			switch kind {
			case "missing":
				delete(s.nodes, parent.ID)
			case "foreign":
				parent.OwnerID = testOwnerID2
				s.nodes[parent.ID] = parent
			case "file":
				parent.Type = TypeFile
				s.nodes[parent.ID] = parent
			case "cycle":
				parent.ParentID = &child.ID
				s.nodes[parent.ID] = parent
			}
			if _, err := s.ResolveLocation(ctx, testOwnerID, child.ID); err == nil || err.Code != CodeInternal {
				t.Fatalf("location %v", err)
			}
			if _, err := s.ListDirectory(ctx, testOwnerID, &child.ID, ListChildrenParams{}); err == nil || err.Code != CodeInternal {
				t.Fatalf("list %v", err)
			}
			if items, _, err := s.SearchNodes(ctx, testOwnerID, "match", SearchParams{}); err == nil || err.Code != CodeInternal || len(items) != 0 {
				t.Fatalf("search %v %v", items, err)
			}
		})
	}
}

func TestLocationUsesIDsForRepeatedAncestorNames(t *testing.T) {
	s := newTestService(t, testEpoch)
	ctx := context.Background()
	root := mustFolder(t, s, testOwnerID, nil, "同名")
	child := mustFolder(t, s, testOwnerID, &root.ID, "同名")
	otherRoot := mustFolder(t, s, testOwnerID2, nil, "同名")
	mustFolder(t, s, testOwnerID2, &otherRoot.ID, "同名")
	file := mustFile(t, s, testOwnerID, &child.ID, "match.txt", 1)
	loc, err := s.ResolveLocation(ctx, testOwnerID, file.ID)
	if err != nil || loc.Target.Path != "/同名/同名" || len(loc.Breadcrumbs) != 2 || loc.Breadcrumbs[0].ID != root.ID || loc.Breadcrumbs[1].ID != child.ID {
		t.Fatalf("repeated names: %+v %v", loc, err)
	}
	for _, n := range loc.Breadcrumbs {
		dir, err := s.ListDirectory(ctx, testOwnerID, &n.ID, ListChildrenParams{})
		if err != nil || dir.Folder.ID != n.ID {
			t.Fatalf("ancestor navigation: %+v %v", dir, err)
		}
	}
}
