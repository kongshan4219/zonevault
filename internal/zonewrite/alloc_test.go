package zonewrite

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"zonevault/internal/storage"
)

// newSyntheticMount 建一个合成 zonefs 挂载点:seq/ 目录下 nrZones 个空 zone
// 文件,每个 zoneSize 字节容量(文件本身留空,靠 AllocateSegments/写入逻辑
// 现场 Stat 真实文件大小)。
func newSyntheticMount(t *testing.T, nrZones int) string {
	t.Helper()
	mount := diskTempDir(t)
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

func zoneSize(t *testing.T, mount string, zone int) int64 {
	t.Helper()
	info, err := os.Stat(filepath.Join(mount, "seq", strconv.Itoa(zone)))
	if err != nil {
		t.Fatalf("stat zone %d: %v", zone, err)
	}
	return info.Size()
}

func TestAllocateSegmentsFitsInsideSingleZone(t *testing.T) {
	mount := newSyntheticMount(t, 3)
	segs, err := AllocateSegments(mount, 100, 4096)
	if err != nil {
		t.Fatalf("AllocateSegments: %v", err)
	}
	if len(segs) != 1 || segs[0].Zone != 0 || segs[0].Offset != 0 || segs[0].Length != 100 {
		t.Fatalf("segs = %+v, want a single 100-byte segment at zone 0 offset 0", segs)
	}
}

func TestAllocateSegmentsSpansMultipleZones(t *testing.T) {
	mount := newSyntheticMount(t, 3)
	// zoneSize 小到必须跨 zone:每个 zone 只有一个对齐单位(4096)的容量,
	// 请求 9000 字节需要跨 3 个 zone(4096+4096+808,补齐到对齐边界)。
	segs, err := AllocateSegments(mount, 9000, 4096)
	if err != nil {
		t.Fatalf("AllocateSegments: %v", err)
	}
	if len(segs) != 3 {
		t.Fatalf("segs = %+v, want 3 segments spanning 3 zones", segs)
	}
	var total uint64
	for i, s := range segs {
		if s.Zone != uint64(i) {
			t.Errorf("segs[%d].Zone = %d, want %d (sequential zone order)", i, s.Zone, i)
		}
		if s.Offset != 0 {
			t.Errorf("segs[%d].Offset = %d, want 0 (each zone starts empty)", i, s.Offset)
		}
		total += s.Length
	}
	if total != 9000 {
		t.Errorf("total logical length = %d, want 9000", total)
	}
}

func TestAllocateSegmentsSkipsFullZones(t *testing.T) {
	mount := newSyntheticMount(t, 2)
	// zone 0 已经写满(4096 字节,等于 zoneSize),分配应该直接跳到 zone 1。
	if err := os.WriteFile(filepath.Join(mount, "seq", "0"), make([]byte, 4096), 0o644); err != nil {
		t.Fatalf("fill zone 0: %v", err)
	}
	segs, err := AllocateSegments(mount, 100, 4096)
	if err != nil {
		t.Fatalf("AllocateSegments: %v", err)
	}
	if len(segs) != 1 || segs[0].Zone != 1 {
		t.Fatalf("segs = %+v, want zone 1 (zone 0 is full)", segs)
	}
}

func TestAllocateSegmentsPacksIntoZoneRemainder(t *testing.T) {
	mount := newSyntheticMount(t, 2)
	// zone 0 已经写了 4096 字节(对齐边界),还剩 4096 字节可用(zoneSize 是
	// 8192)——一份 100 字节的新内容应该继续用 zone 0 剩余空间,不跳到
	// zone 1(决策 3:多文件共享 zone 剩余空间)。
	if err := os.WriteFile(filepath.Join(mount, "seq", "0"), make([]byte, 4096), 0o644); err != nil {
		t.Fatalf("partially fill zone 0: %v", err)
	}
	segs, err := AllocateSegments(mount, 100, 8192)
	if err != nil {
		t.Fatalf("AllocateSegments: %v", err)
	}
	if len(segs) != 1 || segs[0].Zone != 0 || segs[0].Offset != 4096 {
		t.Fatalf("segs = %+v, want zone 0 offset 4096 (packed into remainder)", segs)
	}
}

func TestAllocateSegmentsFailsWhenNoSpace(t *testing.T) {
	mount := newSyntheticMount(t, 1)
	if err := os.WriteFile(filepath.Join(mount, "seq", "0"), make([]byte, 4096), 0o644); err != nil {
		t.Fatalf("fill zone 0: %v", err)
	}
	if _, err := AllocateSegments(mount, 100, 4096); err == nil {
		t.Fatalf("AllocateSegments succeeded, want an error (device has no free zones)")
	}
}

func TestAllocateSegmentsZeroByteContentStillReservesOneUnit(t *testing.T) {
	mount := newSyntheticMount(t, 1)
	segs, err := AllocateSegments(mount, 0, 4096)
	if err != nil {
		t.Fatalf("AllocateSegments: %v", err)
	}
	if len(segs) != 1 || segs[0].Length != 1 {
		t.Fatalf("segs = %+v, want a single 1-byte segment (zero-byte content edge case)", segs)
	}
}

func TestWriteSegmentsThenTruncateSegmentsRollsBack(t *testing.T) {
	mount := newSyntheticMount(t, 2)
	content := []byte("这是一段测试内容，长度不是对齐单位的整数倍。")
	segs, err := AllocateSegments(mount, uint64(len(content)), 4096)
	if err != nil {
		t.Fatalf("AllocateSegments: %v", err)
	}

	got, md5Got, err := writeSegments(mount, segs, bytes.NewReader(content))
	if err != nil {
		t.Fatalf("writeSegments: %v", err)
	}
	if got == "" {
		t.Fatalf("writeSegments returned empty sha256")
	}
	if md5Got == "" {
		t.Fatalf("writeSegments returned empty md5")
	}

	// 物理写入应该按 storage.ZoneFS 的对齐口径补零,zone 文件真实大小 >
	// 逻辑内容长度。期望值从同一个口径取,不写死 4096——补零规则是
	// internal/storage 的秘密,测试跟着它走。
	wantPhysical := int64(storage.NewZoneFS(mount).Alignment())
	physicalSize := zoneSize(t, mount, int(segs[0].Zone))
	if physicalSize != wantPhysical {
		t.Fatalf("physical zone size = %d, want %d (aligned up from %d)", physicalSize, wantPhysical, len(content))
	}

	// 读回 [0, len(content)) 应该精确等于原始内容,补零不污染逻辑数据。
	raw, err := os.ReadFile(filepath.Join(mount, "seq", "0"))
	if err != nil {
		t.Fatalf("read zone 0: %v", err)
	}
	if !bytes.Equal(raw[:len(content)], content) {
		t.Fatalf("zone content = %q, want %q", raw[:len(content)], content)
	}
	for _, b := range raw[len(content):] {
		if b != 0 {
			t.Fatalf("padding byte = %d, want 0", b)
		}
	}

	// 回滚:truncate 应该精确切回写入前的 offset(这里是 0,因为 zone 是空的)。
	if err := truncateSegments(mount, segs); err != nil {
		t.Fatalf("truncateSegments: %v", err)
	}
	if got := zoneSize(t, mount, int(segs[0].Zone)); uint64(got) != segs[0].Offset {
		t.Fatalf("zone size after rollback = %d, want %d (back to pre-write offset)", got, segs[0].Offset)
	}
}

// TestTruncateSegmentsSkipsNonZeroOffset 覆盖 2026-09-13 真机定位到的限制:
// 真实 zonefs 只支持 truncate 到 0(Zone Reset)或 zone 满容量(Finish),
// 截断到其它任意偏移会被内核拒绝(operation not permitted)。旧逻辑对任意
// offset 都直接调用 Truncate,在合成测试目录(普通文件系统,truncate 到任意
// 偏移天然成功)上从来没暴露过这个问题,只有真实设备会拒绝。这个测试用
// Offset != 0 的段验证 truncateSegments 不再尝试真的截断这部分,不报错、
// 也不改变文件大小——物理空间留给深度 GC 处理,不是这里的责任。
func TestTruncateSegmentsSkipsNonZeroOffset(t *testing.T) {
	mount := newSyntheticMount(t, 1)
	// 模拟"zone 0 已经有一份先前提交的内容,写到偏移 4096 为止"。
	if err := os.WriteFile(filepath.Join(mount, "seq", "0"), make([]byte, 4096), 0o644); err != nil {
		t.Fatalf("seed prior content: %v", err)
	}
	segs := []Segment{{Zone: 0, Offset: 4096, Length: 100}}

	if err := truncateSegments(mount, segs); err != nil {
		t.Fatalf("truncateSegments: %v, want nil (non-zero offset must be skipped, not attempted)", err)
	}
	if got := zoneSize(t, mount, 0); got != 4096 {
		t.Fatalf("zone size = %d, want unchanged 4096 (truncate to a non-zero offset must not be attempted)", got)
	}
}

// TestTruncateSegmentsStillResetsZeroOffset 确认上面那条修复没有连带破坏
// "offset 恰好是 0"这个真实支持的场景(这个 zone 是这次写入之前的第一次
// 使用,回滚就是真正的 Zone Reset)。
func TestTruncateSegmentsStillResetsZeroOffset(t *testing.T) {
	mount := newSyntheticMount(t, 1)
	if err := os.WriteFile(filepath.Join(mount, "seq", "0"), make([]byte, 4096), 0o644); err != nil {
		t.Fatalf("seed written content: %v", err)
	}
	segs := []Segment{{Zone: 0, Offset: 0, Length: 100}}

	if err := truncateSegments(mount, segs); err != nil {
		t.Fatalf("truncateSegments: %v", err)
	}
	if got := zoneSize(t, mount, 0); got != 0 {
		t.Fatalf("zone size = %d, want 0 (offset 0 must still really truncate/reset)", got)
	}
}
