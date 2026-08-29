package devices

import (
	"testing"

	"zonevault/internal/storage"
)

func TestScanDevicesMarksRegisteredByDeviceIDNotPath(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	// 追加一块非 hm-smr 设备,确认它也出现在结果里(§1 决策 4:全部非分区
	// 整盘都列出来,不只是 host-managed)。
	writeFakeDevice(t, sc.SysBlockRoot, fakeDevice{name: "sdb", zoned: "none", size: "125034840", model: "SSD"})

	s := newTestService(db, prefix, sc)
	items, devErr := s.ScanDevices(testCtx(t))
	if devErr != nil {
		t.Fatalf("ScanDevices: %v", devErr)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2, items=%+v", len(items), items)
	}
	byPath := map[string]ScanResultItem{}
	for _, it := range items {
		byPath[it.DevicePath] = it
	}
	if byPath["/dev/sda"].Registered {
		t.Error("sda should not be registered yet")
	}
	if byPath["/dev/sdb"].Type != storage.TypeSATA {
		t.Errorf("sdb.Type = %s, want sata", byPath["/dev/sdb"].Type)
	}

	if _, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID}); devErr != nil {
		t.Fatalf("RegisterDevice: %v", devErr)
	}

	items, devErr = s.ScanDevices(testCtx(t))
	if devErr != nil {
		t.Fatalf("ScanDevices after register: %v", devErr)
	}
	byPath = map[string]ScanResultItem{}
	for _, it := range items {
		byPath[it.DevicePath] = it
	}
	if !byPath["/dev/sda"].Registered {
		t.Error("sda should be registered after RegisterDevice")
	}
}

func TestScanDevicesEmptyWhenSysBlockRootMissing(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestService(db, prefix, &storage.Scanner{SysBlockRoot: "/nonexistent"})
	items, devErr := s.ScanDevices(testCtx(t))
	if devErr != nil {
		t.Fatalf("ScanDevices: %v", devErr)
	}
	if len(items) != 0 {
		t.Fatalf("len(items) = %d, want 0", len(items))
	}
}

func TestProbeDeviceRejectsEmptyPath(t *testing.T) {
	db, prefix := newFixture(t)
	s := newTestService(db, prefix, &storage.Scanner{})
	_, devErr := s.ProbeDevice(testCtx(t), "   ")
	if devErr == nil || devErr.Code != CodeInvalidRequest {
		t.Fatalf("devErr = %v, want %s", devErr, CodeInvalidRequest)
	}
}

func TestProbeDeviceNotFoundForUnknownPath(t *testing.T) {
	db, prefix := newFixture(t)
	sc, _ := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)
	_, devErr := s.ProbeDevice(testCtx(t), "/dev/does-not-exist")
	if devErr == nil || devErr.Code != CodeDeviceNotFound {
		t.Fatalf("devErr = %v, want %s", devErr, CodeDeviceNotFound)
	}
}

func TestProbeDeviceReturnsRegisteredFlag(t *testing.T) {
	db, prefix := newFixture(t)
	sc, deviceID := newRegisterableSDA(t)
	s := newTestService(db, prefix, sc)

	before, devErr := s.ProbeDevice(testCtx(t), "/dev/sda")
	if devErr != nil {
		t.Fatalf("ProbeDevice: %v", devErr)
	}
	if before.Registered {
		t.Error("Registered should be false before registration")
	}
	if before.DeviceID != deviceID {
		t.Errorf("DeviceID = %q, want %q", before.DeviceID, deviceID)
	}

	if _, devErr := s.RegisterDevice(testCtx(t), RegisterParams{DevicePath: "/dev/sda", DeviceID: deviceID}); devErr != nil {
		t.Fatalf("RegisterDevice: %v", devErr)
	}
	after, devErr := s.ProbeDevice(testCtx(t), "/dev/sda")
	if devErr != nil {
		t.Fatalf("ProbeDevice after register: %v", devErr)
	}
	if !after.Registered {
		t.Error("Registered should be true after registration")
	}
}
