package storage

import (
	"errors"
	"testing"
)

func TestProbeHMSMRDeviceReadsAllFields(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{
		name: "sda", zoned: "host-managed", size: "27344764928",
		model: "HSH721414ALN6M0 ", vendor: "ATA     ", serial: "VFG45YYC",
		deviceWWID: "naa.5000cca274c1e7e1",
		nrZones:    "52156", chunkSectors: "524288", maxOpenZones: "128", logicalBlock: "4096",
	})
	mountsPath := writeMounts(t, "/dev/sda /mnt/smr/sda zonefs rw,noatime 0 0\n")

	s := &Scanner{SysBlockRoot: root, ProcMountsPath: mountsPath}
	res, err := s.Probe("/dev/sda")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if res.Type != TypeHMSMR {
		t.Errorf("Type = %s, want %s", res.Type, TypeHMSMR)
	}
	if res.DeviceID != "naa.5000cca274c1e7e1" {
		t.Errorf("DeviceID = %q", res.DeviceID)
	}
	if res.Serial != "VFG45YYC" {
		t.Errorf("Serial = %q", res.Serial)
	}
	if res.Model != "HSH721414ALN6M0" || res.Vendor != "ATA" {
		t.Errorf("Model/Vendor = %q/%q, want trimmed", res.Model, res.Vendor)
	}
	if want := uint64(524288) * 512; res.ZoneSizeBytes != want {
		t.Errorf("ZoneSizeBytes = %d, want %d", res.ZoneSizeBytes, want)
	}
	if res.NrZones != 52156 || res.MaxOpenZones != 128 || res.LogicalBlockSize != 4096 {
		t.Errorf("zone fields = %+v", res)
	}
	if res.MountPoint == nil || *res.MountPoint != "/mnt/smr/sda" {
		t.Errorf("MountPoint = %v, want /mnt/smr/sda", res.MountPoint)
	}
}

func TestProbeNonHostManagedDeviceZeroesZoneFieldsButKeepsIdentity(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{
		name: "sdb", zoned: "none", size: "125034840",
		model: "SSD", serial: "613E76420101", deviceWWID: "t10.ATA     SSD",
		logicalBlock: "512",
	})
	s := &Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "")}

	res, err := s.Probe("/dev/sdb")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if res.Type != TypeSATA {
		t.Errorf("Type = %s, want %s", res.Type, TypeSATA)
	}
	if res.ZoneSizeBytes != 0 || res.NrZones != 0 || res.MaxOpenZones != 0 {
		t.Errorf("zone fields should be zero for non-hm-smr, got %+v", res)
	}
	if res.LogicalBlockSize != 512 {
		t.Errorf("LogicalBlockSize = %d, want 512 (not a zone-related field)", res.LogicalBlockSize)
	}
	if res.Model != "SSD" || res.DeviceID == "" {
		t.Errorf("identity fields should still be populated, got %+v", res)
	}
	if res.MountPoint != nil {
		t.Errorf("MountPoint = %v, want nil (not mounted)", res.MountPoint)
	}
}

func TestProbeUnknownPathReturnsErrDeviceNotFound(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda", zoned: "host-managed"})
	s := &Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "")}

	if _, err := s.Probe("/dev/sdzzz"); !errors.Is(err, ErrDeviceNotFound) {
		t.Errorf("err = %v, want ErrDeviceNotFound", err)
	}
	if _, err := s.Probe("not-a-dev-path"); !errors.Is(err, ErrDeviceNotFound) {
		t.Errorf("err = %v, want ErrDeviceNotFound for malformed path", err)
	}
}

func TestProbeRejectsPartitionsAndSkippedNames(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda1", isPartition: true, zoned: "host-managed"})
	writeFakeDevice(t, root, fakeBlockDevice{name: "loop0", zoned: "none"})
	s := &Scanner{SysBlockRoot: root, ProcMountsPath: writeMounts(t, "")}

	if _, err := s.Probe("/dev/sda1"); !errors.Is(err, ErrDeviceNotFound) {
		t.Errorf("probing a partition: err = %v, want ErrDeviceNotFound", err)
	}
	if _, err := s.Probe("/dev/loop0"); !errors.Is(err, ErrDeviceNotFound) {
		t.Errorf("probing a skipped-prefix name: err = %v, want ErrDeviceNotFound", err)
	}
}

func TestResolveDeviceIDPrefersDeviceWWIDThenTopLevelThenSerial(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "with-device-wwid", deviceWWID: "naa.aaa", topLevelWWID: "should-not-be-used", serial: "should-not-be-used-either"})
	writeFakeDevice(t, root, fakeBlockDevice{name: "with-top-level-wwid", topLevelWWID: "nvme.bbb", serial: "should-not-be-used"})
	writeFakeDevice(t, root, fakeBlockDevice{name: "with-serial-only", serial: "SERIAL123"})
	writeFakeDevice(t, root, fakeBlockDevice{name: "with-nothing"})

	s := &Scanner{SysBlockRoot: root}
	cases := []struct {
		name string
		want string
	}{
		{"with-device-wwid", "naa.aaa"},
		{"with-top-level-wwid", "nvme.bbb"},
		{"with-serial-only", "SERIAL123"},
		{"with-nothing", ""},
	}
	for _, c := range cases {
		got := s.resolveDeviceID(c.name, root+"/"+c.name)
		if got != c.want {
			t.Errorf("resolveDeviceID(%s) = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestResolveSerialFallsBackToVPDPage80(t *testing.T) {
	root := t.TempDir()
	// VPD page 0x80: 4 字节头部(byte[1]=0x80,byte[2:4]=长度),之后是
	// ASCII 可打印的序列号。
	vpd := []byte{0x00, 0x80, 0x00, 0x08, 'V', 'F', 'G', '4', '5', 'Y', 'Y', 'D'}
	writeFakeDevice(t, root, fakeBlockDevice{name: "sde", vpdPG80: vpd})
	s := &Scanner{SysBlockRoot: root}

	got := s.resolveSerial(root + "/sde")
	if got != "VFG45YYD" {
		t.Errorf("resolveSerial via VPD = %q, want VFG45YYD", got)
	}
}

func TestResolveSerialRejectsMalformedOrNonPrintableVPD(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "bad1", vpdPG80: []byte{0x00, 0x81, 0x00, 0x02, 'A', 'B'}})   // byte[1] != 0x80
	writeFakeDevice(t, root, fakeBlockDevice{name: "bad2", vpdPG80: []byte{0x00, 0x80, 0x00, 0x02, 0x01, 0x02}}) // non-printable
	writeFakeDevice(t, root, fakeBlockDevice{name: "bad3", vpdPG80: []byte{0x00, 0x80}})                         // too short

	s := &Scanner{SysBlockRoot: root}
	for _, name := range []string{"bad1", "bad2", "bad3"} {
		if got := s.resolveSerial(root + "/" + name); got != "" {
			t.Errorf("resolveSerial(%s) = %q, want empty", name, got)
		}
	}
}
