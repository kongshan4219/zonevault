// gc_test.go 覆盖 docs/slices/13-shallow-gc.md 描述的浅 GC。测试直接往
// zone_contents/zone_content_segments 插入合成行(和 service_test.go 里
// TestReconcileRollsBackPendingContent 的手法一致),不走真实分配/写入
// 流程——这样才能精确控制"哪份内容落在哪个 zone",覆盖"一份内容跨多个
// zone、其中一个 zone 全空、另一个还有活内容"这类小文件走真实分配器永远
// 挤不出来的场景。
package zonewrite

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// seedCommittedContent 插入一行 status='committed' 的 zone_contents 及其
// 全部 zone_content_segments,并把非零字节真实写进合成 zone 文件对应的
// [offset, offset+length) 区间,模拟真实写入后的物理占用。segments 里每个
// 元素是 (zone, offset, length)。
func seedCommittedContent(t *testing.T, fx *fixture, label string, segments [][3]uint64) uint64 {
	t.Helper()
	ctx := testCtx(t)
	sha := sha256Sum(label)
	var totalLen uint64
	for _, seg := range segments {
		totalLen += seg[2]
	}
	res, err := fx.db.ExecContext(ctx, "INSERT INTO `"+fx.prefix+"zone_contents` (sha256, size_bytes, device_id, status, created_at) VALUES (?, ?, ?, 'committed', ?)",
		sha, totalLen, fx.deviceRowID, fx.now)
	if err != nil {
		t.Fatalf("insert zone_contents: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("last insert id: %v", err)
	}
	contentID := uint64(id)
	for i, seg := range segments {
		zone, offset, length := seg[0], seg[1], seg[2]
		if _, err := fx.db.ExecContext(ctx, "INSERT INTO `"+fx.prefix+"zone_content_segments` (content_id, segment_order, zone, `offset`, length) VALUES (?, ?, ?, ?, ?)",
			contentID, i, zone, offset, length); err != nil {
			t.Fatalf("insert zone_content_segments: %v", err)
		}
		writeZoneBytes(t, fx.mountPoint, zone, offset, length)
	}
	return contentID
}

func writeZoneBytes(t *testing.T, mountPoint string, zone, offset, length uint64) {
	t.Helper()
	path := filepath.Join(mountPoint, "seq", strconv.FormatUint(zone, 10))
	f, err := os.OpenFile(path, os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open zone %d: %v", zone, err)
	}
	defer f.Close()
	if _, err := f.WriteAt(bytes.Repeat([]byte{0xAB}, int(length)), int64(offset)); err != nil {
		t.Fatalf("write zone %d bytes: %v", zone, err)
	}
}

func zoneFileSize(t *testing.T, mountPoint string, zone uint64) int64 {
	t.Helper()
	info, err := os.Stat(filepath.Join(mountPoint, "seq", strconv.FormatUint(zone, 10)))
	if err != nil {
		t.Fatalf("stat zone %d: %v", zone, err)
	}
	return info.Size()
}

// seedLiveFileFor 用真实的 files.Service 建一个 committed 状态、指向
// contentID 的文件行,让这份内容算"存活"。
func seedLiveFileFor(t *testing.T, fx *fixture, ownerID uint64, name string, contentID uint64) uint64 {
	t.Helper()
	ctx := testCtx(t)
	node, ferr := fx.files.CreateFile(ctx, ownerID, nil, name, 1)
	if ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	if ferr := fx.files.MarkCommitted(ctx, node.ID, contentID); ferr != nil {
		t.Fatalf("MarkCommitted: %v", ferr)
	}
	return node.ID
}

func assertZoneContentsCount(t *testing.T, fx *fixture, contentID uint64, want int) {
	t.Helper()
	var got int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+fx.prefix+"zone_contents` WHERE id = ?", contentID).Scan(&got); err != nil {
		t.Fatalf("count zone_contents: %v", err)
	}
	if got != want {
		t.Errorf("zone_contents rows for content %d = %d, want %d", contentID, got, want)
	}
}

func TestRunShallowGCReclaimsFullyDeadZone(t *testing.T) {
	fx := newFixture(t)
	contentID := seedCommittedContent(t, fx, "only-content", [][3]uint64{{0, 0, 4096}})
	fileID := seedLiveFileFor(t, fx, 1, "a.txt", contentID)
	if ferr := fx.files.Delete(testCtx(t), 1, fileID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	result, err := fx.svc.RunShallowGC(testCtx(t))
	if err != nil {
		t.Fatalf("RunShallowGC: %v", err)
	}
	if result.ZonesReclaimed != 1 {
		t.Errorf("ZonesReclaimed = %d, want 1", result.ZonesReclaimed)
	}
	if result.BytesReclaimed != uint64(testDeviceZoneSizeBytes) {
		t.Errorf("BytesReclaimed = %d, want %d", result.BytesReclaimed, uint64(testDeviceZoneSizeBytes))
	}
	if size := zoneFileSize(t, fx.mountPoint, 0); size != 0 {
		t.Errorf("zone 0 size = %d, want 0 (reset)", size)
	}
	assertZoneContentsCount(t, fx, contentID, 0)
}

func TestRunShallowGCSkipsZoneWithLiveContent(t *testing.T) {
	fx := newFixture(t)
	deadContentID := seedCommittedContent(t, fx, "dead-in-shared-zone", [][3]uint64{{0, 0, 4096}})
	liveContentID := seedCommittedContent(t, fx, "live-in-shared-zone", [][3]uint64{{0, 4096, 4096}})
	seedLiveFileFor(t, fx, 1, "keep.txt", liveContentID)
	deadFileID := seedLiveFileFor(t, fx, 1, "drop.txt", deadContentID)
	if ferr := fx.files.Delete(testCtx(t), 1, deadFileID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	result, err := fx.svc.RunShallowGC(testCtx(t))
	if err != nil {
		t.Fatalf("RunShallowGC: %v", err)
	}
	if result.ZonesReclaimed != 0 {
		t.Errorf("ZonesReclaimed = %d, want 0 (zone 0 still has live content)", result.ZonesReclaimed)
	}
	if result.BytesReclaimed != 0 {
		t.Errorf("BytesReclaimed = %d, want 0", result.BytesReclaimed)
	}
	if size := zoneFileSize(t, fx.mountPoint, 0); size == 0 {
		t.Errorf("zone 0 size = 0, want unchanged (not reset, live content still there)")
	}
	assertZoneContentsCount(t, fx, deadContentID, 0)
	assertZoneContentsCount(t, fx, liveContentID, 1)
}

func TestRunShallowGCNoOpWhenNothingDead(t *testing.T) {
	fx := newFixture(t)
	contentID := seedCommittedContent(t, fx, "still-alive", [][3]uint64{{0, 0, 4096}})
	seedLiveFileFor(t, fx, 1, "keep.txt", contentID)

	result, err := fx.svc.RunShallowGC(testCtx(t))
	if err != nil {
		t.Fatalf("RunShallowGC: %v", err)
	}
	if result.ZonesReclaimed != 0 || result.BytesReclaimed != 0 {
		t.Errorf("result = %+v, want zero result", result)
	}
	assertZoneContentsCount(t, fx, contentID, 1)
}

// TestRunShallowGCDeletesLedgerAcrossZonesEvenWhenOneZoneStaysLive 验证
// §3.2 两步分离的核心正确性:内容 C 跨 zone 0(和存活内容 D 共享)与
// zone 1(独占)。C 死后,账本应该整份删除(哪怕 zone 0 因为 D 还活着不能
// 物理回收);只有 zone 1 因为已经没有任何分段了才真正 Reset。
func TestRunShallowGCDeletesLedgerAcrossZonesEvenWhenOneZoneStaysLive(t *testing.T) {
	fx := newFixture(t)
	liveD := seedCommittedContent(t, fx, "live-D", [][3]uint64{{0, 0, 4096}})
	seedLiveFileFor(t, fx, 1, "d.txt", liveD)

	contentC := seedCommittedContent(t, fx, "dead-C-spans-zones", [][3]uint64{{0, 4096, 4096}, {1, 0, 4096}})
	cFileID := seedLiveFileFor(t, fx, 1, "c.txt", contentC)
	if ferr := fx.files.Delete(testCtx(t), 1, cFileID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	result, err := fx.svc.RunShallowGC(testCtx(t))
	if err != nil {
		t.Fatalf("RunShallowGC: %v", err)
	}
	if result.ZonesReclaimed != 1 {
		t.Errorf("ZonesReclaimed = %d, want 1 (only zone 1 fully empties)", result.ZonesReclaimed)
	}
	if size := zoneFileSize(t, fx.mountPoint, 0); size == 0 {
		t.Errorf("zone 0 got reset, want untouched (still holds live D)")
	}
	if size := zoneFileSize(t, fx.mountPoint, 1); size != 0 {
		t.Errorf("zone 1 size = %d, want 0 (reset)", size)
	}
	assertZoneContentsCount(t, fx, contentC, 0)
	assertZoneContentsCount(t, fx, liveD, 1)
}

func TestRunShallowGCErrNoWritableDeviceWhenZeroActiveDevices(t *testing.T) {
	fx := newFixture(t)
	if _, err := fx.db.ExecContext(testCtx(t), "DELETE FROM `"+fx.prefix+"devices`"); err != nil {
		t.Fatalf("delete devices: %v", err)
	}
	_, err := fx.svc.RunShallowGC(testCtx(t))
	if !errors.Is(err, ErrNoWritableDevice) {
		t.Fatalf("err = %v, want ErrNoWritableDevice", err)
	}
}

func TestRunShallowGCErrNoWritableDeviceWhenMultipleActiveDevices(t *testing.T) {
	fx := newFixture(t)
	addSecondOkDevice(t, fx)
	_, err := fx.svc.RunShallowGC(testCtx(t))
	if !errors.Is(err, ErrNoWritableDevice) {
		t.Fatalf("err = %v, want ErrNoWritableDevice", err)
	}
}

// TestRunShallowGCPartialFailureKeepsPriorReclaims 验证 docs/slices/
// 13-shallow-gc.md §4 决策 2:zone 0、zone 1 各自独立全死,把 zone 1 的
// 合成文件改成只读逼 os.Truncate 失败——zone 0(编号更小,先处理)应该已经
// 真的被回收且不回滚,两份死内容的账本也都已经删除(第一步和物理回收是否
// 成功无关)。
func TestRunShallowGCPartialFailureKeepsPriorReclaims(t *testing.T) {
	fx := newFixture(t)
	contentZone0 := seedCommittedContent(t, fx, "dead-zone-0", [][3]uint64{{0, 0, 4096}})
	fileZone0 := seedLiveFileFor(t, fx, 1, "a.txt", contentZone0)
	if ferr := fx.files.Delete(testCtx(t), 1, fileZone0); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	contentZone1 := seedCommittedContent(t, fx, "dead-zone-1", [][3]uint64{{1, 0, 4096}})
	fileZone1 := seedLiveFileFor(t, fx, 1, "b.txt", contentZone1)
	if ferr := fx.files.Delete(testCtx(t), 1, fileZone1); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	zone1Path := filepath.Join(fx.mountPoint, "seq", "1")
	if err := os.Chmod(zone1Path, 0o444); err != nil {
		t.Fatalf("chmod zone 1 read-only: %v", err)
	}
	t.Cleanup(func() { os.Chmod(zone1Path, 0o644) })

	result, err := fx.svc.RunShallowGC(testCtx(t))
	if err == nil {
		t.Fatalf("RunShallowGC: want error from zone 1 truncate failure, got nil (result=%+v)", result)
	}
	var zoneErr *ZoneResetError
	if !errors.As(err, &zoneErr) {
		t.Fatalf("err = %v, want *ZoneResetError", err)
	}
	if zoneErr.Zone != 1 {
		t.Errorf("ZoneResetError.Zone = %d, want 1", zoneErr.Zone)
	}
	if result.ZonesReclaimed != 1 {
		t.Errorf("ZonesReclaimed = %d, want 1 (zone 0 succeeded before zone 1 failed)", result.ZonesReclaimed)
	}
	if size := zoneFileSize(t, fx.mountPoint, 0); size != 0 {
		t.Errorf("zone 0 size = %d, want 0 (already reset, stays reset despite later failure)", size)
	}
	assertZoneContentsCount(t, fx, contentZone0, 0)
	assertZoneContentsCount(t, fx, contentZone1, 0)
}
