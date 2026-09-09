package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/auth"
	"zonevault/internal/devices"
	"zonevault/internal/files"
	"zonevault/internal/messages"
	"zonevault/internal/migrate"
	"zonevault/internal/s3"
	"zonevault/internal/s3sync"
	"zonevault/internal/storage"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

// setupDevicesTable 和 auth_handlers_test.go 的 createUsersAndSessions 是
// 同一个思路:用真实的 0005_devices.up.sql 建出这个 fixture 专属的
// zvtest_<pid>_<n>_devices 表。
func setupDevicesTable(t *testing.T, prefix string) {
	t.Helper()
	db := testDB(t)
	source, err := migrate.EmbeddedSource()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	var m migrate.Migration
	var found bool
	for _, cand := range source {
		if cand.Name == "devices" {
			m, found = cand, true
			break
		}
	}
	if !found {
		t.Fatalf("embedded migration %q not found", "devices")
	}
	ddl := strings.ReplaceAll(m.SQL, "`devices`", "`"+prefix+"devices`")
	if !strings.Contains(ddl, "`"+prefix+"devices`") {
		t.Fatalf("could not point the devices migration at %sdevices", prefix)
	}
	if _, err := db.ExecContext(testCtx(t), ddl); err != nil {
		t.Fatalf("apply devices migration against %sdevices: %v", prefix, err)
	}

	var idsToUUID migrate.Migration
	var idsToUUIDFound bool
	for _, cand := range source {
		if cand.Name == "devices_ids_to_uuid" {
			idsToUUID, idsToUUIDFound = cand, true
			break
		}
	}
	if !idsToUUIDFound {
		t.Fatalf("embedded migration %q not found", "devices_ids_to_uuid")
	}
	idsToUUIDDDL := strings.ReplaceAll(stripBackfill(idsToUUID.SQL), "`devices`", "`"+prefix+"devices`")
	if _, err := db.ExecContext(testCtx(t), idsToUUIDDDL); err != nil {
		t.Fatalf("apply devices_ids_to_uuid migration against %sdevices: %v", prefix, err)
	}
	if _, err := db.ExecContext(testCtx(t), "ALTER TABLE `"+prefix+"devices` DROP COLUMN `id_old`"); err != nil {
		t.Fatalf("drop id_old from %sdevices: %v", prefix, err)
	}
}

// newDeviceFixture 扩展 newFixture:除了 users/sessions,再建一张这个 fixture
// 专属的 devices 表。
func newDeviceFixture(t *testing.T) (prefix string) {
	t.Helper()
	_, prefix = newFixture(t)
	setupDevicesTable(t, prefix)
	return prefix
}

func newDeviceTestServer(prefix string, sc *storage.Scanner) *Server {
	db := testDBHandle
	return &Server{
		Auth: &auth.Service{
			DB:            db,
			UsersTable:    prefix + "users",
			SessionsTable: prefix + "sessions",
			Now:           func() time.Time { return epoch },
		},
		Devices: &devices.Service{
			DB:           db,
			DevicesTable: prefix + "devices",
			Storage:      sc,
			Now:          func() time.Time { return epoch },
		},
	}
}

// ---- 合成 sysfs/mounts 树的 helper,和 internal/storage、internal/devices
// 测试同一个思路,这里再独立写一份最小实现(AGENTS.md §6 附近的注释解释过
// 这类 fixture helper 故意按包各自重复,不跨包共用未导出符号)。----

type fakeDevice struct {
	name         string
	zoned        string
	size         string
	model        string
	vendor       string
	serial       string
	deviceWWID   string
	nrZones      string
	chunkSectors string
	maxOpenZones string
	logicalBlock string
}

func writeFakeDevice(t *testing.T, root string, d fakeDevice) {
	t.Helper()
	dir := filepath.Join(root, d.name)
	deviceDir := filepath.Join(dir, "device")
	queueDir := filepath.Join(dir, "queue")
	for _, p := range []string{deviceDir, queueDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	write := func(path, content string) {
		if content == "" {
			return
		}
		if err := os.WriteFile(path, []byte(content+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	write(filepath.Join(queueDir, "zoned"), d.zoned)
	write(filepath.Join(dir, "size"), d.size)
	write(filepath.Join(deviceDir, "model"), d.model)
	write(filepath.Join(deviceDir, "vendor"), d.vendor)
	write(filepath.Join(deviceDir, "serial"), d.serial)
	write(filepath.Join(deviceDir, "wwid"), d.deviceWWID)
	write(filepath.Join(queueDir, "nr_zones"), d.nrZones)
	write(filepath.Join(queueDir, "chunk_sectors"), d.chunkSectors)
	write(filepath.Join(queueDir, "max_open_zones"), d.maxOpenZones)
	write(filepath.Join(queueDir, "logical_block_size"), d.logicalBlock)
}

func writeMountsFile(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "mounts")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write mounts: %v", err)
	}
	return path
}

// newRegisterableSDAScanner 搭建一个和真实验收盘同形状的最小可登记 HM-SMR
// 合成设备:host-managed、有 wwid、挂载在一个带 seq/ 的目录上,seq/ 下有一个
// 可写文件。返回 Scanner 和它的 deviceId。
func newRegisterableSDAScanner(t *testing.T) (*storage.Scanner, string) {
	t.Helper()
	root := t.TempDir()
	writeFakeDevice(t, root, fakeDevice{
		name: "sda", zoned: "host-managed", size: "27344764928",
		model: "HSH721414ALN6M0", vendor: "ATA", serial: "VFG45YYC",
		deviceWWID: "naa.5000cca274c1e7e1",
		nrZones:    "52156", chunkSectors: "524288", maxOpenZones: "128", logicalBlock: "4096",
	})
	mountDir := t.TempDir()
	seqDir := filepath.Join(mountDir, "seq")
	if err := os.MkdirAll(seqDir, 0o755); err != nil {
		t.Fatalf("mkdir seq: %v", err)
	}
	if err := os.WriteFile(filepath.Join(seqDir, "0"), nil, 0o644); err != nil {
		t.Fatalf("write seq/0: %v", err)
	}
	mountsPath := writeMountsFile(t, "/dev/sda "+mountDir+" zonefs rw 0 0\n")
	return &storage.Scanner{SysBlockRoot: root, ProcMountsPath: mountsPath}, "naa.5000cca274c1e7e1"
}

func doDeviceRequest(t *testing.T, s *Server, handler http.HandlerFunc, method, path string, cookie *http.Cookie, body string, pathID string) *httptest.ResponseRecorder {
	t.Helper()
	return doAdminRequest(t, s, handler, method, path, cookie, body, pathID)
}

func TestDeviceEndpointsRejectMissingSession(t *testing.T) {
	prefix := newDeviceFixture(t)
	s := newDeviceTestServer(prefix, &storage.Scanner{})

	rec := doDeviceRequest(t, s, s.handleListDevices, "GET", "/api/v1/admin/devices", nil, "", "")
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestDeviceEndpointsRejectNonAdminSession(t *testing.T) {
	prefix := newDeviceFixture(t)
	db := testDBHandle
	insertUser(t, db, prefix, "member", "correct horse")
	s := newDeviceTestServer(prefix, &storage.Scanner{})
	cookie := loginAndGetCookie(t, s, "member", "correct horse")

	rec := doDeviceRequest(t, s, s.handleScanDevices, "GET", "/api/v1/admin/devices/scan", cookie, "", "")
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != auth.CodeForbidden {
		t.Errorf("code = %s, want %s", env.Error.Code, auth.CodeForbidden)
	}
}

func adminCookie(t *testing.T, s *Server, prefix string) *http.Cookie {
	t.Helper()
	db := testDBHandle
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	return loginAndGetCookie(t, s, "admin", "correct horse")
}

func installFakeMkzonefsForHTTPTest(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mkzonefs"), nil, 0o755); err != nil {
		t.Fatalf("write fake mkzonefs: %v", err)
	}
	t.Setenv("PATH", dir)
}

// TestHandleFormatDeviceCoversConfirmedResponseTable 覆盖切片 07 §4.2 的
// 每一种错误码和成功响应。Scanner 的 RunCommand 始终是假的;即使成功分支
// 也不会启动 mkzonefs 或接触任何真实块设备。
func TestHandleFormatDeviceCoversConfirmedResponseTable(t *testing.T) {
	prefix := newDeviceFixture(t)
	db := testDBHandle
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	insertUser(t, db, prefix, "operator", "correct horse", withAdmin())

	sc, deviceID := newRegisterableSDAScanner(t)
	s := newDeviceTestServer(prefix, sc)
	admin := loginAndGetCookie(t, s, "admin", "correct horse")
	operator := loginAndGetCookie(t, s, "operator", "correct horse")
	d, devErr := s.Devices.RegisterDevice(testCtx(t), devices.RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID})
	if devErr != nil {
		t.Fatalf("RegisterDevice: %v", devErr)
	}
	id := d.ID.String()

	assertError := func(rec *httptest.ResponseRecorder, wantStatus int, wantCode string) errorEnvelope {
		t.Helper()
		if rec.Code != wantStatus {
			t.Fatalf("status = %d, want %d, body = %s", rec.Code, wantStatus, rec.Body.String())
		}
		env := decodeError(t, rec)
		if env.Error.Code != wantCode {
			t.Fatalf("code = %s, want %s", env.Error.Code, wantCode)
		}
		return env
	}

	assertError(doDeviceRequest(t, s, s.handleFormatDevice, "POST", "/api/v1/admin/devices/{id}/format", nil, `{"label":"archive"}`, id), http.StatusUnauthorized, auth.CodeNotAuthenticated)
	forbidden := assertError(doDeviceRequest(t, s, s.handleFormatDevice, "POST", "/api/v1/admin/devices/{id}/format", operator, `{"label":"archive"}`, id), http.StatusForbidden, auth.CodeForbidden)
	if forbidden.Error.Message != "只有超级管理员能执行此操作" {
		t.Errorf("forbidden message = %q", forbidden.Error.Message)
	}
	assertError(doDeviceRequest(t, s, s.handleFormatDevice, "POST", "/api/v1/admin/devices/{id}/format", admin, `{not json`, id), http.StatusBadRequest, devices.CodeInvalidRequest)
	assertError(doDeviceRequest(t, s, s.handleFormatDevice, "POST", "/api/v1/admin/devices/{id}/format", admin, `{"label":"archive"}`, uuid.New().String()), http.StatusNotFound, devices.CodeDeviceNotFound)
	assertError(doDeviceRequest(t, s, s.handleFormatDevice, "POST", "/api/v1/admin/devices/{id}/format", admin, `{"label":"archive"}`, id), http.StatusConflict, devices.CodeDeviceNotEligibleForFormat)

	// 从这里开始模拟设备处于未挂载状态;PATH 里的文件只是让 LookPath 通过,
	// 真正执行仍只会进入下方注入的假函数。
	sc.ProcMountsPath = writeMountsFile(t, "")
	t.Setenv("PATH", t.TempDir())
	assertError(doDeviceRequest(t, s, s.handleFormatDevice, "POST", "/api/v1/admin/devices/{id}/format", admin, `{"label":"archive"}`, id), http.StatusInternalServerError, devices.CodeMkzonefsNotFound)

	installFakeMkzonefsForHTTPTest(t)
	sc.RunCommand = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("mkzonefs: synthetic failure"), errors.New("synthetic exit status")
	}
	failed := assertError(doDeviceRequest(t, s, s.handleFormatDevice, "POST", "/api/v1/admin/devices/{id}/format", admin, `{"label":"archive"}`, id), http.StatusInternalServerError, devices.CodeFormatFailed)
	if failed.Error.Message != "mkzonefs: synthetic failure" {
		t.Errorf("format failure message = %q", failed.Error.Message)
	}

	sc.RunCommand = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }
	success := doDeviceRequest(t, s, s.handleFormatDevice, "POST", "/api/v1/admin/devices/{id}/format", admin, `{"label":"archive"}`, id)
	if success.Code != http.StatusOK || strings.TrimSpace(success.Body.String()) != `{}` {
		t.Fatalf("success = status %d body %q, want 200 {}", success.Code, success.Body.String())
	}

	broken := &Server{
		Auth: s.Auth,
		Devices: &devices.Service{
			Storage: sc,
		},
	}
	assertError(doDeviceRequest(t, broken, broken.handleFormatDevice, "POST", "/api/v1/admin/devices/{id}/format", admin, `{"label":"archive"}`, id), http.StatusInternalServerError, devices.CodeInternal)
}

func TestHandleScanDevicesReturnsItemsAndNeverErrors(t *testing.T) {
	prefix := newDeviceFixture(t)
	sc, _ := newRegisterableSDAScanner(t)
	writeFakeDevice(t, sc.SysBlockRoot, fakeDevice{name: "sdb", zoned: "none", size: "125034840", model: "SSD"})
	s := newDeviceTestServer(prefix, sc)
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleScanDevices, "GET", "/api/v1/admin/devices/scan", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body scanDevicesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Items) != 2 {
		t.Fatalf("items = %+v, want 2", body.Items)
	}
}

func TestHandleScanDevicesEmptySysBlockRootStillReturns200(t *testing.T) {
	prefix := newDeviceFixture(t)
	s := newDeviceTestServer(prefix, &storage.Scanner{SysBlockRoot: "/nonexistent"})
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleScanDevices, "GET", "/api/v1/admin/devices/scan", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200 even when /sys/class/block can't be listed", rec.Code)
	}
	var body scanDevicesResponse
	json.Unmarshal(rec.Body.Bytes(), &body)
	if len(body.Items) != 0 {
		t.Errorf("items = %+v, want empty", body.Items)
	}
}

func TestHandleProbeDeviceMissingQueryParam(t *testing.T) {
	prefix := newDeviceFixture(t)
	s := newDeviceTestServer(prefix, &storage.Scanner{})
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleProbeDevice, "GET", "/api/v1/admin/devices/probe", cookie, "", "")
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != devices.CodeInvalidRequest {
		t.Errorf("code = %s, want %s", env.Error.Code, devices.CodeInvalidRequest)
	}
}

func TestHandleProbeDeviceNotFound(t *testing.T) {
	prefix := newDeviceFixture(t)
	sc, _ := newRegisterableSDAScanner(t)
	s := newDeviceTestServer(prefix, sc)
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleProbeDevice, "GET", "/api/v1/admin/devices/probe?devicePath=/dev/does-not-exist", cookie, "", "")
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != devices.CodeDeviceNotFound {
		t.Errorf("code = %s, want %s", env.Error.Code, devices.CodeDeviceNotFound)
	}
}

func TestHandleProbeDeviceSucceeds(t *testing.T) {
	prefix := newDeviceFixture(t)
	sc, deviceID := newRegisterableSDAScanner(t)
	s := newDeviceTestServer(prefix, sc)
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleProbeDevice, "GET", "/api/v1/admin/devices/probe?devicePath=/dev/sda", cookie, "", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body probeDeviceResponse
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body.DeviceID != deviceID {
		t.Errorf("DeviceID = %q, want %q", body.DeviceID, deviceID)
	}
	if body.Type != "hm-smr" {
		t.Errorf("Type = %q, want hm-smr", body.Type)
	}
	if body.Registered {
		t.Error("Registered should be false before registration")
	}
}

func TestHandleRegisterDeviceSucceedsAndAppearsInList(t *testing.T) {
	prefix := newDeviceFixture(t)
	sc, deviceID := newRegisterableSDAScanner(t)
	s := newDeviceTestServer(prefix, sc)
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleRegisterDevice, "POST", "/api/v1/admin/devices", cookie,
		`{"devicePath":"/dev/sda","deviceId":"`+deviceID+`"}`, "")
	if rec.Code != 201 {
		t.Fatalf("status = %d, want 201, body = %s", rec.Code, rec.Body.String())
	}
	var created deviceResponse
	json.Unmarshal(rec.Body.Bytes(), &created)
	if created.DeviceID != deviceID || created.Status != "ok" {
		t.Errorf("created = %+v", created)
	}

	listRec := doDeviceRequest(t, s, s.handleListDevices, "GET", "/api/v1/admin/devices", cookie, "", "")
	var list listDevicesResponse
	json.Unmarshal(listRec.Body.Bytes(), &list)
	if len(list.Items) != 1 || list.Items[0].ID != created.ID {
		t.Fatalf("list = %+v, want the just-registered device", list)
	}
}

func TestHandleRegisterDeviceInvalidBody(t *testing.T) {
	prefix := newDeviceFixture(t)
	s := newDeviceTestServer(prefix, &storage.Scanner{})
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleRegisterDevice, "POST", "/api/v1/admin/devices", cookie, `{not json`, "")
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestHandleRegisterDeviceIdentityMismatch(t *testing.T) {
	prefix := newDeviceFixture(t)
	sc, _ := newRegisterableSDAScanner(t)
	s := newDeviceTestServer(prefix, sc)
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleRegisterDevice, "POST", "/api/v1/admin/devices", cookie,
		`{"devicePath":"/dev/sda","deviceId":"not-the-real-one"}`, "")
	if rec.Code != 409 {
		t.Fatalf("status = %d, want 409, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != devices.CodeDeviceIdentityMismatch {
		t.Errorf("code = %s, want %s", env.Error.Code, devices.CodeDeviceIdentityMismatch)
	}
}

func TestHandleRegisterDeviceNotHostManaged(t *testing.T) {
	prefix := newDeviceFixture(t)
	root := t.TempDir()
	writeFakeDevice(t, root, fakeDevice{name: "sdb", zoned: "none", size: "1000", serial: "SER1"})
	s := newDeviceTestServer(prefix, &storage.Scanner{SysBlockRoot: root, ProcMountsPath: writeMountsFile(t, "")})
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleRegisterDevice, "POST", "/api/v1/admin/devices", cookie,
		`{"devicePath":"/dev/sdb","deviceId":"SER1"}`, "")
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != devices.CodeNotHostManaged {
		t.Errorf("code = %s, want %s", env.Error.Code, devices.CodeNotHostManaged)
	}
}

func TestHandleRegisterDeviceAlreadyRegistered(t *testing.T) {
	prefix := newDeviceFixture(t)
	sc, deviceID := newRegisterableSDAScanner(t)
	s := newDeviceTestServer(prefix, sc)
	cookie := adminCookie(t, s, prefix)

	body := `{"devicePath":"/dev/sda","deviceId":"` + deviceID + `"}`
	rec := doDeviceRequest(t, s, s.handleRegisterDevice, "POST", "/api/v1/admin/devices", cookie, body, "")
	if rec.Code != 201 {
		t.Fatalf("first register: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	rec = doDeviceRequest(t, s, s.handleRegisterDevice, "POST", "/api/v1/admin/devices", cookie, body, "")
	if rec.Code != 409 {
		t.Fatalf("status = %d, want 409, body = %s", rec.Code, rec.Body.String())
	}
	if env := decodeError(t, rec); env.Error.Code != devices.CodeDeviceAlreadyRegistered {
		t.Errorf("code = %s, want %s", env.Error.Code, devices.CodeDeviceAlreadyRegistered)
	}
}

func TestHandleGetDeviceReturnsChecksAndUnregisterDeletesIt(t *testing.T) {
	prefix := newDeviceFixture(t)
	sc, deviceID := newRegisterableSDAScanner(t)
	s := newDeviceTestServer(prefix, sc)
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleRegisterDevice, "POST", "/api/v1/admin/devices", cookie,
		`{"devicePath":"/dev/sda","deviceId":"`+deviceID+`"}`, "")
	var created deviceResponse
	json.Unmarshal(rec.Body.Bytes(), &created)
	id := created.ID

	detailRec := doDeviceRequest(t, s, s.handleGetDevice, "GET", "/api/v1/admin/devices/{id}", cookie, "", id)
	if detailRec.Code != 200 {
		t.Fatalf("status = %d, body = %s", detailRec.Code, detailRec.Body.String())
	}
	var detail deviceDetailResponse
	json.Unmarshal(detailRec.Body.Bytes(), &detail)
	if detail.Status != "ok" {
		t.Errorf("Status = %s, want ok", detail.Status)
	}
	if detail.Checks.Mounted.OK == nil || !*detail.Checks.Mounted.OK {
		t.Errorf("Checks.Mounted = %+v, want OK=true", detail.Checks.Mounted)
	}
	if detail.Checks.Writable.OK == nil || !*detail.Checks.Writable.OK {
		t.Errorf("Checks.Writable = %+v, want OK=true", detail.Checks.Writable)
	}
	if detail.MountPoint == nil {
		t.Error("MountPoint should not be nil")
	}
	if detail.ServiceUID != os.Getuid() || detail.ServiceGID != os.Getgid() {
		t.Errorf("ServiceUID/GID = %d/%d, want %d/%d", detail.ServiceUID, detail.ServiceGID, os.Getuid(), os.Getgid())
	}

	unregRec := doDeviceRequest(t, s, s.handleUnregisterDevice, "DELETE", "/api/v1/admin/devices/{id}", cookie, "", id)
	if unregRec.Code != 200 {
		t.Fatalf("unregister: status = %d, body = %s", unregRec.Code, unregRec.Body.String())
	}

	afterRec := doDeviceRequest(t, s, s.handleGetDevice, "GET", "/api/v1/admin/devices/{id}", cookie, "", id)
	if afterRec.Code != 404 {
		t.Fatalf("get after unregister: status = %d, want 404", afterRec.Code)
	}
}

func TestHandleGetDeviceUnknownID(t *testing.T) {
	prefix := newDeviceFixture(t)
	s := newDeviceTestServer(prefix, &storage.Scanner{})
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleGetDevice, "GET", "/api/v1/admin/devices/{id}", cookie, "", uuid.New().String())
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if env := decodeError(t, rec); env.Error.Code != devices.CodeDeviceNotFound {
		t.Errorf("code = %s, want %s", env.Error.Code, devices.CodeDeviceNotFound)
	}
}

func TestHandleUnregisterDeviceUnknownID(t *testing.T) {
	prefix := newDeviceFixture(t)
	s := newDeviceTestServer(prefix, &storage.Scanner{})
	cookie := adminCookie(t, s, prefix)

	rec := doDeviceRequest(t, s, s.handleUnregisterDevice, "DELETE", "/api/v1/admin/devices/{id}", cookie, "", uuid.New().String())
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

// TestDeviceRoutesAreRegisteredOnTheRealMuxWithoutWildcardCollision 直接走
// NewMux 返回的真实 mux,确认 "scan"/"probe" 这两个字面量路径不会被
// "GET .../devices/{id}" 的通配符抢先匹配——Go 1.22+ ServeMux 的规则是同一
// 位置的字面量段优先于通配符段,但这条规则值得用真实的 mux 单独验证一次,
// 而不是只依赖直接调用 handler 的单元测试(那些测试根本不会经过路由匹配)。
func TestDeviceRoutesAreRegisteredOnTheRealMuxWithoutWildcardCollision(t *testing.T) {
	prefix := newDeviceFixture(t)
	db := testDBHandle
	insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
	sc, deviceID := newRegisterableSDAScanner(t)

	authSvc := &auth.Service{DB: db, UsersTable: prefix + "users", SessionsTable: prefix + "sessions", Now: func() time.Time { return epoch }}
	devicesSvc := &devices.Service{DB: db, DevicesTable: prefix + "devices", Storage: sc, Now: func() time.Time { return epoch }}
	mux := NewMux(authSvc, devicesSvc, &files.Service{}, &uploadcache.Service{}, &zonewrite.Service{}, &messages.Service{}, &s3.Service{}, &s3sync.Service{}, false)

	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"correct horse"}`))
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("login: status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	scanReq := httptest.NewRequest("GET", "/api/v1/admin/devices/scan", nil)
	scanReq.AddCookie(cookie)
	scanRec := httptest.NewRecorder()
	mux.ServeHTTP(scanRec, scanReq)
	if scanRec.Code != 200 {
		t.Fatalf("scan via real mux: status = %d, body = %s", scanRec.Code, scanRec.Body.String())
	}
	var scanBody scanDevicesResponse
	json.Unmarshal(scanRec.Body.Bytes(), &scanBody)
	if len(scanBody.Items) != 1 {
		t.Fatalf("scan via real mux returned %+v, want the synthetic sda (not swallowed by {id})", scanBody.Items)
	}

	probeReq := httptest.NewRequest("GET", "/api/v1/admin/devices/probe?devicePath=/dev/sda", nil)
	probeReq.AddCookie(cookie)
	probeRec := httptest.NewRecorder()
	mux.ServeHTTP(probeRec, probeReq)
	if probeRec.Code != 200 {
		t.Fatalf("probe via real mux: status = %d, body = %s", probeRec.Code, probeRec.Body.String())
	}
	var probeBody probeDeviceResponse
	json.Unmarshal(probeRec.Body.Bytes(), &probeBody)
	if probeBody.DeviceID != deviceID {
		t.Fatalf("probe via real mux returned deviceId=%q, want %q (route must not have hit handleGetDevice)", probeBody.DeviceID, deviceID)
	}

	registerReq := httptest.NewRequest("POST", "/api/v1/admin/devices", strings.NewReader(`{"devicePath":"/dev/sda","deviceId":"`+deviceID+`"}`))
	registerReq.AddCookie(cookie)
	registerRec := httptest.NewRecorder()
	mux.ServeHTTP(registerRec, registerReq)
	if registerRec.Code != 201 {
		t.Fatalf("register via real mux: status = %d, body = %s", registerRec.Code, registerRec.Body.String())
	}
	var created deviceResponse
	json.Unmarshal(registerRec.Body.Bytes(), &created)

	getReq := httptest.NewRequest("GET", "/api/v1/admin/devices/"+created.ID, nil)
	getReq.AddCookie(cookie)
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, getReq)
	if getRec.Code != 200 {
		t.Fatalf("get by id via real mux: status = %d, body = %s", getRec.Code, getRec.Body.String())
	}

	formatReq := httptest.NewRequest("POST", "/api/v1/admin/devices/"+created.ID+"/format", strings.NewReader(`{"label":"archive"}`))
	formatReq.AddCookie(cookie)
	formatRec := httptest.NewRecorder()
	mux.ServeHTTP(formatRec, formatReq)
	if formatRec.Code != http.StatusConflict {
		t.Fatalf("format via real mux: status = %d, body = %s", formatRec.Code, formatRec.Body.String())
	}
	if env := decodeError(t, formatRec); env.Error.Code != devices.CodeDeviceNotEligibleForFormat {
		t.Fatalf("format via real mux code = %s, want %s", env.Error.Code, devices.CodeDeviceNotEligibleForFormat)
	}

	deleteReq := httptest.NewRequest("DELETE", "/api/v1/admin/devices/"+created.ID, nil)
	deleteReq.AddCookie(cookie)
	deleteRec := httptest.NewRecorder()
	mux.ServeHTTP(deleteRec, deleteReq)
	if deleteRec.Code != 200 {
		t.Fatalf("delete via real mux: status = %d, body = %s", deleteRec.Code, deleteRec.Body.String())
	}
}
