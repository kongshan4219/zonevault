// usage_test.go 覆盖 docs/slices/14-zone-usage.md 描述的 Zone 用量只读快照。
// 写入进度三分类直接操纵合成 zone 文件的真实大小(复用 gc_test.go 的
// writeZoneBytes/zoneFileSize);可回收判定复用 gc_test.go 同一套合成
// zone_contents/zone_content_segments 手法,额外验证"只读、不删除任何行、
// 不 Reset 任何 zone 文件"——这是它和 RunShallowGC 最本质的区别。
package zonewrite

import (
	"testing"
)

func TestZoneUsageClassifiesWriteProgress(t *testing.T) {
	fx := newFixture(t) // 4 个合成 zone(0-3),全部初始 0 字节

	writeZoneBytes(t, fx.mountPoint, 0, testDeviceZoneSizeBytes-1, 1) // 写满
	writeZoneBytes(t, fx.mountPoint, 1, 0, 4096)                      // 部分写入
	// zone 2、zone 3 保持未触碰(空闲)

	result, available, err := fx.svc.ZoneUsage(testCtx(t))
	if err != nil {
		t.Fatalf("ZoneUsage: %v", err)
	}
	if !available {
		t.Fatalf("available = false, want true")
	}
	if result.DevicePath != "/dev/sda" {
		t.Errorf("DevicePath = %q, want /dev/sda", result.DevicePath)
	}
	if result.TotalZones != 4 {
		t.Errorf("TotalZones = %d, want 4", result.TotalZones)
	}
	if result.IdleZones != 2 {
		t.Errorf("IdleZones = %d, want 2", result.IdleZones)
	}
	if result.PartialZones != 1 {
		t.Errorf("PartialZones = %d, want 1", result.PartialZones)
	}
	if result.FullZones != 1 {
		t.Errorf("FullZones = %d, want 1", result.FullZones)
	}
	if result.ReclaimableZones != 0 || result.ReclaimableBytes != 0 {
		t.Errorf("reclaimable = (%d, %d), want (0, 0): 没有任何账本记录，不该算可回收",
			result.ReclaimableZones, result.ReclaimableBytes)
	}
}

func TestZoneUsageReclaimsableForFullyDeadZone(t *testing.T) {
	fx := newFixture(t)
	contentID := seedCommittedContent(t, fx, "dead-only-content", [][3]uint64{{0, 0, 4096}})
	fileID := seedLiveFileFor(t, fx, 1, "a.txt", contentID)
	if ferr := fx.files.Delete(testCtx(t), 1, fileID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}
	sizeBefore := zoneFileSize(t, fx.mountPoint, 0)

	result, available, err := fx.svc.ZoneUsage(testCtx(t))
	if err != nil {
		t.Fatalf("ZoneUsage: %v", err)
	}
	if !available {
		t.Fatalf("available = false, want true")
	}
	if result.ReclaimableZones != 1 {
		t.Errorf("ReclaimableZones = %d, want 1", result.ReclaimableZones)
	}
	if result.ReclaimableBytes != uint64(testDeviceZoneSizeBytes) {
		t.Errorf("ReclaimableBytes = %d, want %d", result.ReclaimableBytes, uint64(testDeviceZoneSizeBytes))
	}

	// 只读:账本没被删,zone 文件大小没变——和 RunShallowGC 的本质区别。
	assertZoneContentsCount(t, fx, contentID, 1)
	if size := zoneFileSize(t, fx.mountPoint, 0); size != sizeBefore {
		t.Errorf("zone 0 size changed from %d to %d, want unchanged (ZoneUsage must not reset anything)", sizeBefore, size)
	}
}

func TestZoneUsageNotReclaimableWhenZoneHasLiveContent(t *testing.T) {
	fx := newFixture(t)
	deadContentID := seedCommittedContent(t, fx, "dead-in-shared-zone", [][3]uint64{{0, 0, 4096}})
	liveContentID := seedCommittedContent(t, fx, "live-in-shared-zone", [][3]uint64{{0, 4096, 4096}})
	seedLiveFileFor(t, fx, 1, "keep.txt", liveContentID)
	deadFileID := seedLiveFileFor(t, fx, 1, "drop.txt", deadContentID)
	if ferr := fx.files.Delete(testCtx(t), 1, deadFileID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	result, available, err := fx.svc.ZoneUsage(testCtx(t))
	if err != nil {
		t.Fatalf("ZoneUsage: %v", err)
	}
	if !available {
		t.Fatalf("available = false, want true")
	}
	if result.ReclaimableZones != 0 || result.ReclaimableBytes != 0 {
		t.Errorf("reclaimable = (%d, %d), want (0, 0): zone 0 仍有存活内容", result.ReclaimableZones, result.ReclaimableBytes)
	}
}

// TestZoneUsageReclaimablePredictionMatchesGCAcrossZones 是切片 13 §3.2
// 那个核心正确性场景(内容跨 zone、其中一个 zone 因为共享存活内容不能回收)
// 的只读版本:预测结果必须和 RunShallowGC 实际会做的事一致。
func TestZoneUsageReclaimablePredictionMatchesGCAcrossZones(t *testing.T) {
	fx := newFixture(t)
	liveD := seedCommittedContent(t, fx, "live-D", [][3]uint64{{0, 0, 4096}})
	seedLiveFileFor(t, fx, 1, "d.txt", liveD)

	contentC := seedCommittedContent(t, fx, "dead-C-spans-zones", [][3]uint64{{0, 4096, 4096}, {1, 0, 4096}})
	cFileID := seedLiveFileFor(t, fx, 1, "c.txt", contentC)
	if ferr := fx.files.Delete(testCtx(t), 1, cFileID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	result, available, err := fx.svc.ZoneUsage(testCtx(t))
	if err != nil {
		t.Fatalf("ZoneUsage: %v", err)
	}
	if !available {
		t.Fatalf("available = false, want true")
	}
	if result.ReclaimableZones != 1 {
		t.Errorf("ReclaimableZones = %d, want 1 (only zone 1 fully empties; zone 0 still holds live D)", result.ReclaimableZones)
	}

	// 预测之后真的跑一次浅 GC,结果应该完全对得上。
	gcResult, gcErr := fx.svc.RunShallowGC(testCtx(t))
	if gcErr != nil {
		t.Fatalf("RunShallowGC: %v", gcErr)
	}
	if gcResult.ZonesReclaimed != result.ReclaimableZones {
		t.Errorf("RunShallowGC reclaimed %d zones, ZoneUsage predicted %d", gcResult.ZonesReclaimed, result.ReclaimableZones)
	}
}

func TestZoneUsageUnavailableWhenZeroActiveDevices(t *testing.T) {
	fx := newFixture(t)
	if _, err := fx.db.ExecContext(testCtx(t), "DELETE FROM `"+fx.prefix+"devices`"); err != nil {
		t.Fatalf("delete devices: %v", err)
	}
	result, available, err := fx.svc.ZoneUsage(testCtx(t))
	if err != nil {
		t.Fatalf("ZoneUsage: %v, want nil error (no writable device is not an error)", err)
	}
	if available {
		t.Fatalf("available = true, want false")
	}
	if result != (ZoneUsageResult{}) {
		t.Errorf("result = %+v, want zero value", result)
	}
}

func TestZoneUsageUnavailableWhenMultipleActiveDevices(t *testing.T) {
	fx := newFixture(t)
	addSecondOkDevice(t, fx)
	_, available, err := fx.svc.ZoneUsage(testCtx(t))
	if err != nil {
		t.Fatalf("ZoneUsage: %v, want nil error", err)
	}
	if available {
		t.Fatalf("available = true, want false")
	}
}
