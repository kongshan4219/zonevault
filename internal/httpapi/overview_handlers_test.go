// 本文件测试 docs/slices/11-admin-dashboard.md §4 的 GET /api/v1/admin/overview。
// 复用 file_handlers_test.go 的 newFileTestServer,它已经挂好 Files/UploadCache/
// ZoneWrite/Devices 和一台登记好、status=ok 的合成设备——ZoneWrite 现在把
// "哪个设备可写"问 Devices,两者本来就共用同一个 devices.Service 实例。
package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"zonevault/internal/auth"
)

func setLockedUntil(t *testing.T, db *sql.DB, prefix, username string, until time.Time) {
	t.Helper()
	if _, err := db.ExecContext(testCtx(t), fmt.Sprintf(
		"UPDATE `%susers` SET locked_until = ? WHERE username = ?", prefix), until, username); err != nil {
		t.Fatalf("set locked_until for %s: %v", username, err)
	}
}

func decodeOverview(t *testing.T, rec *httptest.ResponseRecorder) overviewResponse {
	t.Helper()
	var resp overviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode overview response %q: %v", rec.Body.String(), err)
	}
	return resp
}

func TestHandleAdminOverviewRejectsMissingSession(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestServer(db, prefix, epoch)

	rec := doAdminRequest(t, s, s.handleAdminOverview, "GET", "/api/v1/admin/overview", nil, "", "")
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeNotAuthenticated {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeNotAuthenticated)
	}
}

func TestHandleAdminOverviewRejectsNonAdmin(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "member", "correct horse")
	s := newTestServer(db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doAdminRequest(t, s, s.handleAdminOverview, "GET", "/api/v1/admin/overview", cookie, "", "")
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeForbidden {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeForbidden)
	}
}

func TestHandleAdminOverviewAggregatesAcrossServices(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "disabled-user", "x", withState(auth.StateDisabled))
	insertUser(t, db, prefix, "locked-user", "x", withFailedCount(5))
	setLockedUntil(t, db, prefix, "locked-user", epoch.Add(time.Hour))

	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	committed := "aaaaaaaaaa" // 10 字节,会被 drainQueue 真正写入
	pending := "bbbbb"        // 5 字节,故意不 drain,留在队列里——docs/slices/
	// 16-defer-file-commit.md:这份内容在 worker 处理完之前根本没有 files
	// 行,不计入 Files.Total,只计入 uploadQueue。
	doMultipartUpload(t, s, cookie, "", "已写入.txt", committed)
	drainQueue(t, s)
	doMultipartUpload(t, s, cookie, "", "待写入.txt", pending)

	rec := doAdminRequest(t, s, s.handleAdminOverview, "GET", "/api/v1/admin/overview", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got := decodeOverview(t, rec)

	want := overviewResponse{
		Devices: overviewDevicesResponse{Total: 1, OK: 1, Abnormal: 0},
		Users:   overviewUsersResponse{Total: 3, Active: 1, Disabled: 1, Locked: 1},
		Files:   overviewFilesResponse{Total: 1},
		Storage: overviewStorageResponse{
			LogicalBytes:  uint64(len(committed)),
			PhysicalBytes: uint64(len(committed)),
		},
		UploadQueue: overviewUploadQueueResponse{TaskCount: 1, PendingBytes: uint64(len(pending))},
	}
	if got != want {
		t.Fatalf("overview = %+v, want %+v", got, want)
	}
}

// TestHandleAdminOverviewIncludesTrashUsage 验证 docs/slices/23-recycle-bin.md
// §4 新增的 trash 字段:软删除之后的文件不再计入 files/storage(那两个口径
// 已经改成"只算存活文件"),而是单独出现在 trash 里。
func TestHandleAdminOverviewIncludesTrashUsage(t *testing.T) {
	db, prefix := newFixture(t)
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	s := newFileTestServer(t, db, prefix, epoch)
	cookie := loginAndGetCookie(t, s, "admin", "correct horse")

	content := "aaaaaaaaaa" // 10 字节
	doMultipartUpload(t, s, cookie, "", "待删除.txt", content)
	drainQueue(t, s)
	deleted := mustFindFileByName(t, s, cookie, "待删除.txt")
	doAdminRequest(t, s, s.handleDeleteFile, "DELETE", "/api/v1/files/{id}", cookie, "", strconv.FormatUint(deleted.ID, 10))

	rec := doAdminRequest(t, s, s.handleAdminOverview, "GET", "/api/v1/admin/overview", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got := decodeOverview(t, rec)

	if got.Files.Total != 0 {
		t.Errorf("files.total = %d, want 0 (deleted file must not count as active storage)", got.Files.Total)
	}
	if got.Storage.LogicalBytes != 0 {
		t.Errorf("storage.logicalBytes = %d, want 0", got.Storage.LogicalBytes)
	}
	want := overviewTrashResponse{ItemCount: 1, Bytes: uint64(len(content))}
	if got.Trash != want {
		t.Fatalf("trash = %+v, want %+v", got.Trash, want)
	}
}
