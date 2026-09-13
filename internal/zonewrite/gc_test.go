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

	"github.com/google/uuid"

	"zonevault/internal/idgen"
)

// seedCommittedContent 插入一行 status='committed' 的 zone_contents 及其
// 全部 zone_content_segments,并把非零字节真实写进合成 zone 文件对应的
// [offset, offset+length) 区间,模拟真实写入后的物理占用。segments 里每个
// 元素是 (zone, offset, length)。
func seedCommittedContent(t *testing.T, fx *fixture, label string, segments [][3]uint64) uuid.UUID {
	t.Helper()
	ctx := testCtx(t)
	sha := sha256Sum(label)
	var totalLen uint64
	for _, seg := range segments {
		totalLen += seg[2]
	}
	contentID := idgen.New()
	if _, err := fx.db.ExecContext(ctx, "INSERT INTO `"+fx.prefix+"zone_contents` (id, sha256, size_bytes, device_id, status, created_at) VALUES (?, ?, ?, ?, 'committed', ?)",
		contentID[:], sha, totalLen, fx.deviceRowID[:], fx.now); err != nil {
		t.Fatalf("insert zone_contents: %v", err)
	}
	for i, seg := range segments {
		zone, offset, length := seg[0], seg[1], seg[2]
		segID := idgen.New()
		if _, err := fx.db.ExecContext(ctx, "INSERT INTO `"+fx.prefix+"zone_content_segments` (id, content_id, segment_order, zone, `offset`, length) VALUES (?, ?, ?, ?, ?, ?)",
			segID[:], contentID[:], i, zone, offset, length); err != nil {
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

// seedLiveFileFor 用真实的 files.Service 建一个指向 contentID 的文件行,
// 让这份内容算"存活"。
func seedLiveFileFor(t *testing.T, fx *fixture, ownerID uuid.UUID, name string, contentID uuid.UUID) uuid.UUID {
	t.Helper()
	node, ferr := fx.files.CreateFile(testCtx(t), ownerID, nil, name, 1, contentID)
	if ferr != nil {
		t.Fatalf("CreateFile: %v", ferr)
	}
	return node.ID
}

// dropFileFor 让 fileID 指向的内容彻底失去引用。切片 23 起 Delete 只是
// 软删除、移入回收站,content_id 仍然被 ContentIDsInUse() 算作"存活"
// (docs/slices/23-recycle-bin.md §5)——GC 测试要模拟"内容真的没人引用了"
// 必须再彻底删除一次(Delete 之后 PurgeDeleted 才会把行从 files 表和内存
// 镜像里都摘掉)。
func dropFileFor(t *testing.T, fx *fixture, ownerID, fileID uuid.UUID) {
	t.Helper()
	if ferr := fx.files.Delete(testCtx(t), ownerID, fileID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}
	if ferr := fx.files.PurgeDeleted(testCtx(t), ownerID, []uuid.UUID{fileID}); ferr != nil {
		t.Fatalf("PurgeDeleted: %v", ferr)
	}
}

func assertZoneContentsCount(t *testing.T, fx *fixture, contentID uuid.UUID, want int) {
	t.Helper()
	var got int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+fx.prefix+"zone_contents` WHERE id = ?", contentID[:]).Scan(&got); err != nil {
		t.Fatalf("count zone_contents: %v", err)
	}
	if got != want {
		t.Errorf("zone_contents rows for content %s = %d, want %d", contentID, got, want)
	}
}

func TestRunShallowGCReclaimsFullyDeadZone(t *testing.T) {
	fx := newFixture(t)
	contentID := seedCommittedContent(t, fx, "only-content", [][3]uint64{{0, 0, 4096}})
	fileID := seedLiveFileFor(t, fx, testOwnerID, "a.txt", contentID)
	dropFileFor(t, fx, testOwnerID, fileID)

	result, err := fx.svc.RunShallowGC(testCtx(t), nil)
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
	seedLiveFileFor(t, fx, testOwnerID, "keep.txt", liveContentID)
	deadFileID := seedLiveFileFor(t, fx, testOwnerID, "drop.txt", deadContentID)
	dropFileFor(t, fx, testOwnerID, deadFileID)

	result, err := fx.svc.RunShallowGC(testCtx(t), nil)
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
	seedLiveFileFor(t, fx, testOwnerID, "keep.txt", contentID)

	result, err := fx.svc.RunShallowGC(testCtx(t), nil)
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
	seedLiveFileFor(t, fx, testOwnerID, "d.txt", liveD)

	contentC := seedCommittedContent(t, fx, "dead-C-spans-zones", [][3]uint64{{0, 4096, 4096}, {1, 0, 4096}})
	cFileID := seedLiveFileFor(t, fx, testOwnerID, "c.txt", contentC)
	dropFileFor(t, fx, testOwnerID, cFileID)

	result, err := fx.svc.RunShallowGC(testCtx(t), nil)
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
	_, err := fx.svc.RunShallowGC(testCtx(t), nil)
	if !errors.Is(err, ErrNoWritableDevice) {
		t.Fatalf("err = %v, want ErrNoWritableDevice", err)
	}
	// docs/slices/45-gc-execution-progress.md 补充:即使在 beginGC() 之后
	// 最早的前置检查就失败,defer s.endGC() 也必须照常释放标记——否则这一次
	// 失败会永久卡死后续所有 GC 调用。
	if fx.svc.GCInProgress() {
		t.Errorf("GCInProgress() = true after RunShallowGC returned (even on early error), want false")
	}
}

func TestRunShallowGCErrNoWritableDeviceWhenMultipleActiveDevices(t *testing.T) {
	fx := newFixture(t)
	addSecondOkDevice(t, fx)
	_, err := fx.svc.RunShallowGC(testCtx(t), nil)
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
	fileZone0 := seedLiveFileFor(t, fx, testOwnerID, "a.txt", contentZone0)
	dropFileFor(t, fx, testOwnerID, fileZone0)

	contentZone1 := seedCommittedContent(t, fx, "dead-zone-1", [][3]uint64{{1, 0, 4096}})
	fileZone1 := seedLiveFileFor(t, fx, testOwnerID, "b.txt", contentZone1)
	dropFileFor(t, fx, testOwnerID, fileZone1)

	zone1Path := filepath.Join(fx.mountPoint, "seq", "1")
	if err := os.Chmod(zone1Path, 0o444); err != nil {
		t.Fatalf("chmod zone 1 read-only: %v", err)
	}
	t.Cleanup(func() { os.Chmod(zone1Path, 0o644) })

	result, err := fx.svc.RunShallowGC(testCtx(t), nil)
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

// TestRunShallowGCProgressCallback 验证 docs/slices/45-gc-execution-progress.md
// §4 的 onProgress 时序:touched 总数确定后先来一次 done=0 建立分母,之后
// 每处理完一个 zone(按排序后的顺序,不管是否真的被物理 Reset)done 递增
// 一次。
func TestRunShallowGCProgressCallback(t *testing.T) {
	fx := newFixture(t)
	c0 := seedCommittedContent(t, fx, "dead-zone-0", [][3]uint64{{0, 0, 4096}})
	f0 := seedLiveFileFor(t, fx, testOwnerID, "a.txt", c0)
	dropFileFor(t, fx, testOwnerID, f0)

	c1 := seedCommittedContent(t, fx, "dead-zone-1", [][3]uint64{{1, 0, 4096}})
	f1 := seedLiveFileFor(t, fx, testOwnerID, "b.txt", c1)
	dropFileFor(t, fx, testOwnerID, f1)

	type tick struct{ done, total int }
	var ticks []tick
	result, err := fx.svc.RunShallowGC(testCtx(t), func(done, total int) {
		ticks = append(ticks, tick{done, total})
	})
	if err != nil {
		t.Fatalf("RunShallowGC: %v", err)
	}
	if result.ZonesReclaimed != 2 {
		t.Fatalf("ZonesReclaimed = %d, want 2", result.ZonesReclaimed)
	}
	want := []tick{{0, 2}, {1, 2}, {2, 2}}
	if len(ticks) != len(want) {
		t.Fatalf("ticks = %+v, want %+v", ticks, want)
	}
	for i, w := range want {
		if ticks[i] != w {
			t.Errorf("ticks[%d] = %+v, want %+v", i, ticks[i], w)
		}
	}
}

// TestRunShallowGCProgressCallbackNotCalledWhenNothingDead 验证"总数为零不
// 报告进度"的约定(gc.go RunShallowGC 文档注释)——没有任何 zone 需要处理时
// onProgress 一次都不会被调用,不是"调用一次 (0,0)"。
func TestRunShallowGCProgressCallbackNotCalledWhenNothingDead(t *testing.T) {
	fx := newFixture(t)
	contentID := seedCommittedContent(t, fx, "still-alive", [][3]uint64{{0, 0, 4096}})
	seedLiveFileFor(t, fx, testOwnerID, "keep.txt", contentID)

	called := false
	_, err := fx.svc.RunShallowGC(testCtx(t), func(done, total int) { called = true })
	if err != nil {
		t.Fatalf("RunShallowGC: %v", err)
	}
	if called {
		t.Errorf("onProgress called, want not called (nothing dead, zero total)")
	}
}

// TestGCInProgressReflectsBeginEndGC 直接测试 docs/slices/
// 45-gc-execution-progress.md 补充确认的 gcRunning 原语本身,不依赖任何真实
// GC 循环——beginGC/endGC/GCInProgress 是纯内存操作,不需要 newFixture 那一
// 整套 DB/zonefs 夹具。
func TestGCInProgressReflectsBeginEndGC(t *testing.T) {
	s := &Service{}
	if s.GCInProgress() {
		t.Fatalf("GCInProgress() = true initially, want false")
	}
	if !s.beginGC() {
		t.Fatalf("beginGC() = false on first call, want true")
	}
	if !s.GCInProgress() {
		t.Errorf("GCInProgress() = false after beginGC() succeeded, want true")
	}
	if s.beginGC() {
		t.Errorf("beginGC() = true while already running, want false")
	}
	s.endGC()
	if s.GCInProgress() {
		t.Errorf("GCInProgress() = true after endGC(), want false")
	}
	if !s.beginGC() {
		t.Errorf("beginGC() = false after endGC() released it, want true")
	}
}

// TestRunShallowGCReturnsErrGCAlreadyRunningWhenAnotherGCIsInProgress 验证
// docs/slices/45-gc-execution-progress.md 补充确认的"禁止并发发起 GC":
// beginGC() 抢在 mu.Lock() 之前,已经有一个在跑时第二次调用立刻返回
// ErrGCAlreadyRunning,不会排队等锁挂起(用直接调用 fx.svc.beginGC() 模拟
// "另一个请求正在跑",不需要真的起一个 goroutine 制造竞态)。
func TestRunShallowGCReturnsErrGCAlreadyRunningWhenAnotherGCIsInProgress(t *testing.T) {
	fx := newFixture(t)
	if !fx.svc.beginGC() {
		t.Fatalf("beginGC() = false, want true (simulating another GC in progress)")
	}
	_, err := fx.svc.RunShallowGC(testCtx(t), nil)
	if !errors.Is(err, ErrGCAlreadyRunning) {
		t.Fatalf("err = %v, want ErrGCAlreadyRunning", err)
	}
	fx.svc.endGC()
	// 释放之后应该恢复正常,不会被上面这次拒绝永久卡住。
	if _, err := fx.svc.RunShallowGC(testCtx(t), nil); err != nil {
		t.Fatalf("RunShallowGC after endGC: %v, want nil", err)
	}
}

// TestRunShallowGCProgressCallbackStopsAtFailure 验证进度回调只覆盖"已经
// 处理完"的 zone:zone 1 的物理 Reset 失败时,回调序列应该停在 zone 0 成功
// 之后,不包含 zone 1 这一次。
func TestRunShallowGCProgressCallbackStopsAtFailure(t *testing.T) {
	fx := newFixture(t)
	contentZone0 := seedCommittedContent(t, fx, "dead-zone-0", [][3]uint64{{0, 0, 4096}})
	fileZone0 := seedLiveFileFor(t, fx, testOwnerID, "a.txt", contentZone0)
	dropFileFor(t, fx, testOwnerID, fileZone0)

	contentZone1 := seedCommittedContent(t, fx, "dead-zone-1", [][3]uint64{{1, 0, 4096}})
	fileZone1 := seedLiveFileFor(t, fx, testOwnerID, "b.txt", contentZone1)
	dropFileFor(t, fx, testOwnerID, fileZone1)

	zone1Path := filepath.Join(fx.mountPoint, "seq", "1")
	if err := os.Chmod(zone1Path, 0o444); err != nil {
		t.Fatalf("chmod zone 1 read-only: %v", err)
	}
	t.Cleanup(func() { os.Chmod(zone1Path, 0o644) })

	type tick struct{ done, total int }
	var ticks []tick
	_, err := fx.svc.RunShallowGC(testCtx(t), func(done, total int) {
		ticks = append(ticks, tick{done, total})
	})
	var zoneErr *ZoneResetError
	if !errors.As(err, &zoneErr) {
		t.Fatalf("err = %v, want *ZoneResetError", err)
	}
	want := []tick{{0, 2}, {1, 2}}
	if len(ticks) != len(want) {
		t.Fatalf("ticks = %+v, want %+v (must stop before zone 1's own tick)", ticks, want)
	}
	for i, w := range want {
		if ticks[i] != w {
			t.Errorf("ticks[%d] = %+v, want %+v", i, ticks[i], w)
		}
	}
}
