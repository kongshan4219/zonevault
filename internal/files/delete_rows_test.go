package files

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// seedDeleteSubtree 在真实迁移表里一次提交元数据，避免逐节点创建的重复扫描和
// fsync 掩盖被测删除。内容 ID 沿用本包占位 fixture，不声明真实字节落盘。
func seedDeleteSubtree(t *testing.T, s *Service, count int) (root, nested uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	root, err = insertFileRow(ctx, tx, s.FilesTable, testOwnerID, nil, "tree", TypeFolder, 0, nil, testEpoch)
	if err != nil {
		t.Fatal(err)
	}
	nested, err = insertFileRow(ctx, tx, s.FilesTable, testOwnerID, &root, "nested", TypeFolder, 0, nil, testEpoch)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < count-2; i++ {
		if _, err := insertFileRow(ctx, tx, s.FilesTable, testOwnerID, &nested,
			fmt.Sprintf("file-%06d", i), TypeFile, int64(i+1), &testContentID, testEpoch); err != nil {
			t.Fatal(err)
		}
	}
	// 每个被删节点都有分享，后续批次的分享清理也必须实际删除记录。
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("INSERT INTO `%s` (file_id, token, created_at) "+
		"SELECT id, lower(hex(id)), modified_at FROM `%s` WHERE id = ? OR id = ? OR parent_id = ?",
		s.SharesTable, s.FilesTable), root[:], nested[:], nested[:]); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadAll(ctx); err != nil {
		t.Fatal(err)
	}
	return root, nested
}

type deleteState struct {
	nodes  map[uuid.UUID]Node
	trash  map[uuid.UUID]TrashRow
	tokens map[string]uuid.UUID
}

func captureDeleteState(s *Service) deleteState {
	return deleteState{maps.Clone(s.nodes), maps.Clone(s.trash), maps.Clone(s.shareTokens)}
}

// checkDeleteState 同时核对当前内存和新服务从 SQLite 重载的状态，避免只检查
// 返回码或内存，漏掉早先 SQL 已提交、数据库与内存分叉的情况。
func checkDeleteState(t *testing.T, s *Service, want deleteState) {
	t.Helper()
	// LoadAll 会跳过没有存活节点的分享行，额外查表数量以捕捉孤儿分享。
	for table, count := range map[string]int{s.FilesTable: len(want.nodes), s.TrashTable: len(want.trash), s.SharesTable: len(want.tokens)} {
		var got int
		if err := s.DB.QueryRowContext(context.Background(), "SELECT count(*) FROM `"+table+"`").Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != count {
			t.Fatalf("%s rows = %d, want %d", table, got, count)
		}
	}
	reloaded := &Service{DB: s.DB, FilesTable: s.FilesTable, TrashTable: s.TrashTable, SharesTable: s.SharesTable, Now: s.Now}
	if err := reloaded.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]*Service{"memory": s, "reloaded": reloaded} {
		if !reflect.DeepEqual(got.nodes, want.nodes) || !reflect.DeepEqual(got.trash, want.trash) || !reflect.DeepEqual(got.shareTokens, want.tokens) {
			t.Fatalf("%s state changed: nodes=%d/%d trash=%d/%d tokens=%d/%d", name,
				len(got.nodes), len(want.nodes), len(got.trash), len(want.trash), len(got.shareTokens), len(want.tokens))
		}
	}
}

// addDeleteControls 放入当前用户的旁支、其他用户的同名树、各自的已有回收站
// 批次和分享；失败或成功都不能误改这些记录。
func addDeleteControls(t *testing.T, s *Service) deleteState {
	t.Helper()
	for _, owner := range []uuid.UUID{testOwnerID, testOwnerID2} {
		name := "outside"
		if owner == testOwnerID2 {
			name = "tree"
		}
		folder := mustFolder(t, s, owner, nil, name)
		file := mustFile(t, s, owner, &folder.ID, "kept", 17)
		if _, err := s.SetShare(context.Background(), owner, file.ID, nil); err != nil {
			t.Fatal(err)
		}
		old := mustFile(t, s, owner, nil, "old-trash", 19)
		if err := s.Delete(context.Background(), owner, old.ID); err != nil {
			t.Fatal(err)
		}
	}
	return captureDeleteState(s)
}

func TestDeleteSubtreeParameterBoundaries(t *testing.T) {
	// 32766 是缺陷现场 SQLite 的参数上限；同时覆盖分批边界和实际上限两侧。
	for _, count := range []int{deleteIDsBatchSize - 1, deleteIDsBatchSize, deleteIDsBatchSize + 1, 32765, 32766, 32767} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			s := newTestService(t, testEpoch)
			controls := addDeleteControls(t, s)
			root, _ := seedDeleteSubtree(t, s, count)
			if err := s.Delete(context.Background(), testOwnerID, root); err != nil {
				t.Fatal(err)
			}
			if len(s.trash) != len(controls.trash)+count-2 {
				t.Fatalf("trash rows = %d, want %d", len(s.trash), len(controls.trash)+count-2)
			}
			seen := make(map[string]bool, count-2)
			for id, row := range s.trash {
				if _, old := controls.trash[id]; old {
					continue
				}
				wantPath := fmt.Sprintf("/tree/nested/file-%06d", row.SizeBytes-1)
				if row.OwnerID != testOwnerID || row.BatchID != root || row.ContentID != testContentID ||
					row.SizeBytes < 1 || row.SizeBytes > int64(count-2) || row.FullPath != wantPath || seen[row.FullPath] ||
					row.OriginParentPath != "/" || row.EntryType != TypeFolder || row.DisplayName != "tree" ||
					!row.ModifiedAt.Equal(testEpoch) || !row.DeletedAt.Equal(testEpoch) {
					t.Fatalf("unexpected trash row: %+v", row)
				}
				seen[row.FullPath] = true
				controls.trash[id] = row
			}
			checkDeleteState(t, s, controls)
		})
	}
}

// failLaterDelete 让第一批 SQL 已完成后，下一批的首条删除由 SQLite 真实触发
// 错误；触发器只落在本次 fixture 的前缀表，并在测试结束时移除。
func failLaterDelete(t *testing.T, s *Service, table string) {
	t.Helper()
	ctx := context.Background()
	var count int
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM `"+table+"`").Scan(&count); err != nil {
		t.Fatal(err)
	}
	name := table + "_reject_later_delete"
	query := fmt.Sprintf("CREATE TRIGGER `%s` BEFORE DELETE ON `%s` "+
		"WHEN (SELECT count(*) FROM `%s`) = %d BEGIN SELECT RAISE(ABORT, 'injected later delete'); END",
		name, table, table, count-deleteIDsBatchSize)
	if _, err := s.DB.ExecContext(ctx, query); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := s.DB.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS `"+name+"`"); err != nil {
			t.Error(err)
		}
	})
}

func TestDeleteSubtreeRollsBackLaterSQLFailure(t *testing.T) {
	for _, stage := range []string{"files", "shares"} {
		t.Run(stage, func(t *testing.T) {
			s := newTestService(t, testEpoch)
			addDeleteControls(t, s)
			root, _ := seedDeleteSubtree(t, s, 2*deleteIDsBatchSize+1)
			before := captureDeleteState(s)
			table := s.FilesTable
			if stage == "shares" {
				table = s.SharesTable
			}
			failLaterDelete(t, s, table)
			err := s.BatchDelete(context.Background(), testOwnerID, []uuid.UUID{root})
			if err == nil || err.Code != CodeInternal || !strings.Contains(err.Error(), "injected later delete") {
				t.Fatalf("err = %v, want injected SQL failure", err)
			}
			checkDeleteState(t, s, before)
		})
	}
}

func TestDeleteLargeSubtreeRejectsNestedBucketRoot(t *testing.T) {
	s := newTestService(t, testEpoch)
	addDeleteControls(t, s)
	root, _ := seedDeleteSubtree(t, s, 2*deleteIDsBatchSize+1)
	// 此目录排在 nested 的整棵子树之后，必须在执行第一批删除前发现它。
	protected := mustFolder(t, s, testOwnerID, &root, "zz-bucket")
	before := captureDeleteState(s)
	withBucketRoots(s, protected.ID)
	if err := s.BatchDelete(context.Background(), testOwnerID, []uuid.UUID{root}); err == nil || err.Code != CodeFolderBoundAsBucket {
		t.Fatalf("err = %v, want CodeFolderBoundAsBucket", err)
	}
	checkDeleteState(t, s, before)
}

// seedLargeTrashBatch 直接播种回收站行，独立验证删除后的相邻路径，避免每个
// 还原/清理用例重复执行大树遍历。路径、批次和内容引用都来自真实表结构。
func seedLargeTrashBatch(t *testing.T, s *Service, count int) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	batch := uuid.New()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 0; i < count; i++ {
		_, err := insertTrashRow(ctx, tx, s.TrashTable, TrashRow{
			OwnerID: testOwnerID, BatchID: batch, ContentID: testContentID, SizeBytes: int64(i + 1),
			ModifiedAt: testEpoch, FullPath: fmt.Sprintf("/restored/file-%06d", i),
			OriginParentPath: "/", EntryType: TypeFolder, DisplayName: "restored", DeletedAt: testEpoch,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadAll(ctx); err != nil {
		t.Fatal(err)
	}
	return batch
}

func TestLargeTrashOperations(t *testing.T) {
	for _, operation := range []string{"restore", "purge", "expire"} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/fail=%t", operation, fail), func(t *testing.T) {
				s := newTestService(t, testEpoch)
				// 控制批次恰在 30 天边界，过期清理必须保留；大批次更早 1 毫秒。
				s.Now = func() time.Time { return testEpoch.Add(time.Millisecond) }
				controls := addDeleteControls(t, s)
				count := 32767
				if fail {
					count = 2*deleteIDsBatchSize + 1
				}
				batch := seedLargeTrashBatch(t, s, count)
				before := captureDeleteState(s)
				if fail {
					failLaterDelete(t, s, s.TrashTable)
				}
				ctx := context.Background()
				var err *Error
				switch operation {
				case "restore":
					_, err = s.Restore(ctx, testOwnerID, []uuid.UUID{batch})
				case "purge":
					err = s.PurgeDeleted(ctx, testOwnerID, []uuid.UUID{batch})
				case "expire":
					s.Now = func() time.Time { return testEpoch.Add(TrashRetentionDuration + time.Millisecond) }
					err = s.PurgeExpiredTrash(ctx)
				}
				if fail {
					if err == nil || err.Code != CodeInternal || !strings.Contains(err.Error(), "injected later delete") {
						t.Fatalf("err = %v, want injected SQL failure", err)
					}
					checkDeleteState(t, s, before)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if operation == "restore" {
					if len(s.nodes) != len(controls.nodes)+count+1 {
						t.Fatalf("restored nodes = %d, want %d", len(s.nodes), len(controls.nodes)+count+1)
					}
					folder, ok := s.FindChild(ctx, testOwnerID, nil, "restored")
					if !ok || folder.Type != TypeFolder {
						t.Fatal("restored root missing")
					}
					controls.nodes[folder.ID] = folder
					for id, n := range s.nodes {
						if _, old := controls.nodes[id]; old {
							continue
						}
						if n.OwnerID != testOwnerID || n.Type != TypeFile || !sameParent(n.ParentID, &folder.ID) ||
							n.ContentID == nil || *n.ContentID != testContentID || n.SizeBytes < 1 || n.SizeBytes > int64(count) ||
							n.Name != fmt.Sprintf("file-%06d", n.SizeBytes-1) || n.Share != nil {
							t.Fatalf("unexpected restored node: %+v", n)
						}
						controls.nodes[id] = n
					}
				}
				checkDeleteState(t, s, controls)
			})
		}
	}
}
