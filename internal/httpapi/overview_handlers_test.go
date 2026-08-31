// 本文件测试 docs/slices/11-admin-dashboard.md §4 的 GET /api/v1/admin/overview。
// 复用 file_handlers_test.go 的 newFileTestServer(已经挂好 Files/UploadCache/
// ZoneWrite 和一台登记好、status=ok 的合成设备),只额外补上 s.Devices——
// newFileTestServer 本来就不需要它(那边的测试都不打 /admin/devices*/overview
// 接口)。
package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"zonevault/internal/auth"
	"zonevault/internal/devices"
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
	// newFileTestServer 登记的合成设备只有指向它的合成 sysfs/mounts 树的
	// scanner(挂在 s.ZoneWrite.Storage 上)才能探测成 status=ok;s.Devices
	// 必须复用同一个 scanner,不能留空默认成真实的 /sys/class/block。
	s.Devices = &devices.Service{DB: db, DevicesTable: prefix + "devices", Storage: s.ZoneWrite.Storage}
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
