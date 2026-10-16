// deepgc.go 实现 docs/slices/17-deep-gc.md 描述的深 GC:管理员手动指定存活率
// 阈值和本次执行数量,把已写满、存活率低于阈值的 zone 里仍然存活的段搬到别处
// 腾空后 Reset,弥补浅 GC(gc.go)"zone 里只要还剩一份存活内容就永远回收不了"
// 的局限。候选查询(只读)和执行共用同一套候选池计算(deepGCCandidateZones),
// 保证两次请求口径一致(§5.1)。docs/slices/18-orphan-zone-reclaim.md 在此基础
// 上把候选池扩大到"物理字节数超过 DB 已知最高水位"的孤儿 zone(不管是否已
// 写满,不受阈值限制),管理员对这个扩展无感——同一套接口、同一套执行逻辑。
package zonewrite

import (
	"context"
	"fmt"
	"sort"
	"zonevault/internal/perftrace"

	"github.com/google/uuid"

	"zonevault/internal/faultprobe"
	"zonevault/internal/storage"
)

// DeepGCCandidatesResult 是 DeepGCCandidates 的成功结果,对应
// docs/slices/17-deep-gc.md §4.1 的响应字段。
type DeepGCCandidatesResult struct {
	CandidateZones int
	EstimatedBytes uint64
}

// DeepGCCandidates 是 §3.2/§3.3 的只读候选查询:给定存活率阈值(百分比整数,
// 1-99),返回有多少个已写满的 zone 存活率低于这个阈值。不获取 s.mu(§1 决策
// 7:预览是纯只读扫描,不值得排队等一次真实写入/GC)。available=false 对应
// 零个或多个 status=ok 已登记设备,不是错误。
func (s *Service) DeepGCCandidates(ctx context.Context, thresholdPercent int) (result DeepGCCandidatesResult, available bool, err error) {
	cfg, err := s.resolve()
	if err != nil {
		return DeepGCCandidatesResult{}, false, err
	}

	if err := cfg.checkGCIdentityIntegrity(ctx); err != nil {
		return DeepGCCandidatesResult{}, false, err
	}

	device, mountPoint, ok, err := cfg.findSingleActiveDevice(ctx)
	if err != nil {
		return DeepGCCandidatesResult{}, false, err
	}
	if !ok {
		return DeepGCCandidatesResult{}, false, nil
	}

	_, _, fullZones, sizes, err := scanZoneWriteProgress(mountPoint, device.ZoneSizeBytes)
	if err != nil {
		return DeepGCCandidatesResult{}, false, fmt.Errorf("zonewrite: deep gc scan zones: %w", err)
	}

	zones, _, err := cfg.deepGCCandidateZones(ctx, device.ID, mountPoint, sizes, toZoneSet(fullZones), thresholdPercent, device.ZoneSizeBytes)
	if err != nil {
		return DeepGCCandidatesResult{}, false, fmt.Errorf("zonewrite: deep gc candidate zones: %w", err)
	}

	return DeepGCCandidatesResult{
		CandidateZones: len(zones),
		EstimatedBytes: uint64(len(zones)) * device.ZoneSizeBytes,
	}, true, nil
}

// DeepGCResult 是 RunDeepGC 的执行结果,对应 §3.5/§4.2 的响应字段。
// Failed=true 时 FailedAtIndex/ErrorMessage 才有意义(候选池排序后第几个,
// 1-based)。err 非空只出现在 §3.4 第 1/2 步(还没真正处理任何候选 zone 之前)
// ——一旦进入第 3 步的处理循环,不管处理了几个都通过 Failed 字段表达,不返回
// error(§3.5 相对浅 GC §4 决策 2 的一处不同选择)。
type DeepGCResult struct {
	Reclaimed      int
	BytesReclaimed uint64
	Failed         bool
	FailedAtIndex  int
	ErrorMessage   string
}

// maxDeepGCErrorMessageBytes 对齐 httpapi.maxGCErrorMessageBytes 同一个先例
// (格式化接口 FORMAT_FAILED),截断迁移失败的错误原文。
const maxDeepGCErrorMessageBytes = 2000

// RunDeepGC 执行一次深度回收(§3.4 三步),整个方法在 s.mu 里(和
// RunShallowGC/ConsumeOne 共用同一把全局锁,§1 决策 7)。
//
// onProgress 是 docs/slices/45-gc-execution-progress.md §4 新增的进度回调,
// nil 安全,语义和 RunShallowGC 的同名参数一致:候选池算出实际要处理的
// 数量 n(可能比调用方传入的 count 小)后先调用一次 onProgress(0, n)建立
// 总数,之后每处理完一个候选 zone(不管是否真的被物理 Reset)调用一次,
// done 递增;n==0 时不调用。第 1 步账本清理触及的 zone(和候选池是两回事)
// 不计入这条进度——那部分是"顺手清理",不是这次执行数量选中的候选,前端
// 确认过的进度条只反映"本次执行数量"这个分母(docs/slices/
// 45-gc-execution-progress.md §3)。
func (s *Service) RunDeepGC(ctx context.Context, thresholdPercent, count int, onProgress func(done, total int)) (DeepGCResult, error) {
	if !s.beginGC() {
		return DeepGCResult{}, ErrGCAlreadyRunning
	}
	defer s.endGC()
	if perftrace.Enabled {
		perftrace.Event("gc_wait_reads", "deep", "", 0, "")
		defer perftrace.Event("gc_end", "deep", "", 0, "")
	}

	release, err := s.contentReads.acquire(ctx, true)
	if err != nil {
		return DeepGCResult{}, err
	}
	defer release()
	if perftrace.Enabled {
		perftrace.Event("gc_wait_write", "deep", "", 0, "")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if perftrace.Enabled {
		perftrace.Event("gc_executing", "deep", "", 0, "")
	}

	cfg, err := s.resolve()
	if err != nil {
		return DeepGCResult{}, err
	}

	if err := cfg.checkGCIdentityIntegrity(ctx); err != nil {
		return DeepGCResult{}, err
	}

	device, mountPoint, ok, err := cfg.findSingleActiveDevice(ctx)
	if err != nil {
		return DeepGCResult{}, err
	}
	if !ok {
		return DeepGCResult{}, ErrNoWritableDevice
	}

	// 第 1 步:账本清理,保证接下来选中的 zone 里现存的段都是确实存活的。
	// 账本清理不区分死内容原来落在哪种 zone——如果被清理的 zone 因此变空,
	// 必须像浅 GC 一样立即物理 Reset(复用 gc.go 同一段 touched→zoneIsEmpty
	// →resetZone 逻辑):这个 zone 很可能不是"已写满",不会进第 2 步的候选池,
	// 一旦这里跳过,账本记录已经不在了,浅 GC 以后也发现不了它,这个 zone
	// 会永久卡在"有真实字节但零 DB 记录"的孤儿状态,谁都回收不了。
	touched, err := cfg.reclaimDeadContentLedger(ctx, device.ID)
	if err != nil {
		return DeepGCResult{}, fmt.Errorf("zonewrite: deep gc ledger cleanup: %w", err)
	}
	touchedZones := make([]uint64, 0, len(touched))
	for zone := range touched {
		touchedZones = append(touchedZones, zone)
	}
	sort.Slice(touchedZones, func(i, j int) bool { return touchedZones[i] < touchedZones[j] })
	for _, zone := range touchedZones {
		empty, err := cfg.zoneIsEmpty(ctx, device.ID, zone)
		if err != nil {
			return DeepGCResult{}, fmt.Errorf("zonewrite: deep gc check zone %d after ledger cleanup: %w", zone, err)
		}
		if !empty {
			continue
		}
		if err := resetZone(mountPoint, zone); err != nil {
			return DeepGCResult{}, &ZoneResetError{Zone: zone, Err: err}
		}
	}

	// 第 2 步:重新计算候选池,不复用查询候选阶段的旧结果。
	_, _, fullZones, sizes, err := scanZoneWriteProgress(mountPoint, device.ZoneSizeBytes)
	if err != nil {
		return DeepGCResult{}, fmt.Errorf("zonewrite: deep gc scan zones: %w", err)
	}
	zones, _, err := cfg.deepGCCandidateZones(ctx, device.ID, mountPoint, sizes, toZoneSet(fullZones), thresholdPercent, device.ZoneSizeBytes)
	if err != nil {
		return DeepGCResult{}, fmt.Errorf("zonewrite: deep gc candidate zones: %w", err)
	}

	n := count
	if n > len(zones) {
		n = len(zones)
	}

	if n > 0 && onProgress != nil {
		onProgress(0, n)
	}

	// 第 3 步:逐个执行迁移。任一步失败即停止,已经成功回收的 zone 保留,
	// 不回滚(§1 决策 5)。
	result := DeepGCResult{}
	fail := func(index int, err error) (DeepGCResult, error) {
		result.BytesReclaimed = uint64(result.Reclaimed) * device.ZoneSizeBytes
		result.Failed = true
		result.FailedAtIndex = index + 1
		msg := err.Error()
		if len(msg) > maxDeepGCErrorMessageBytes {
			msg = msg[:maxDeepGCErrorMessageBytes]
		}
		result.ErrorMessage = msg
		return result, nil
	}
	for i := 0; i < n; i++ {
		zone := zones[i]
		if err := cfg.migrateZoneSegments(ctx, device.ID, mountPoint, zone, device.ZoneSizeBytes); err != nil {
			return fail(i, err)
		}
		empty, err := cfg.zoneIsEmpty(ctx, device.ID, zone)
		if err != nil {
			return fail(i, fmt.Errorf("check zone %d emptied: %w", zone, err))
		}
		if !empty {
			// 已持有写锁且目标排除了源；仍有引用说明迁移未完成，不能冒充成功。
			return fail(i, fmt.Errorf("zone %d still has segments after migration", zone))
		}
		if err := resetZone(mountPoint, zone); err != nil {
			return fail(i, &ZoneResetError{Zone: zone, Err: err})
		}
		result.Reclaimed++
		if onProgress != nil {
			onProgress(i+1, n)
		}
	}
	result.BytesReclaimed = uint64(result.Reclaimed) * device.ZoneSizeBytes
	return result, nil
}

func toZoneSet(zones []uint64) map[uint64]struct{} {
	set := make(map[uint64]struct{}, len(zones))
	for _, z := range zones {
		set[z] = struct{}{}
	}
	return set
}

// deepGCCandidateZones 是 §3.1(docs/slices/18-orphan-zone-reclaim.md)候选池
// 计算的唯一实现,DeepGCCandidates(只读)和 RunDeepGC 第 2 步(执行时重新
// 计算)都调用它,避免两处口径漂移。sizes 覆盖设备上所有非空闲 zone(已写满
// ∪ 部分写入)的真实物理字节数,fullZones 是其中"已写满"的子集(键集合是
// sizes 的子集)。
//
// 候选分两类,取并集:
//  1. 孤儿 zone——物理字节数超过 DB 已知的最高水位(不管已写满还是部分
//     写入,不受阈值限制,决策 3/4):物理上确定存在 DB 完全不知情的字节,
//     不是"值不值得搬"的经济权衡。
//  2. 已写满、存活率低于阈值的 zone(切片 17 原有规则,决策 2 保留)。
//
// 返回顺序:孤儿 zone 分组排最前面,其后是第 2 类候选,组内都按存活字节从
// 少到多排序(决策 5:搬移成本最低的优先)。
func (cfg *resolved) deepGCCandidateZones(ctx context.Context, deviceRowID uuid.UUID, mountPoint string,
	sizes map[uint64]uint64, fullZones map[uint64]struct{}, thresholdPercent int, zoneSizeBytes uint64) (zones []uint64, liveBytes map[uint64]uint64, err error) {

	// 只查本包自己的两张账本表,存活判定问 internal/files 要(理由见 gc.go
	// deadContentIDs),per-zone 的聚合改在 Go 里折叠。
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT s.zone, s.`offset`, s.length, c.id, c.status"+
			" FROM `%s` s JOIN `%s` c ON c.id = s.content_id"+
			" WHERE c.device_id = ?",
		cfg.zoneContentSegmentsTable, cfg.zoneContentsTable), deviceRowID[:])
	if err != nil {
		return nil, nil, fmt.Errorf("query zone segments: %w", err)
	}
	defer rows.Close()

	type segRow struct {
		zone, offset, length uint64
		contentID            uuid.UUID
		status               string
	}
	var segs []segRow
	for rows.Next() {
		var r segRow
		if err := rows.Scan(&r.zone, &r.offset, &r.length, &r.contentID, &r.status); err != nil {
			return nil, nil, fmt.Errorf("scan zone segment row: %w", err)
		}
		segs = append(segs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate zone segment rows: %w", err)
	}

	// high_water 刻意不按 status/存活性过滤:只要 DB 里存在任何一行 segment
	// (哪怕是还没提交的 pending 行,哪怕对应内容已经逻辑死亡但账本还没
	// 清理)落在这个偏移范围,这段物理空间就"被认领过",不算孤儿——真正的
	// 孤儿判定标准是"DB 完全不知情",不是"DB 知情但内容已死"(那是 liveBytes
	// 驱动的第 2 类候选在管)。
	inUse := cfg.files.ContentIDsInUse()
	liveBytes = make(map[uint64]uint64)
	highWater := make(map[uint64]uint64)
	for _, r := range segs {
		if _, ok := liveBytes[r.zone]; !ok {
			liveBytes[r.zone] = 0 // 只有 pending/已死段的 zone 也要成键,和原 GROUP BY 口径一致
		}
		if _, live := inUse[r.contentID]; live && r.status == "committed" {
			liveBytes[r.zone] += r.length
		}
		if water := r.offset + r.length; water > highWater[r.zone] {
			highWater[r.zone] = water
		}
	}

	// 对齐口径必须和写入补零用的是同一个,否则物理大小和 DB 高水位没法比。
	alignment := storage.NewZoneFS(mountPoint).Alignment()
	var orphanZones, thresholdZones []uint64
	for zone, physical := range sizes {
		expected := alignUp(highWater[zone], alignment) // 该 zone 没有任何 segment 行时 highWater=0
		if physical > expected {
			orphanZones = append(orphanZones, zone)
			continue
		}
		if _, full := fullZones[zone]; !full {
			continue
		}
		live := liveBytes[zone] // 该 zone 在账本里一行 segment 都没有时缺键,视为 0
		if live*100 < uint64(thresholdPercent)*zoneSizeBytes {
			thresholdZones = append(thresholdZones, zone)
		}
	}

	byLiveBytesAsc := func(list []uint64) {
		sort.Slice(list, func(i, j int) bool {
			if liveBytes[list[i]] != liveBytes[list[j]] {
				return liveBytes[list[i]] < liveBytes[list[j]]
			}
			return list[i] < list[j] // 存活字节相同时按编号稳定排序
		})
	}
	byLiveBytesAsc(orphanZones)
	byLiveBytesAsc(thresholdZones)

	zones = append(orphanZones, thresholdZones...)
	return zones, liveBytes, nil
}

// zoneSegmentRow 是 migrateZoneSegments 逐段搬迁要用到的最小字段集。
type zoneSegmentRow struct {
	ID     uuid.UUID
	Offset uint64
	Length uint64
}

func (cfg *resolved) segmentsInZone(ctx context.Context, deviceRowID uuid.UUID, zone uint64) ([]zoneSegmentRow, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT s.id, s.`offset`, s.length FROM `%s` s JOIN `%s` c ON c.id = s.content_id"+
			" WHERE s.zone = ? AND c.device_id = ?",
		cfg.zoneContentSegmentsTable, cfg.zoneContentsTable), zone, deviceRowID[:])
	if err != nil {
		return nil, fmt.Errorf("list zone %d segments: %w", zone, err)
	}
	defer rows.Close()
	var segs []zoneSegmentRow
	for rows.Next() {
		var s zoneSegmentRow
		if err := rows.Scan(&s.ID, &s.Offset, &s.Length); err != nil {
			return nil, fmt.Errorf("scan zone %d segment: %w", zone, err)
		}
		segs = append(segs, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate zone %d segments: %w", zone, err)
	}
	return segs, nil
}

// migrateZoneSegments 是 §3.4 第 3 步对单个候选 zone 的处理:把这个 zone
// 现存的每个段逐一搬到别处。任一段失败即返回 error,已经切换成功的段不受
// 影响(§1 决策 5)。
func (cfg *resolved) migrateZoneSegments(ctx context.Context, deviceRowID uuid.UUID, mountPoint string, zone, zoneSizeBytes uint64) error {
	segs, err := cfg.segmentsInZone(ctx, deviceRowID, zone)
	if err != nil {
		return fmt.Errorf("zonewrite: deep gc list zone %d segments: %w", zone, err)
	}
	for _, seg := range segs {
		if err := cfg.migrateOneSegment(ctx, mountPoint, zone, seg, zoneSizeBytes); err != nil {
			return err
		}
	}
	return nil
}

// migrateOneSegment 是 §5.2 描述的单段搬迁步骤:分配新位置 → 读旧字节 →
// 写入新位置 → 原子 UPDATE 这一行的 (zone, offset)。读写都走
// storage.ZoneFS,对齐补零、O_DIRECT 这些细节不在本包重复一遍。
func (cfg *resolved) migrateOneSegment(ctx context.Context, mountPoint string, oldZone uint64, seg zoneSegmentRow, zoneSizeBytes uint64) error {
	newSeg, err := allocateContiguousSegment(mountPoint, seg.Length, zoneSizeBytes, oldZone)
	if err != nil {
		return fmt.Errorf("zonewrite: allocate migration target for segment %s: %w", seg.ID, err)
	}

	zfs := storage.NewZoneFS(mountPoint)
	src, err := zfs.OpenSection(oldZone, seg.Offset, seg.Length)
	if err != nil {
		return fmt.Errorf("zonewrite: read source segment %s: %w", seg.ID, err)
	}
	werr := zfs.AppendFrom(newSeg.Zone, src, newSeg.Length)
	closeErr := src.Close()
	if werr != nil {
		return fmt.Errorf("zonewrite: write migrated segment %s: %w", seg.ID, werr)
	}
	if closeErr != nil {
		return fmt.Errorf("zonewrite: close source zone %d after read: %w", oldZone, closeErr)
	}
	if faultprobe.Enabled {
		if err := faultprobe.Check("gc.before-switch", map[string]any{"segment": seg.ID, "oldZone": oldZone, "newZone": newSeg.Zone, "offset": newSeg.Offset}); err != nil {
			return err
		}
	}

	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET zone = ?, `offset` = ? WHERE id = ?", cfg.zoneContentSegmentsTable),
		newSeg.Zone, newSeg.Offset, seg.ID[:]); err != nil {
		return fmt.Errorf("zonewrite: switch segment %s to new location: %w", seg.ID, err)
	}
	if faultprobe.Enabled {
		faultprobe.Hit("gc.switched", map[string]any{"segment": seg.ID, "oldZone": oldZone, "newZone": newSeg.Zone, "offset": newSeg.Offset})
	}
	return nil
}
