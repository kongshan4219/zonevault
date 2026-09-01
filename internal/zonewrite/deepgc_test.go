// deepgc_test.go 覆盖 docs/slices/17-deep-gc.md 描述的深 GC。和 gc_test.go/
// usage_test.go 同一个思路:直接构造合成 zone_contents/zone_content_segments
// 行,配合 writeZoneBytes/zoneFileSize 精确控制"哪个 zone 已写满、存活多少
// 字节"。多数测试把 zone_size_bytes 改小(setZoneSizeBytes),让存活率的边界
// 数值好算、测试数据量小。
package zonewrite

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// setZoneSizeBytes 覆盖 fixture 默认的 testDeviceZoneSizeBytes(256MiB太大,
// 不适合按百分比精确构造存活率边界),真实 zone 文件大小仍然由测试自己按需
// 用 writeZoneBytes 摆放,不受这个值本身约束——deepGCCandidateZones 只是把
// 它当除数用于比例计算,以及 findSingleActiveDevice 每次现场查库,改这一行
// 立刻对所有后续调用生效。
func setZoneSizeBytes(t *testing.T, fx *fixture, size uint64) {
	t.Helper()
	if _, err := fx.db.ExecContext(testCtx(t), "UPDATE `"+fx.prefix+"devices` SET zone_size_bytes = ? WHERE id = ?", size, fx.deviceRowID); err != nil {
		t.Fatalf("set zone_size_bytes: %v", err)
	}
}

// markZoneFull 用 usage_test.go 同一个手法:在 zoneSize-1 处写 1 字节,把
// 真实文件大小推到 zoneSize,让 os.Stat 判定这个 zone"已写满",和它里面实际
// 记录了多少存活字节完全独立。
func markZoneFull(t *testing.T, fx *fixture, zone, zoneSize uint64) {
	t.Helper()
	writeZoneBytes(t, fx.mountPoint, zone, zoneSize-1, 1)
}

func TestDeepGCCandidatesFiltersBySurvivalThresholdAndFullOnly(t *testing.T) {
	fx := newFixture(t)
	setZoneSizeBytes(t, fx, 8192)

	// zone 0:已写满,存活率 25%(2048/8192)——低于 50% 阈值,是候选。
	c0 := seedCommittedContent(t, fx, "zone0-live", [][3]uint64{{0, 0, 2048}})
	seedLiveFileFor(t, fx, 1, "z0.txt", c0)
	markZoneFull(t, fx, 0, 8192)

	// zone 1:已写满,存活率 75%(6144/8192)——高于阈值,不是候选。
	c1 := seedCommittedContent(t, fx, "zone1-live", [][3]uint64{{1, 0, 6144}})
	seedLiveFileFor(t, fx, 1, "z1.txt", c1)
	markZoneFull(t, fx, 1, 8192)

	// zone 2:已写满,存活率恰好 50%——不严格低于阈值,不是候选。
	c2 := seedCommittedContent(t, fx, "zone2-live", [][3]uint64{{2, 0, 4096}})
	seedLiveFileFor(t, fx, 1, "z2.txt", c2)
	markZoneFull(t, fx, 2, 8192)

	// zone 3:存活率很低(12.5%)但没写满(partial),不是候选。
	c3 := seedCommittedContent(t, fx, "zone3-live", [][3]uint64{{3, 0, 1024}})
	seedLiveFileFor(t, fx, 1, "z3.txt", c3)

	result, available, err := fx.svc.DeepGCCandidates(testCtx(t), 50)
	if err != nil {
		t.Fatalf("DeepGCCandidates: %v", err)
	}
	if !available {
		t.Fatalf("available = false, want true")
	}
	if result.CandidateZones != 1 {
		t.Errorf("CandidateZones = %d, want 1 (only zone 0)", result.CandidateZones)
	}
	if result.EstimatedBytes != 8192 {
		t.Errorf("EstimatedBytes = %d, want 8192", result.EstimatedBytes)
	}
}

func TestDeepGCCandidatesUnavailableWhenZeroActiveDevices(t *testing.T) {
	fx := newFixture(t)
	if _, err := fx.db.ExecContext(testCtx(t), "DELETE FROM `"+fx.prefix+"devices`"); err != nil {
		t.Fatalf("delete devices: %v", err)
	}
	result, available, err := fx.svc.DeepGCCandidates(testCtx(t), 50)
	if err != nil {
		t.Fatalf("DeepGCCandidates: %v, want nil error", err)
	}
	if available {
		t.Fatalf("available = true, want false")
	}
	if result != (DeepGCCandidatesResult{}) {
		t.Errorf("result = %+v, want zero value", result)
	}
}

func TestDeepGCCandidatesUnavailableWhenMultipleActiveDevices(t *testing.T) {
	fx := newFixture(t)
	addSecondOkDevice(t, fx)
	_, available, err := fx.svc.DeepGCCandidates(testCtx(t), 50)
	if err != nil {
		t.Fatalf("DeepGCCandidates: %v, want nil error", err)
	}
	if available {
		t.Fatalf("available = true, want false")
	}
}

// TestDeepGCQueryAndExecuteCandidateCountsMatch 验证 §3 强调的"查询候选"和
// "执行"必须口径一致:count 给够大,RunDeepGC 实际处理的候选数应该等于
// DeepGCCandidates 报告的数量。
func TestDeepGCQueryAndExecuteCandidateCountsMatch(t *testing.T) {
	fx := newFixture(t)
	setZoneSizeBytes(t, fx, 8192)

	c0 := seedCommittedContent(t, fx, "cheap", [][3]uint64{{0, 0, 1024}})
	seedLiveFileFor(t, fx, 1, "cheap.txt", c0)
	markZoneFull(t, fx, 0, 8192)

	c1 := seedCommittedContent(t, fx, "pricier", [][3]uint64{{1, 0, 3000}})
	seedLiveFileFor(t, fx, 1, "pricier.txt", c1)
	markZoneFull(t, fx, 1, 8192)

	candidates, available, err := fx.svc.DeepGCCandidates(testCtx(t), 90)
	if err != nil {
		t.Fatalf("DeepGCCandidates: %v", err)
	}
	if !available {
		t.Fatalf("available = false, want true")
	}
	if candidates.CandidateZones != 2 {
		t.Fatalf("CandidateZones = %d, want 2", candidates.CandidateZones)
	}

	result, err := fx.svc.RunDeepGC(testCtx(t), 90, 100)
	if err != nil {
		t.Fatalf("RunDeepGC: %v", err)
	}
	if result.Failed {
		t.Fatalf("unexpected failure: %s", result.ErrorMessage)
	}
	if result.Reclaimed != candidates.CandidateZones {
		t.Errorf("Reclaimed = %d, want %d (match query candidates)", result.Reclaimed, candidates.CandidateZones)
	}
}

// TestRunDeepGCMigratesCheapestZoneFirstAndPreservesContent 验证决策 3(按
// 存活字节从少到多排序)和迁移本身的数据完整性:count=1 时只有更便宜的
// zone 0 被处理,zone 1 原样不变;zone 0 的内容搬完之后仍然可以通过
// ResolveContent/WriteContent 读出原始字节。
func TestRunDeepGCMigratesCheapestZoneFirstAndPreservesContent(t *testing.T) {
	fx := newFixture(t)
	setZoneSizeBytes(t, fx, 8192)

	c0 := seedCommittedContent(t, fx, "cheap", [][3]uint64{{0, 0, 2048}})
	seedLiveFileFor(t, fx, 1, "cheap.txt", c0)
	markZoneFull(t, fx, 0, 8192)

	c1 := seedCommittedContent(t, fx, "expensive", [][3]uint64{{1, 0, 4000}})
	seedLiveFileFor(t, fx, 1, "expensive.txt", c1)
	markZoneFull(t, fx, 1, 8192)
	// zone 2、zone 3 留空作迁移目标。

	result, err := fx.svc.RunDeepGC(testCtx(t), 90, 1)
	if err != nil {
		t.Fatalf("RunDeepGC: %v", err)
	}
	if result.Failed {
		t.Fatalf("unexpected failure: %s", result.ErrorMessage)
	}
	if result.Reclaimed != 1 {
		t.Fatalf("Reclaimed = %d, want 1", result.Reclaimed)
	}
	if result.BytesReclaimed != 8192 {
		t.Errorf("BytesReclaimed = %d, want 8192", result.BytesReclaimed)
	}

	if size := zoneFileSize(t, fx.mountPoint, 0); size != 0 {
		t.Errorf("zone 0 size = %d, want 0 (reset, cheapest candidate processed first)", size)
	}
	if size := zoneFileSize(t, fx.mountPoint, 1); size != 8192 {
		t.Errorf("zone 1 size = %d, want unchanged 8192 (count=1 exhausted on cheaper zone 0)", size)
	}

	loc, found, ok, err := fx.svc.ResolveContent(testCtx(t), c0)
	if err != nil {
		t.Fatalf("ResolveContent: %v", err)
	}
	if !found || !ok {
		t.Fatalf("ResolveContent: found=%v ok=%v, want true/true", found, ok)
	}
	var buf bytes.Buffer
	if err := WriteContent(&buf, loc); err != nil {
		t.Fatalf("WriteContent: %v", err)
	}
	if want := bytes.Repeat([]byte{0xAB}, 2048); !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("migrated content mismatch: got %d bytes, want %d bytes of 0xAB", buf.Len(), len(want))
	}
}

// TestRunDeepGCCleansDeadLedgerBeforeComputingCandidates 验证 §3.2 的修正
// 结论落到了执行路径上:zone 里混有死内容和存活内容,死内容不应该被算进
// "存活字节",执行时会先做账本清理(§3.4 第一步),死内容那部分对应的
// zone_content_segments 行会被删掉。
func TestRunDeepGCCleansDeadLedgerBeforeComputingCandidates(t *testing.T) {
	fx := newFixture(t)
	setZoneSizeBytes(t, fx, 8192)

	live := seedCommittedContent(t, fx, "live-part", [][3]uint64{{0, 0, 1024}})
	seedLiveFileFor(t, fx, 1, "keep.txt", live)

	dead := seedCommittedContent(t, fx, "dead-part", [][3]uint64{{0, 1024, 5000}})
	deadFileID := seedLiveFileFor(t, fx, 1, "drop.txt", dead)
	if ferr := fx.files.Delete(testCtx(t), 1, deadFileID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}
	markZoneFull(t, fx, 0, 8192)

	// 死内容清理前,存活率(按未清理前的口径 6024/8192=73.5%)会显得偏高;
	// 清理后应该只剩 1024/8192=12.5%,明显低于阈值,是候选并被处理。
	result, err := fx.svc.RunDeepGC(testCtx(t), 50, 10)
	if err != nil {
		t.Fatalf("RunDeepGC: %v", err)
	}
	if result.Failed {
		t.Fatalf("unexpected failure: %s", result.ErrorMessage)
	}
	if result.Reclaimed != 1 {
		t.Fatalf("Reclaimed = %d, want 1 (zone 0 should qualify once dead content is excluded)", result.Reclaimed)
	}
	assertZoneContentsCount(t, fx, dead, 0)
	assertZoneContentsCount(t, fx, live, 1)
}

// TestRunDeepGCResetsFullyDeadZoneEvenWhenNotACandidate 是真实设备上复现过
// 的问题的回归用例:zone 不是"已写满"(partial),里面唯一的内容被删除后
// 执行深度回收——账本清理(§3.4 第一步)会把这份死内容删掉,但这个 zone
// 从来不会出现在"已写满"候选池里(决策 2)。如果第一步删完账本不立即检查
// 是否已空并 Reset,这个 zone 就会永久变成"有真实字节、零 DB 记录"的孤儿:
// 浅 GC 以后也发现不了它(账本已经不在了),深 GC 候选池也选不中它(不是
// full zone),谁都回收不了。
func TestRunDeepGCResetsFullyDeadZoneEvenWhenNotACandidate(t *testing.T) {
	fx := newFixture(t)
	setZoneSizeBytes(t, fx, 8192)

	// zone 0 只写了一半,不满足"已写满",不会进入深 GC 候选池——不调用
	// markZoneFull,真实字节 4096 < zoneSize 8192,保持 partial。
	c0 := seedCommittedContent(t, fx, "half-written-then-deleted", [][3]uint64{{0, 0, 4096}})
	fileID := seedLiveFileFor(t, fx, 1, "a.txt", c0)
	if ferr := fx.files.Delete(testCtx(t), 1, fileID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	result, err := fx.svc.RunDeepGC(testCtx(t), 50, 10)
	if err != nil {
		t.Fatalf("RunDeepGC: %v", err)
	}
	if result.Failed {
		t.Fatalf("unexpected failure: %s", result.ErrorMessage)
	}
	// zone 0 从来不是候选(不是 full zone),Reclaimed 应该是 0——但它必须
	// 被账本清理阶段的收尾逻辑物理 Reset,不能变成孤儿。
	if result.Reclaimed != 0 {
		t.Errorf("Reclaimed = %d, want 0 (zone 0 is not a full-zone candidate)", result.Reclaimed)
	}
	assertZoneContentsCount(t, fx, c0, 0)
	if size := zoneFileSize(t, fx.mountPoint, 0); size != 0 {
		t.Errorf("zone 0 size = %d, want 0 (must be reset even though it never became a deep-GC candidate)", size)
	}
}

func TestRunDeepGCNoOpWhenNoCandidates(t *testing.T) {
	fx := newFixture(t)
	setZoneSizeBytes(t, fx, 8192)

	c0 := seedCommittedContent(t, fx, "mostly-live", [][3]uint64{{0, 0, 7000}})
	seedLiveFileFor(t, fx, 1, "a.txt", c0)
	markZoneFull(t, fx, 0, 8192)

	result, err := fx.svc.RunDeepGC(testCtx(t), 50, 10)
	if err != nil {
		t.Fatalf("RunDeepGC: %v", err)
	}
	if result.Failed || result.Reclaimed != 0 || result.BytesReclaimed != 0 {
		t.Errorf("result = %+v, want zero/no-op result", result)
	}
}

// TestRunDeepGCPartialFailureKeepsPriorReclaims 和 gc_test.go
// TestRunShallowGCPartialFailureKeepsPriorReclaims 同一个手法:chmod 掉第二
// 个候选 zone 的源文件读权限逼一次真实 I/O 失败,验证已经成功迁移的 zone 0
// 不受影响、不回滚(§1 决策 5)。
func TestRunDeepGCPartialFailureKeepsPriorReclaims(t *testing.T) {
	fx := newFixture(t)
	setZoneSizeBytes(t, fx, 4096)

	c0 := seedCommittedContent(t, fx, "cheap-ok", [][3]uint64{{0, 0, 1024}})
	seedLiveFileFor(t, fx, 1, "ok.txt", c0)
	markZoneFull(t, fx, 0, 4096)

	c1 := seedCommittedContent(t, fx, "pricier-broken", [][3]uint64{{1, 0, 2048}})
	seedLiveFileFor(t, fx, 1, "broken.txt", c1)
	markZoneFull(t, fx, 1, 4096)

	zone1Path := filepath.Join(fx.mountPoint, "seq", "1")
	if err := os.Chmod(zone1Path, 0o000); err != nil {
		t.Fatalf("chmod zone 1 unreadable: %v", err)
	}
	t.Cleanup(func() { os.Chmod(zone1Path, 0o644) })

	result, err := fx.svc.RunDeepGC(testCtx(t), 90, 2)
	if err != nil {
		t.Fatalf("RunDeepGC: %v, want nil error (failure reported via result fields, §3.5)", err)
	}
	if !result.Failed {
		t.Fatalf("result.Failed = false, want true (zone 1 source unreadable)")
	}
	if result.Reclaimed != 1 {
		t.Errorf("Reclaimed = %d, want 1 (zone 0 succeeded before zone 1 failed)", result.Reclaimed)
	}
	if result.BytesReclaimed != 4096 {
		t.Errorf("BytesReclaimed = %d, want 4096", result.BytesReclaimed)
	}
	if result.FailedAtIndex != 2 {
		t.Errorf("FailedAtIndex = %d, want 2 (second candidate in sorted order)", result.FailedAtIndex)
	}
	if result.ErrorMessage == "" {
		t.Errorf("ErrorMessage is empty, want a description of the failure")
	}
	if size := zoneFileSize(t, fx.mountPoint, 0); size != 0 {
		t.Errorf("zone 0 size = %d, want 0 (already reset, stays reset despite later failure)", size)
	}
	// c0/c1 都还活着(被文件引用),迁移只搬物理位置,账本行本身不删——和浅 GC
	// 删死内容账本是两回事。c0 应该已经搬到别处、仍然可读。
	assertZoneContentsCount(t, fx, c0, 1)
	assertZoneContentsCount(t, fx, c1, 1)
	loc, found, ok, err := fx.svc.ResolveContent(testCtx(t), c0)
	if err != nil {
		t.Fatalf("ResolveContent(c0): %v", err)
	}
	if !found || !ok {
		t.Fatalf("ResolveContent(c0): found=%v ok=%v, want true/true", found, ok)
	}
	var buf bytes.Buffer
	if err := WriteContent(&buf, loc); err != nil {
		t.Fatalf("WriteContent(c0): %v", err)
	}
	if want := bytes.Repeat([]byte{0xAB}, 1024); !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("c0 content after migration mismatch: got %d bytes, want %d bytes of 0xAB", buf.Len(), len(want))
	}
}

func TestRunDeepGCErrNoWritableDeviceWhenZeroActiveDevices(t *testing.T) {
	fx := newFixture(t)
	if _, err := fx.db.ExecContext(testCtx(t), "DELETE FROM `"+fx.prefix+"devices`"); err != nil {
		t.Fatalf("delete devices: %v", err)
	}
	_, err := fx.svc.RunDeepGC(testCtx(t), 50, 10)
	if !errors.Is(err, ErrNoWritableDevice) {
		t.Fatalf("err = %v, want ErrNoWritableDevice", err)
	}
}

func TestRunDeepGCErrNoWritableDeviceWhenMultipleActiveDevices(t *testing.T) {
	fx := newFixture(t)
	addSecondOkDevice(t, fx)
	_, err := fx.svc.RunDeepGC(testCtx(t), 50, 10)
	if !errors.Is(err, ErrNoWritableDevice) {
		t.Fatalf("err = %v, want ErrNoWritableDevice", err)
	}
}

// TestAllocateContiguousSegmentRejectsSplitAcrossZones 验证 §1 决策 4:
// 找不到能整段放下的单个 zone 时报错,不会像 AllocateSegments 那样拆到多个
// zone 里。
func TestAllocateContiguousSegmentRejectsSplitAcrossZones(t *testing.T) {
	fx := newFixture(t)
	// 4 个合成 zone,每个 8192 字节,全部只剩 4096 字节可用空间(不足以单个
	// zone 装下一份 6000 字节的段,即便 4 个 zone 加起来空间绰绰有余)。
	for zone := uint64(0); zone < 4; zone++ {
		writeZoneBytes(t, fx.mountPoint, zone, 0, 4096)
	}
	_, err := allocateContiguousSegment(fx.mountPoint, 6000, 8192)
	if err == nil {
		t.Fatalf("allocateContiguousSegment: want error, got nil (should not split across zones)")
	}
}

func TestAllocateContiguousSegmentFindsFirstFittingZone(t *testing.T) {
	fx := newFixture(t)
	writeZoneBytes(t, fx.mountPoint, 0, 0, 8192) // zone 0 写满
	seg, err := allocateContiguousSegment(fx.mountPoint, 1024, 8192)
	if err != nil {
		t.Fatalf("allocateContiguousSegment: %v", err)
	}
	if seg.Zone != 1 {
		t.Errorf("Zone = %d, want 1 (zone 0 已写满,应该跳到下一个)", seg.Zone)
	}
	if seg.Offset != 0 {
		t.Errorf("Offset = %d, want 0", seg.Offset)
	}
	if seg.Length != 1024 {
		t.Errorf("Length = %d, want 1024", seg.Length)
	}
}
