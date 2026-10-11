package devices

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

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

// TestListDevicesShowsCurrentPathWhenDeviceRelocated 覆盖 3.2 节"设备找不到
// 时用作兜底展示"这句话的反面:设备换了盘符但仍然找得到时,展示的应该是
// 实时解析出的当前路径,不是登记时冻结的旧路径——这正是用 deviceId 而不是
// devicePath 做身份锚点要解决的场景(例如插拔顺序变化,同一块盘从 /dev/sda
// 变成了 /dev/sdc)。
func TestListDevicesShowsCurrentPathWhenDeviceRelocated(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)
	if _, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID}); devErr != nil {
		t.Fatalf("RegisterDevice: %v", devErr)
	}

	// 同一个 deviceId(wwid 不变),但这次合成的 sysfs 树里它挂在 "sdc" 名下,
	// 挂载点也换了目录——模拟一次真实的插拔顺序变化。
	root := t.TempDir()
	writeFakeDevice(t, root, fakeDevice{
		name: "sdc", zoned: "host-managed", size: "27344764928",
		model: "HSH721414ALN6M0", vendor: "ATA", serial: "VFG45YYC",
		deviceWWID: deviceID,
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
	relocatedScanner := &storage.Scanner{
		SysBlockRoot:   root,
		ProcMountsPath: writeMounts(t, "/dev/sdc "+mountDir+" zonefs rw 0 0\n"),
	}
	s2 := newTestService(db, prefix, relocatedScanner)

	items, devErr := s2.ListDevices(testCtx(t))
	if devErr != nil {
		t.Fatalf("ListDevices (relocated): %v", devErr)
	}
	if len(items) != 1 || items[0].Status != storage.StatusOK {
		t.Fatalf("items = %+v, want 1 item with status ok", items)
	}
	if items[0].DevicePath != "/dev/sdc" {
		t.Errorf("DevicePath = %q, want the relocated /dev/sdc, not the stale registration-time path", items[0].DevicePath)
	}

	detail, devErr := s2.GetDevice(testCtx(t), items[0].ID)
	if devErr != nil {
		t.Fatalf("GetDevice (relocated): %v", devErr)
	}
	if detail.DevicePath != "/dev/sdc" {
		t.Errorf("GetDevice DevicePath = %q, want the relocated /dev/sdc", detail.DevicePath)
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
	if detail.ServiceUID != os.Getuid() || detail.ServiceGID != os.Getgid() {
		t.Errorf("ServiceUID/GID = %d/%d, want %d/%d", detail.ServiceUID, detail.ServiceGID, os.Getuid(), os.Getgid())
	}
}

func TestGetDeviceNotFoundForUnknownID(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestService(db, prefix, &storage.Scanner{})
	_, devErr := s.GetDevice(testCtx(t), uuid.New())
	if devErr == nil || devErr.Code != CodeDeviceNotFound {
		t.Fatalf("devErr = %v, want %s", devErr, CodeDeviceNotFound)
	}
}

func TestUnregisterDeviceRetainsIdentity(t *testing.T) {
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
	if n := countRows(t, db, prefix); n != 1 {
		t.Fatalf("identity rows = %d, want 1 after unregister", n)
	}

	// 取消登记后可以用同一个 deviceId 重新登记(3.7 节)。
	if _, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID}); devErr != nil {
		t.Fatalf("re-register after unregister: %v", devErr)
	}
}

func TestUnregisterDeviceNotFoundForUnknownID(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestService(db, prefix, &storage.Scanner{})
	devErr := s.UnregisterDevice(testCtx(t), uuid.New())
	if devErr == nil || devErr.Code != CodeDeviceNotFound {
		t.Fatalf("devErr = %v, want %s", devErr, CodeDeviceNotFound)
	}
}

func TestReregisterReusesIdentityAndRefreshesMetadata(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)
	params := RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID}
	first, err := s.RegisterDevice(testCtx(t), params)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UnregisterDevice(testCtx(t), first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetDevice(testCtx(t), first.ID); err == nil || err.Code != CodeDeviceNotFound {
		t.Fatalf("inactive detail: %v", err)
	}
	if got, err := s.ListDevices(testCtx(t)); err != nil || len(got) != 0 {
		t.Fatalf("inactive list: %+v %v", got, err)
	}
	if _, ok, err := s.ActiveWritable(testCtx(t)); err != nil || ok {
		t.Fatalf("inactive writable: %v %v", ok, err)
	}
	if _, ok, err := s.MountPointOf(testCtx(t), first.ID); err != nil || ok {
		t.Fatalf("inactive mount: %v %v", ok, err)
	}
	if err := s.UnregisterDevice(testCtx(t), first.ID); err == nil || err.Code != CodeDeviceNotFound {
		t.Fatalf("second unregister: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sc.SysBlockRoot, "sda", "device", "model"), []byte("REFRESHED\n"), 0600); err != nil {
		t.Fatal(err)
	}
	type result struct {
		d   *RegisteredDevice
		err *Error
	}
	done := make(chan result, 2)
	ctx := testCtx(t)
	for i := 0; i < 2; i++ {
		go func() { d, err := s.RegisterDevice(ctx, params); done <- result{d, err} }()
	}
	successes := 0
	for i := 0; i < 2; i++ {
		r := <-done
		if r.err != nil {
			if r.err.Code != CodeDeviceAlreadyRegistered {
				t.Fatal(r.err)
			}
			continue
		}
		successes++
		if r.d.ID != first.ID || r.d.Model == nil || *r.d.Model != "REFRESHED" {
			t.Fatalf("reregister: %+v", r.d)
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent successes: %d", successes)
	}
}
