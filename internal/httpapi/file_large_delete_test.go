package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"zonevault/internal/files"
)

// TestBatchDeleteLargeSubtree 覆盖 #34 的真实路由：8 层目录、共 10 万节点。
// 只有一份内容通过上传写入合成 zone，其余节点批量复制有效元数据；不宣称
// 完成了 10 万次上传，也不把执行时长作为性能门禁。
func TestBatchDeleteLargeSubtree(t *testing.T) {
	const nodeCount = 100000
	const depth = 8
	const fileCount = nodeCount - depth
	const payload = "large-subtree-content"
	ctx := context.Background()
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "alice", "correct horse")
	insertUser(t, db, prefix, "bob", "correct horse")
	s := newFileTestServer(t, db, prefix, epoch)
	owner := idOf(t, db, prefix, "alice")
	foreignOwner := idOf(t, db, prefix, "bob")
	cookie := loginAndGetCookie(t, s, "alice", "correct horse")
	kept, err := s.Files.CreateFolder(ctx, owner, nil, "kept")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := s.Files.CreateFolder(ctx, foreignOwner, nil, "dir-0")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []files.Node{kept, foreign} {
		if _, err := s.Files.SetShare(ctx, n.OwnerID, n.ID, nil); err != nil {
			t.Fatal(err)
		}
	}
	var root, leaf uuid.UUID
	var parent *uuid.UUID
	var segments []string
	for i := 0; i < depth; i++ {
		name := fmt.Sprintf("dir-%d", i)
		n, err := s.Files.CreateFolder(ctx, owner, parent, name)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			root = n.ID
		}
		leaf = n.ID
		id := n.ID
		parent = &id
		segments = append(segments, name)
	}
	if rec := doMultipartUpload(t, s, cookie, leaf.String(), "file-000000", payload); rec.Code != http.StatusAccepted {
		t.Fatalf("upload: status=%d body=%s", rec.Code, rec.Body.String())
	}
	drainQueue(t, s)
	seed, ok := s.Files.FindChild(ctx, owner, &leaf, "file-000000")
	if !ok || seed.ContentID == nil {
		t.Fatal("uploaded content was not published")
	}
	// 只使用独立 fixture 的前缀表；递归序列生成有真实内容引用的去重节点。
	query := fmt.Sprintf("WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i+1 < ?) "+
		"INSERT INTO `%sfiles` (id, owner_id, parent_id, name, type, size_bytes, content_id, created_at, modified_at) "+
		"SELECT randomblob(16), owner_id, parent_id, printf('file-%%06d', i), type, size_bytes, content_id, created_at, modified_at "+
		"FROM `%sfiles`, seq WHERE id = ?", prefix, prefix)
	if _, err := db.ExecContext(ctx, query, fileCount, seed.ID[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("INSERT INTO `%sfile_shares` (file_id, token, created_at) "+
		"SELECT id, lower(hex(id)), modified_at FROM `%sfiles` WHERE owner_id = ? AND id <> ?", prefix, prefix), owner[:], kept.ID[:]); err != nil {
		t.Fatal(err)
	}
	if err := s.Files.LoadAll(ctx); err != nil {
		t.Fatal(err)
	}
	checkCount := func(table string, want int) {
		t.Helper()
		var got int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM `"+prefix+table+"`").Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s count = %d, want %d", table, got, want)
		}
	}
	checkCount("files", nodeCount+2)
	checkCount("file_shares", nodeCount+2)
	checkCount("upload_tasks", 0)
	mux := NewMux(s.Auth, s.Devices, s.Files, s.UploadCache, s.ZoneWrite, s.Messages, s.S3, s.S3Sync, false)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	t.Logf("deleting %d nodes via HTTP", nodeCount)
	rec := request("POST", "/api/v1/files/batch/delete", fmt.Sprintf(`{"ids":[%q,%q,%q,%q,%q]}`,
		foreign.ID, root, uuid.New(), root, leaf))
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("delete: status=%d body=%s", rec.Code, rec.Body.String())
	}
	checkCount("files", 2)
	checkCount("file_shares", 2)
	checkCount("trashed_files", fileCount)
	checkCount("zone_contents", 1)
	checkCount("upload_tasks", 0)
	// 每份原路径都恰好保存一次，且删除没有丢失内容、所属用户或批次信息。
	var invalid int
	pathPrefix := "/" + strings.Join(segments, "/") + "/file-"
	if err := db.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*) FROM `%strashed_files` WHERE "+
		"owner_id <> ? OR batch_id <> ? OR content_id <> ? OR size_bytes <> ? OR entry_type <> 'folder' "+
		"OR display_name <> 'dir-0' OR origin_parent_path <> '/' OR modified_at <> ? OR deleted_at <> ? "+
		"OR full_path <> ? || printf('%%06d', CAST(substr(full_path, ?) AS INTEGER)) "+
		"OR CAST(substr(full_path, ?) AS INTEGER) NOT BETWEEN 0 AND ?", prefix),
		owner[:], root[:], seed.ContentID[:], len(payload), epoch, epoch, pathPrefix, len(pathPrefix)+1, len(pathPrefix)+1, fileCount-1).Scan(&invalid); err != nil {
		t.Fatal(err)
	}
	if invalid != 0 {
		t.Fatalf("invalid trash rows = %d", invalid)
	}
	var distinctPaths int
	if err := db.QueryRowContext(ctx, "SELECT count(DISTINCT full_path) FROM `"+prefix+"trashed_files`").Scan(&distinctPaths); err != nil || distinctPaths != fileCount {
		t.Fatalf("distinct paths = %d, err = %v", distinctPaths, err)
	}
	checkVisible := func() {
		t.Helper()
		for _, n := range []files.Node{kept, foreign} {
			got, err := s.Files.GetNode(ctx, n.OwnerID, n.ID)
			if err != nil || got.Share == nil || got.Name != n.Name {
				t.Fatalf("control node changed: %+v, %v", got, err)
			}
		}
		if _, err := s.Files.GetNode(ctx, owner, root); err == nil || err.Code != files.CodeNotFound {
			t.Fatalf("deleted root still visible: %v", err)
		}
		if _, err := s.Files.GetSharedContent(ctx, strings.ReplaceAll(seed.ID.String(), "-", "")); err == nil || err.Code != files.CodeNotFound {
			t.Fatalf("deleted share still visible: %v", err)
		}
		entries, total, err := s.Files.ListTrash(ctx, owner, files.ListTrashParams{})
		if err != nil || total != 1 || len(entries) != 1 || entries[0].ID != root || entries[0].SizeBytes != int64(fileCount*len(payload)) {
			t.Fatalf("trash groups = %d, err = %v", total, err)
		}
		if _, ok := s.Files.ContentIDsInUse()[*seed.ContentID]; !ok {
			t.Fatal("trash content lost its GC reference")
		}
	}
	checkVisible()
	if err := s.Files.LoadAll(ctx); err != nil {
		t.Fatal(err)
	}
	checkVisible()
	// 大目录必须还能还原，重建后的文件通过正常下载接口读回合成 zone 的字节。
	rec = request("POST", "/api/v1/files/trash/restore", fmt.Sprintf(`{"ids":[%q]}`, root))
	if rec.Code != http.StatusOK {
		t.Fatalf("restore: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var restored []fileNodeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &restored); err != nil || len(restored) != 1 || restored[0].ID == root {
		t.Fatalf("restore response: %s, %v", rec.Body.String(), err)
	}
	parent = nil
	for _, name := range append(segments, "file-000000") {
		n, ok := s.Files.FindChild(ctx, owner, parent, name)
		if !ok {
			t.Fatalf("restored path missing %q", name)
		}
		id := n.ID
		parent = &id
	}
	rec = request("GET", "/api/v1/files/"+parent.String()+"/content", "")
	if rec.Code != http.StatusOK || rec.Body.String() != payload {
		t.Fatalf("download after restore: status=%d body=%q", rec.Code, rec.Body.String())
	}
	checkCount("files", nodeCount+2)
	checkCount("trashed_files", 0)
	checkCount("file_shares", 2)
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity = %q, err = %v", integrity, err)
	}
}
