// storage 包的测试全部用 t.TempDir() 搭建的合成 sysfs/mounts 目录树,零真实
// 设备(docs/slices/06-device-discovery.md 第 1 节的硬性要求)。下面这组
// helper 按需要拼出最小的 /sys/class/block/<name>/... 结构。
package storage

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeBlockDevice 描述一个要写进合成 sysfs 树的块设备。
type fakeBlockDevice struct {
	name         string
	zoned        string // "" 表示不写这个文件
	size         string // 扇区数,字符串形式;"" 表示不写
	model        string
	vendor       string
	serial       string
	deviceWWID   string // device/wwid
	topLevelWWID string // 顶层 wwid(NVMe 用这个)
	vpdPG80      []byte
	nrZones      string
	chunkSectors string
	maxOpenZones string
	logicalBlock string
	isPartition  bool
}

func writeFakeDevice(t *testing.T, root string, d fakeBlockDevice) {
	t.Helper()
	dir := filepath.Join(root, d.name)
	deviceDir := filepath.Join(dir, "device")
	queueDir := filepath.Join(dir, "queue")
	mustMkdirAll(t, deviceDir)
	mustMkdirAll(t, queueDir)

	if d.zoned != "" {
		mustWriteFile(t, filepath.Join(queueDir, "zoned"), d.zoned)
	}
	if d.size != "" {
		mustWriteFile(t, filepath.Join(dir, "size"), d.size)
	}
	if d.model != "" {
		mustWriteFile(t, filepath.Join(deviceDir, "model"), d.model)
	}
	if d.vendor != "" {
		mustWriteFile(t, filepath.Join(deviceDir, "vendor"), d.vendor)
	}
	if d.serial != "" {
		mustWriteFile(t, filepath.Join(deviceDir, "serial"), d.serial)
	}
	if d.deviceWWID != "" {
		mustWriteFile(t, filepath.Join(deviceDir, "wwid"), d.deviceWWID)
	}
	if d.topLevelWWID != "" {
		mustWriteFile(t, filepath.Join(dir, "wwid"), d.topLevelWWID)
	}
	if d.vpdPG80 != nil {
		if err := os.WriteFile(filepath.Join(deviceDir, "vpd_pg80"), d.vpdPG80, 0o644); err != nil {
			t.Fatalf("write vpd_pg80: %v", err)
		}
	}
	if d.nrZones != "" {
		mustWriteFile(t, filepath.Join(queueDir, "nr_zones"), d.nrZones)
	}
	if d.chunkSectors != "" {
		mustWriteFile(t, filepath.Join(queueDir, "chunk_sectors"), d.chunkSectors)
	}
	if d.maxOpenZones != "" {
		mustWriteFile(t, filepath.Join(queueDir, "max_open_zones"), d.maxOpenZones)
	}
	if d.logicalBlock != "" {
		mustWriteFile(t, filepath.Join(queueDir, "logical_block_size"), d.logicalBlock)
	}
	if d.isPartition {
		mustWriteFile(t, filepath.Join(dir, "partition"), "1")
	}
}

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content+"\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// writeMounts 把给定内容(已经是 /proc/mounts 格式)写进一个临时文件,返回
// 路径。
func writeMounts(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "mounts")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write mounts: %v", err)
	}
	return path
}
