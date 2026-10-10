package files

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
)

func TestReviewPaginationOverflow(t *testing.T) {
	max := int(^uint(0) >> 1)
	for _, count := range []int{0, 3, 201} {
		for _, page := range []int{-1, 0, 1, 2, 3, max, max/2 + 2, max/200 + 2} {
			for _, size := range []int{0, 1, 2, 200, max} {
				for _, kind := range []string{"files", "trash"} {
					t.Run(fmt.Sprintf("%s/count=%d/page=%d/size=%d", kind, count, page, size), func(t *testing.T) {
						defer func() {
							if r := recover(); r != nil {
								t.Errorf("pagination panic: %v", r)
							}
						}()
						s := &Service{}
						s.ensureInit()
						for i := 0; i < count; i++ {
							id := uuid.New()
							s.nodes[id] = Node{ID: id, OwnerID: testOwnerID}
							s.trash[id] = TrashRow{ID: id, OwnerID: testOwnerID, BatchID: id}
						}
						length, total := 0, 0
						var err *Error
						if kind == "files" {
							var items []Node
							_, items, total, err = s.ListChildren(context.Background(), testOwnerID, nil, ListChildrenParams{Page: page, PageSize: size})
							length = len(items)
						} else {
							var items []TrashEntry
							items, total, err = s.ListTrash(context.Background(), testOwnerID, ListTrashParams{Page: page, PageSize: size})
							length = len(items)
						}
						want := count
						if size > 0 {
							n := size
							if n > 200 {
								n = 200
							}
							p := page
							if p <= 0 {
								p = 1
							}
							if p > count/n+1 {
								want = 0
							} else {
								start := (p - 1) * n
								want = count - start
								if want < 0 {
									want = 0
								}
								if want > n {
									want = n
								}
							}
						}
						if err != nil || total != count || length != want {
							t.Fatalf("length=%d want=%d total=%d err=%v", length, want, total, err)
						}
					})
				}
			}
		}
	}
}

func TestReviewRestoreOwnerIsolation(t *testing.T) {
	for _, foreignFile := range []bool{false, true} {
		t.Run(map[bool]string{false: "folder", true: "file"}[foreignFile], func(t *testing.T) {
			s := newTestService(t, testEpoch)
			ctx := context.Background()
			a := mustFolder(t, s, testOwnerID, nil, "docs")
			nested := mustFolder(t, s, testOwnerID, &a.ID, "nested")
			mustFile(t, s, testOwnerID, &nested.ID, "a.txt", 1)
			var b Node
			if foreignFile {
				b = mustFile(t, s, testOwnerID2, nil, "docs", 2)
			} else {
				b = mustFolder(t, s, testOwnerID2, nil, "docs")
				mustFile(t, s, testOwnerID2, &b.ID, "private.txt", 2)
			}
			if err := s.Delete(ctx, testOwnerID, a.ID); err != nil {
				t.Fatal(err)
			}
			got, err := s.Restore(ctx, testOwnerID, []uuid.UUID{a.ID})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].OwnerID != testOwnerID || got[0].ID == b.ID {
				t.Fatalf("wrong owner: %+v", got)
			}
			fresh := &Service{DB: s.DB, FilesTable: s.FilesTable, TrashTable: s.TrashTable, SharesTable: s.SharesTable, Now: s.Now}
			if err := fresh.LoadAll(ctx); err != nil {
				t.Fatal(err)
			}
			_, roots, total, ferr := fresh.ListChildren(ctx, testOwnerID, nil, ListChildrenParams{})
			if ferr != nil || total != 1 || roots[0].ID != got[0].ID {
				t.Fatalf("roots after reload: %v %v", roots, ferr)
			}
			for _, n := range fresh.nodes {
				if n.OwnerID == testOwnerID && n.ParentID != nil && fresh.nodes[*n.ParentID].OwnerID != testOwnerID {
					t.Fatalf("foreign parent: %+v", n)
				}
			}
			_, total, ferr = fresh.ListTrash(ctx, testOwnerID, ListTrashParams{})
			if ferr != nil || total != 0 {
				t.Fatalf("trash: %d %v", total, ferr)
			}
		})
	}
}

func TestReviewPageBounds(t *testing.T) {
	max := int(^uint(0) >> 1)
	for _, tc := range []struct{ total, page, size, start, end int }{
		{0, max, 200, 0, 0}, {3, max, 2, 3, 3}, {3, 2, 2, 2, 3}, {3, 3, 2, 3, 3},
		{max, max/2 + 1, 2, max - 1, max}, {max, max, 1, max - 1, max}, {max, 2, max, max, max},
	} {
		start, end := pageBounds(tc.total, tc.page, tc.size)
		if start != tc.start || end != tc.end {
			t.Fatalf("%+v: %d:%d", tc, start, end)
		}
	}
}
