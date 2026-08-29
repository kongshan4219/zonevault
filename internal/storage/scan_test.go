package storage

import (
	"testing"
)

func TestScanListsNonPartitionWholeDisksOnly(t *testing.T) {
	root := t.TempDir()
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda", zoned: "host-managed", size: "27344764928", model: "HSH721414ALN6M0 ", vendor: "ATA", serial: "VFG45YYC", deviceWWID: "naa.5000cca274c1e7e1"})
	writeFakeDevice(t, root, fakeBlockDevice{name: "sdb", zoned: "none", size: "125034840", model: "SSD", serial: "613E76420101"})
	writeFakeDevice(t, root, fakeBlockDevice{name: "nvme0n1", zoned: "none", size: "31266968", model: "INTEL MEMPEK1J016GAL", topLevelWWID: "eui.5cd2e4b14b3c0100"})
	writeFakeDevice(t, root, fakeBlockDevice{name: "sda1", isPartition: true})
	writeFakeDevice(t, root, fakeBlockDevice{name: "loop0"})
	writeFakeDevice(t, root, fakeBlockDevice{name: "zram0"})
	writeFakeDevice(t, root, fakeBlockDevice{name: "dm-0"})
	writeFakeDevice(t, root, fakeBlockDevice{name: "md0"})

	s := &Scanner{SysBlockRoot: root}
	items := s.Scan()

	if len(items) != 3 {
		t.Fatalf("len(items) = %d, want 3 (sda/sdb/nvme0n1), got %+v", len(items), items)
	}
	byPath := map[string]ScanItem{}
	for _, it := range items {
		byPath[it.DevicePath] = it
	}

	sda, ok := byPath["/dev/sda"]
	if !ok {
		t.Fatalf("missing /dev/sda in %+v", items)
	}
	if sda.Type != TypeHMSMR {
		t.Errorf("sda.Type = %s, want %s", sda.Type, TypeHMSMR)
	}
	if sda.Model != "HSH721414ALN6M0" {
		t.Errorf("sda.Model = %q, want trimmed %q", sda.Model, "HSH721414ALN6M0")
	}
	if want := uint64(27344764928) * 512; sda.CapacityBytes != want {
		t.Errorf("sda.CapacityBytes = %d, want %d", sda.CapacityBytes, want)
	}
	if sda.DeviceID != "naa.5000cca274c1e7e1" {
		t.Errorf("sda.DeviceID = %q, want naa.5000cca274c1e7e1", sda.DeviceID)
	}

	sdb, ok := byPath["/dev/sdb"]
	if !ok {
		t.Fatalf("missing /dev/sdb in %+v", items)
	}
	if sdb.Type != TypeSATA {
		t.Errorf("sdb.Type = %s, want %s", sdb.Type, TypeSATA)
	}

	nvme, ok := byPath["/dev/nvme0n1"]
	if !ok {
		t.Fatalf("missing /dev/nvme0n1 in %+v", items)
	}
	if nvme.Type != TypeNVMe {
		t.Errorf("nvme0n1.Type = %s, want %s", nvme.Type, TypeNVMe)
	}
	if nvme.DeviceID != "eui.5cd2e4b14b3c0100" {
		t.Errorf("nvme0n1.DeviceID = %q, want eui.5cd2e4b14b3c0100", nvme.DeviceID)
	}
}

func TestScanDegradesOnPerDeviceReadFailures(t *testing.T) {
	root := t.TempDir()
	// 一个几乎什么都读不到的设备:没有 zoned、没有 size、没有 model——
	// 应当仍然出现在结果里,字段各自降级,而不是整体报错或跳过这一行。
	writeFakeDevice(t, root, fakeBlockDevice{name: "sdz"})

	s := &Scanner{SysBlockRoot: root}
	items := s.Scan()
	if len(items) != 1 {
		t.Fatalf("len(items) = %d, want 1", len(items))
	}
	it := items[0]
	if it.DevicePath != "/dev/sdz" {
		t.Errorf("DevicePath = %q, want /dev/sdz", it.DevicePath)
	}
	if it.Type != TypeSATA {
		t.Errorf("Type = %s, want %s (falls back to name-prefix classification)", it.Type, TypeSATA)
	}
	if it.Model != "" {
		t.Errorf("Model = %q, want empty", it.Model)
	}
	if it.CapacityBytes != 0 {
		t.Errorf("CapacityBytes = %d, want 0", it.CapacityBytes)
	}
	if it.DeviceID != "" {
		t.Errorf("DeviceID = %q, want empty", it.DeviceID)
	}
}

func TestScanReturnsEmptyWhenSysBlockRootMissing(t *testing.T) {
	s := &Scanner{SysBlockRoot: "/nonexistent/does/not/exist"}
	items := s.Scan()
	if len(items) != 0 {
		t.Fatalf("len(items) = %d, want 0", len(items))
	}
}
