package storage

import (
	"os"
	"path/filepath"
	"testing"
)

const testDeviceID = "naa.5000cca274c1e7e1"

func newSDAScanner(t *testing.T, mountsContent string) (*Scanner, string) {
	t.Helper()
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda", zoned: "host-managed", deviceWWID: testDeviceID})
	return &Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, mountsContent)}, root
}

func TestCheckDeviceStatusMissingWhenDeviceIDNotFound(t *testing.T) {
	s, _ := newSDAScanner(t, "")
	res := s.CheckDeviceStatus("some-other-device-id", "/dev/sda")
	if res.Status != StatusMissing {
		t.Fatalf("Status = %s, want %s", res.Status, StatusMissing)
	}
	if res.DevicePath != "/dev/sda" {
		t.Errorf("DevicePath = %q, want the lastKnownPath fallback", res.DevicePath)
	}
	if res.MountPoint != nil {
		t.Errorf("MountPoint = %v, want nil", res.MountPoint)
	}
	for name, c := range map[string]CheckItem{"mounted": res.Checks.Mounted, "zonefs": res.Checks.Zonefs, "layout": res.Checks.Layout, "writable": res.Checks.Writable} {
		if c.OK != nil {
			t.Errorf("checks.%s.OK = %v, want nil (不适用)", name, *c.OK)
		}
	}
}

func TestCheckDeviceStatusUnmountedWhenNotInProcMounts(t *testing.T) {
	s, _ := newSDAScanner(t, "")
	res := s.CheckDeviceStatus(testDeviceID, "/dev/sda")
	if res.Status != StatusUnmounted {
		t.Fatalf("Status = %s, want %s", res.Status, StatusUnmounted)
	}
	if res.Checks.Mounted.OK == nil || *res.Checks.Mounted.OK != false {
		t.Errorf("checks.mounted = %+v, want OK=false", res.Checks.Mounted)
	}
	if res.Checks.Zonefs.OK != nil {
		t.Errorf("checks.zonefs.OK = %v, want nil (不适用)", *res.Checks.Zonefs.OK)
	}
}

func TestCheckDeviceStatusNotZonefsWhenFSTypeMismatches(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda", zoned: "host-managed", deviceWWID: testDeviceID})
	mountDir := t.TempDir()
	s := &Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "/dev/sda "+mountDir+" ext4 rw 0 0\n")}

	res := s.CheckDeviceStatus(testDeviceID, "/dev/sda")
	if res.Status != StatusNotZonefs {
		t.Fatalf("Status = %s, want %s", res.Status, StatusNotZonefs)
	}
	if res.MountPoint == nil || *res.MountPoint != mountDir {
		t.Errorf("MountPoint = %v, want %s", res.MountPoint, mountDir)
	}
	if res.Checks.Mounted.OK == nil || !*res.Checks.Mounted.OK {
		t.Errorf("checks.mounted should be OK=true, got %+v", res.Checks.Mounted)
	}
	if res.Checks.Zonefs.OK == nil || *res.Checks.Zonefs.OK {
		t.Errorf("checks.zonefs should be OK=false, got %+v", res.Checks.Zonefs)
	}
	if res.Checks.Layout.OK != nil {
		t.Errorf("checks.layout.OK = %v, want nil", *res.Checks.Layout.OK)
	}
}

func TestCheckDeviceStatusBadLayoutWhenSeqMissing(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda", zoned: "host-managed", deviceWWID: testDeviceID})
	mountDir := t.TempDir() // 空目录,没有 seq/
	s := &Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "/dev/sda "+mountDir+" zonefs rw 0 0\n")}

	res := s.CheckDeviceStatus(testDeviceID, "/dev/sda")
	if res.Status != StatusBadLayout {
		t.Fatalf("Status = %s, want %s", res.Status, StatusBadLayout)
	}
	if res.Checks.Zonefs.OK == nil || !*res.Checks.Zonefs.OK {
		t.Errorf("checks.zonefs should be OK=true, got %+v", res.Checks.Zonefs)
	}
	if res.Checks.Layout.OK == nil || *res.Checks.Layout.OK {
		t.Errorf("checks.layout should be OK=false, got %+v", res.Checks.Layout)
	}
	if res.Checks.Writable.OK != nil {
		t.Errorf("checks.writable.OK = %v, want nil", *res.Checks.Writable.OK)
	}
}

func TestCheckDeviceStatusBadLayoutWhenCnvIsNotADirectory(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda", zoned: "host-managed", deviceWWID: testDeviceID})
	mountDir := t.TempDir()
	mustMkdirAll(t, filepath.Join(mountDir, "seq"))
	if err := os.WriteFile(filepath.Join(mountDir, "cnv"), []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("write cnv file: %v", err)
	}
	s := &Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "/dev/sda "+mountDir+" zonefs rw 0 0\n")}

	res := s.CheckDeviceStatus(testDeviceID, "/dev/sda")
	if res.Status != StatusBadLayout {
		t.Fatalf("Status = %s, want %s", res.Status, StatusBadLayout)
	}
}

func TestCheckDeviceStatusOKAllowsCnvToBeAbsent(t *testing.T) {
	// zonefs 在全部 conventional zone 被文件系统元数据占用时省略 cnv/——
	// 3.3 节明确这不是"布局异常"。
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda", zoned: "host-managed", deviceWWID: testDeviceID})
	mountDir := t.TempDir()
	seqDir := filepath.Join(mountDir, "seq")
	mustMkdirAll(t, seqDir)
	writableFile := filepath.Join(seqDir, "0")
	if err := os.WriteFile(writableFile, nil, 0o644); err != nil {
		t.Fatalf("write seq/0: %v", err)
	}
	s := &Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "/dev/sda "+mountDir+" zonefs rw 0 0\n")}

	res := s.CheckDeviceStatus(testDeviceID, "/dev/sda")
	if res.Status != StatusOK {
		t.Fatalf("Status = %s, want %s (checks=%+v)", res.Status, StatusOK, res.Checks)
	}
	if res.Checks.Writable.OK == nil || !*res.Checks.Writable.OK {
		t.Errorf("checks.writable should be OK=true, got %+v", res.Checks.Writable)
	}
}

func TestCheckDeviceStatusNotWritableWhenNoWritableSeqFile(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda", zoned: "host-managed", deviceWWID: testDeviceID})
	mountDir := t.TempDir()
	seqDir := filepath.Join(mountDir, "seq")
	mustMkdirAll(t, seqDir)
	roFile := filepath.Join(seqDir, "0")
	if err := os.WriteFile(roFile, nil, 0o444); err != nil {
		t.Fatalf("write seq/0: %v", err)
	}
	t.Cleanup(func() { os.Chmod(roFile, 0o644) })
	s := &Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "/dev/sda "+mountDir+" zonefs rw 0 0\n")}

	res := s.CheckDeviceStatus(testDeviceID, "/dev/sda")
	if res.Status != StatusNotWritable {
		t.Fatalf("Status = %s, want %s", res.Status, StatusNotWritable)
	}
	if res.Checks.Writable.OK == nil || *res.Checks.Writable.OK {
		t.Errorf("checks.writable should be OK=false, got %+v", res.Checks.Writable)
	}
}

func TestCheckDeviceStatusWritableIgnoresSubdirectoriesUnderSeq(t *testing.T) {
	// seq/ 下混进一个子目录不应该被当成"可写文件"计入判断——只看常规文件。
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda", zoned: "host-managed", deviceWWID: testDeviceID})
	mountDir := t.TempDir()
	seqDir := filepath.Join(mountDir, "seq")
	mustMkdirAll(t, filepath.Join(seqDir, "a-subdir"))
	s := &Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "/dev/sda "+mountDir+" zonefs rw 0 0\n")}

	res := s.CheckDeviceStatus(testDeviceID, "/dev/sda")
	if res.Status != StatusNotWritable {
		t.Fatalf("Status = %s, want %s", res.Status, StatusNotWritable)
	}
}
