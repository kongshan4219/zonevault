package storage

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// diskTempMount 建一个真实磁盘上的合成 zonefs 挂载点:seq/ 下 nrZones 个空
// zone 文件。不用 t.TempDir()——AppendFrom 走 O_DIRECT,而 t.TempDir() 默认
// 落在系统 TMPDIR(很多环境下是 tmpfs),tmpfs 不支持 O_DIRECT。用当前包目录
// (go test 的工作目录)保证落在仓库所在的真实文件系统上。
//
// 这里没有任何真实块设备:只是普通目录和普通文件,和本包其它测试一样零硬件。
func diskTempMount(t *testing.T, nrZones int) string {
	t.Helper()
	mount, err := os.MkdirTemp(".", "zvtest-mount-*")
	if err != nil {
		t.Fatalf("mkdir disk-backed temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(mount) })
	seqDir := filepath.Join(mount, "seq")
	if err := os.MkdirAll(seqDir, 0o755); err != nil {
		t.Fatalf("mkdir seq: %v", err)
	}
	for i := 0; i < nrZones; i++ {
		if err := os.WriteFile(filepath.Join(seqDir, strconv.Itoa(i)), nil, 0o644); err != nil {
			t.Fatalf("write seq/%d: %v", i, err)
		}
	}
	return mount
}

func TestZoneFSAlignmentIsPositive(t *testing.T) {
	if got := NewZoneFS("/nonexistent").Alignment(); got == 0 {
		t.Fatalf("Alignment() = 0, want the system page size (or the 4096 fallback)")
	}
}

func TestZoneFSListSortsByNumberAndSkipsNonZoneEntries(t *testing.T) {
	mount := diskTempMount(t, 0)
	seqDir := filepath.Join(mount, "seq")
	// 故意乱序创建,并混入一个目录和一个非数字文件名。
	for _, name := range []string{"10", "2", "0", "not-a-zone"} {
		if err := os.WriteFile(filepath.Join(seqDir, name), bytes.Repeat([]byte("x"), len(name)), 0o644); err != nil {
			t.Fatalf("write seq/%s: %v", name, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(seqDir, "3"), 0o755); err != nil {
		t.Fatalf("mkdir seq/3: %v", err)
	}

	zones, err := NewZoneFS(mount).List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []ZoneState{
		{Number: 0, WrittenBytes: 1},
		{Number: 2, WrittenBytes: 1},
		{Number: 10, WrittenBytes: 2},
	}
	if len(zones) != len(want) {
		t.Fatalf("List() = %+v, want %+v(目录 3 和非数字名 not-a-zone 都不是 zone 文件)", zones, want)
	}
	for i := range want {
		if zones[i] != want[i] {
			t.Fatalf("List()[%d] = %+v, want %+v", i, zones[i], want[i])
		}
	}
}

func TestZoneFSListFailsWhenSeqDirMissing(t *testing.T) {
	mount := diskTempMount(t, 0)
	if err := os.RemoveAll(filepath.Join(mount, "seq")); err != nil {
		t.Fatalf("remove seq: %v", err)
	}
	if _, err := NewZoneFS(mount).List(); err == nil {
		t.Fatalf("List() succeeded, want an error (seq/ 不存在说明这不是一个可用的 zonefs 挂载点)")
	}
}

func TestZoneFSAppendFromPadsToAlignmentAndKeepsContentIntact(t *testing.T) {
	mount := diskTempMount(t, 2)
	zfs := NewZoneFS(mount)
	content := []byte("这一段内容的长度不是对齐单位的整数倍。")

	if err := zfs.AppendFrom(0, bytes.NewReader(content), uint64(len(content))); err != nil {
		t.Fatalf("AppendFrom: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(mount, "seq", "0"))
	if err != nil {
		t.Fatalf("read zone 0: %v", err)
	}
	if uint64(len(raw)) != zfs.Alignment() {
		t.Fatalf("physical size = %d, want %d (向上补零到一个对齐单位)", len(raw), zfs.Alignment())
	}
	if !bytes.Equal(raw[:len(content)], content) {
		t.Fatalf("zone content = %q, want %q", raw[:len(content)], content)
	}
	for i, b := range raw[len(content):] {
		if b != 0 {
			t.Fatalf("padding byte %d = %d, want 0", i, b)
		}
	}
}

func TestZoneFSAppendFromAppendsInsteadOfOverwriting(t *testing.T) {
	mount := diskTempMount(t, 1)
	zfs := NewZoneFS(mount)
	alignment := zfs.Alignment()

	first := bytes.Repeat([]byte("a"), int(alignment))
	second := bytes.Repeat([]byte("b"), int(alignment))
	if err := zfs.AppendFrom(0, bytes.NewReader(first), alignment); err != nil {
		t.Fatalf("AppendFrom first: %v", err)
	}
	if err := zfs.AppendFrom(0, bytes.NewReader(second), alignment); err != nil {
		t.Fatalf("AppendFrom second: %v", err)
	}

	zones, err := zfs.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(zones) != 1 || zones[0].WrittenBytes != 2*alignment {
		t.Fatalf("zones = %+v, want 单个 zone 写入 %d 字节(第二次是追加,不是覆盖)", zones, 2*alignment)
	}
}

func TestZoneFSOpenSectionReadsExactlyTheRequestedRange(t *testing.T) {
	mount := diskTempMount(t, 1)
	zfs := NewZoneFS(mount)
	content := []byte("0123456789")
	if err := zfs.AppendFrom(0, bytes.NewReader(content), uint64(len(content))); err != nil {
		t.Fatalf("AppendFrom: %v", err)
	}

	section, err := zfs.OpenSection(0, 3, 4)
	if err != nil {
		t.Fatalf("OpenSection: %v", err)
	}
	defer section.Close()
	got, err := io.ReadAll(section)
	if err != nil {
		t.Fatalf("read section: %v", err)
	}
	if string(got) != "3456" {
		t.Fatalf("section = %q, want %q(只读 [offset, offset+length),补零读不到)", got, "3456")
	}
}

func TestZoneFSOpenSectionFailsForMissingZone(t *testing.T) {
	mount := diskTempMount(t, 1)
	if _, err := NewZoneFS(mount).OpenSection(99, 0, 1); err == nil {
		t.Fatalf("OpenSection succeeded, want an error (zone 99 不存在)")
	}
}

func TestZoneFSTruncateRollsBackToOffsetAndResetsToZero(t *testing.T) {
	mount := diskTempMount(t, 1)
	zfs := NewZoneFS(mount)
	alignment := zfs.Alignment()

	if err := zfs.AppendFrom(0, bytes.NewReader(bytes.Repeat([]byte("a"), int(alignment))), alignment); err != nil {
		t.Fatalf("AppendFrom first: %v", err)
	}
	if err := zfs.AppendFrom(0, bytes.NewReader(bytes.Repeat([]byte("b"), int(alignment))), alignment); err != nil {
		t.Fatalf("AppendFrom second: %v", err)
	}

	// 回滚第二次追加:切回它开始写之前的偏移。
	if err := zfs.Truncate(0, alignment); err != nil {
		t.Fatalf("Truncate to offset: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(mount, "seq", "0"))
	if err != nil {
		t.Fatalf("read zone 0: %v", err)
	}
	if uint64(len(raw)) != alignment || !bytes.Equal(raw, bytes.Repeat([]byte("a"), int(alignment))) {
		t.Fatalf("zone 0 长度 %d,想要回滚到第一次写入的 %d 字节", len(raw), alignment)
	}

	// truncate 到 0 就是 Zone Reset。
	if err := zfs.Truncate(0, 0); err != nil {
		t.Fatalf("Truncate to zero: %v", err)
	}
	zones, err := zfs.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(zones) != 1 || zones[0].WrittenBytes != 0 {
		t.Fatalf("zones = %+v, want zone 0 回到 0 字节", zones)
	}
}

func TestZoneFSTruncateFailsForMissingZone(t *testing.T) {
	mount := diskTempMount(t, 1)
	if err := NewZoneFS(mount).Truncate(99, 0); err == nil {
		t.Fatalf("Truncate succeeded, want an error (zone 99 不存在)")
	}
}
