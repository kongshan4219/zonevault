package devices

import (
	"path/filepath"
	"testing"

	"zonevault/internal/storage"
)

func TestRegisterDeviceSucceedsAndComputesOKStatus(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)

	d, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID})
	if devErr != nil {
		t.Fatalf("RegisterDevice: %v", devErr)
	}
	if d.DeviceID != deviceID || d.DevicePath != "/dev/sda" {
		t.Errorf("d = %+v", d)
	}
	if d.Model == nil || *d.Model != "HSH721414ALN6M0" {
		t.Errorf("Model = %v, want HSH721414ALN6M0", d.Model)
	}
	if d.Status != storage.StatusOK {
		t.Errorf("Status = %s, want %s", d.Status, storage.StatusOK)
	}
	if !d.RegisteredAt.Equal(epoch) {
		t.Errorf("RegisteredAt = %v, want %v", d.RegisteredAt, epoch)
	}
	if n := countRows(t, db, prefix); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
}

func TestRegisterDeviceRejectsNonHostManaged(t *testing.T) {
	db, prefix := newFixture(t)
	root := t.TempDir()
	writeFakeDevice(t, root, fakeDevice{name: "sdb", zoned: "none", size: "125034840", model: "SSD", serial: "SER1"})
	sc := &storage.Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "")}
	s := newTestService(db, prefix, sc)

	_, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sdb", DeviceID: "SER1"})
	if devErr == nil || devErr.Code != CodeNotHostManaged {
		t.Fatalf("devErr = %v, want %s", devErr, CodeNotHostManaged)
	}
	if n := countRows(t, db, prefix); n != 0 {
		t.Fatalf("rows = %d, want 0 (rejected registration must not insert)", n)
	}
}

func TestRegisterDeviceRejectsWhenDeviceIDUnavailable(t *testing.T) {
	db, prefix := newFixture(t)
	root := t.TempDir()
	// host-managed 但没有 wwid 也没有 serial:3.1 节"两者都取不到时拒绝登记"。
	writeFakeDevice(t, root, fakeDevice{name: "sda", zoned: "host-managed", size: "1000"})
	sc := &storage.Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "")}
	s := newTestService(db, prefix, sc)

	_, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: "whatever-the-client-remembered"})
	if devErr == nil || devErr.Code != CodeDeviceIDUnavailable {
		t.Fatalf("devErr = %v, want %s", devErr, CodeDeviceIDUnavailable)
	}
}

func TestRegisterDeviceRejectsIdentityMismatch(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)

	_, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: "not-the-real-id"})
	if devErr == nil || devErr.Code != CodeDeviceIdentityMismatch {
		t.Fatalf("devErr = %v, want %s", devErr, CodeDeviceIdentityMismatch)
	}
	if n := countRows(t, db, prefix); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
	_ = deviceID
}

func TestRegisterDeviceRejectsUnknownPath(t *testing.T) {
	db, prefix := newFixture(t)
	sc, _ := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)

	_, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/does-not-exist", DeviceID: "x"})
	if devErr == nil || devErr.Code != CodeDeviceNotFound {
		t.Fatalf("devErr = %v, want %s", devErr, CodeDeviceNotFound)
	}
}

func TestRegisterDeviceRejectsEmptyFields(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestService(db, prefix, &storage.Scanner{})
	cases := []RegisterParams{
		{DevicePath: "", DeviceID: "x"},
		{DevicePath: "/dev/sda", DeviceID: ""},
		{DevicePath: "  ", DeviceID: "  "},
	}
	for _, p := range cases {
		if _, devErr := s.RegisterDevice(testCtx(t), p); devErr == nil || devErr.Code != CodeInvalidRequest {
			t.Errorf("params=%+v: devErr = %v, want %s", p, devErr, CodeInvalidRequest)
		}
	}
}

func TestRegisterDeviceRejectsDuplicateDeviceID(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)

	if _, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID}); devErr != nil {
		t.Fatalf("first RegisterDevice: %v", devErr)
	}
	_, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID})
	if devErr == nil || devErr.Code != CodeDeviceAlreadyRegistered {
		t.Fatalf("devErr = %v, want %s", devErr, CodeDeviceAlreadyRegistered)
	}
	if n := countRows(t, db, prefix); n != 1 {
		t.Fatalf("rows = %d, want 1 (duplicate must not insert a second row)", n)
	}
}

func TestListDevicesComputesRealTimeStatus(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)
	if _, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID}); devErr != nil {
		t.Fatalf("RegisterDevice: %v", devErr)
	}

	items, devErr := s.ListDevices(testCtx(t))
	if devErr != nil {
		t.Fatalf("ListDevices: %v", devErr)
	}
	if len(items) != 1 || items[0].Status != storage.StatusOK {
		t.Fatalf("items = %+v, want 1 item with status ok", items)
	}
	if items[0].DevicePath != "/dev/sda" {
		t.Errorf("DevicePath = %q, want the DB-stored /dev/sda", items[0].DevicePath)
	}

	// 换一个探测不到任何设备的 Scanner(模拟设备被拔出):status 应该实时
	// 变成 missing,但 DevicePath 展示的仍然是登记时存的那个值(3.2/3.3 节)。
	s2 := newTestService(db, prefix, &storage.Scanner{SysBlockRoot: t.TempDir()})
	items2, devErr := s2.ListDevices(testCtx(t))
	if devErr != nil {
		t.Fatalf("ListDevices (missing scanner): %v", devErr)
	}
	if len(items2) != 1 || items2[0].Status != storage.StatusMissing {
		t.Fatalf("items2 = %+v, want status missing", items2)
	}
	if items2[0].DevicePath != "/dev/sda" {
		t.Errorf("DevicePath after going missing = %q, want unchanged /dev/sda", items2[0].DevicePath)
	}
}

func TestGetDeviceReturnsDetailWithChecks(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)
	d, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID})
	if devErr != nil {
		t.Fatalf("RegisterDevice: %v", devErr)
	}

	detail, devErr := s.GetDevice(testCtx(t), d.ID)
	if devErr != nil {
		t.Fatalf("GetDevice: %v", devErr)
	}
	if detail.Status != storage.StatusOK {
		t.Errorf("Status = %s, want %s", detail.Status, storage.StatusOK)
	}
	if detail.MountPoint == nil || filepath.Base(*detail.MountPoint) == "" {
		t.Errorf("MountPoint = %v", detail.MountPoint)
	}
	if detail.Checks.Mounted.OK == nil || !*detail.Checks.Mounted.OK {
		t.Errorf("Checks.Mounted = %+v, want OK=true", detail.Checks.Mounted)
	}
	if detail.Checks.Writable.OK == nil || !*detail.Checks.Writable.OK {
		t.Errorf("Checks.Writable = %+v, want OK=true", detail.Checks.Writable)
	}
}

func TestGetDeviceNotFoundForUnknownID(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestService(db, prefix, &storage.Scanner{})
	_, devErr := s.GetDevice(testCtx(t), 999999)
	if devErr == nil || devErr.Code != CodeDeviceNotFound {
		t.Fatalf("devErr = %v, want %s", devErr, CodeDeviceNotFound)
	}
}

func TestUnregisterDeviceDeletesRow(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)
	d, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID})
	if devErr != nil {
		t.Fatalf("RegisterDevice: %v", devErr)
	}

	if devErr := s.UnregisterDevice(testCtx(t), d.ID); devErr != nil {
		t.Fatalf("UnregisterDevice: %v", devErr)
	}
	if n := countRows(t, db, prefix); n != 0 {
		t.Fatalf("rows = %d, want 0 after unregister", n)
	}

	// 取消登记后可以用同一个 deviceId 重新登记(3.7 节)。
	if _, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID}); devErr != nil {
		t.Fatalf("re-register after unregister: %v", devErr)
	}
}

func TestUnregisterDeviceNotFoundForUnknownID(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestService(db, prefix, &storage.Scanner{})
	devErr := s.UnregisterDevice(testCtx(t), 999999)
	if devErr == nil || devErr.Code != CodeDeviceNotFound {
		t.Fatalf("devErr = %v, want %s", devErr, CodeDeviceNotFound)
	}
}
