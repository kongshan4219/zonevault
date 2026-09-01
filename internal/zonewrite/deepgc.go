// deepgc.go 实现 docs/slices/17-deep-gc.md 描述的深 GC:管理员手动指定存活率
// 阈值和本次执行数量,把已写满、存活率低于阈值的 zone 里仍然存活的段搬到别处
// 腾空后 Reset,弥补浅 GC(gc.go)"zone 里只要还剩一份存活内容就永远回收不了"
// 的局限。候选查询(只读)和执行共用同一套候选池计算(deepGCCandidateZones),
// 保证两次请求口径一致(§5.1)。
package zonewrite

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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

	device, mountPoint, ok, err := cfg.findSingleActiveDevice(ctx)
	if err != nil {
		return DeepGCCandidatesResult{}, false, err
	}
	if !ok {
		return DeepGCCandidatesResult{}, false, nil
	}

	_, _, fullZones, err := scanZoneWriteProgress(mountPoint, device.ZoneSizeBytes)
	if err != nil {
		return DeepGCCandidatesResult{}, false, fmt.Errorf("zonewrite: deep gc scan zones: %w", err)
	}

	zones, _, err := cfg.deepGCCandidateZones(ctx, device.ID, toZoneSet(fullZones), thresholdPercent, device.ZoneSizeBytes)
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
func (s *Service) RunDeepGC(ctx context.Context, thresholdPercent, count int) (DeepGCResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg, err := s.resolve()
	if err != nil {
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
	_, _, fullZones, err := scanZoneWriteProgress(mountPoint, device.ZoneSizeBytes)
	if err != nil {
		return DeepGCResult{}, fmt.Errorf("zonewrite: deep gc scan zones: %w", err)
	}
	zones, _, err := cfg.deepGCCandidateZones(ctx, device.ID, toZoneSet(fullZones), thresholdPercent, device.ZoneSizeBytes)
	if err != nil {
		return DeepGCResult{}, fmt.Errorf("zonewrite: deep gc candidate zones: %w", err)
	}

	n := count
	if n > len(zones) {
		n = len(zones)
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
			// 理论上不会发生:migrateZoneSegments 成功即代表这个 zone 涉及的
			// 全部段都已经切换到新位置,留在原地的只可能是迁移过程中新落进
			// 来的段——但决策 2 已经排除了 partial/idle zone 被正常写入路径
			// 选中的可能,只是多一层防御,不当错误处理。
			continue
		}
		if err := resetZone(mountPoint, zone); err != nil {
			return fail(i, &ZoneResetError{Zone: zone, Err: err})
		}
		result.Reclaimed++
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

// deepGCCandidateZones 是 §3.2 候选池计算的唯一实现,DeepGCCandidates(只读)
// 和 RunDeepGC 第 2 步(执行时重新计算)都调用它,避免两处口径漂移。返回按
// 存活字节从少到多排序的 zone 编号(决策 3:搬移成本最低的优先)和它们各自
// 的存活字节数。
func (cfg *resolved) deepGCCandidateZones(ctx context.Context, deviceRowID uint64,
	fullZones map[uint64]struct{}, thresholdPercent int, zoneSizeBytes uint64) (zones []uint64, liveBytes map[uint64]uint64, err error) {

	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT s.zone, SUM(s.length) AS live_bytes"+
			" FROM `%s` s JOIN `%s` c ON c.id = s.content_id"+
			" WHERE c.device_id = ? AND c.status = 'committed'"+
			"   AND EXISTS (SELECT 1 FROM `%s` f WHERE f.content_id = c.id)"+
			" GROUP BY s.zone",
		cfg.zoneContentSegmentsTable, cfg.zoneContentsTable, cfg.filesTable), deviceRowID)
	if err != nil {
		return nil, nil, fmt.Errorf("query live bytes per zone: %w", err)
	}
	defer rows.Close()

	liveBytes = make(map[uint64]uint64)
	for rows.Next() {
		var zone, bytes uint64
		if err := rows.Scan(&zone, &bytes); err != nil {
			return nil, nil, fmt.Errorf("scan live bytes row: %w", err)
		}
		liveBytes[zone] = bytes
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate live bytes rows: %w", err)
	}

	for zone := range fullZones {
		live := liveBytes[zone] // 已写满但完全没有存活段的 zone 在这条 SQL 里不会出现,视为 0
		if live*100 < uint64(thresholdPercent)*zoneSizeBytes {
			zones = append(zones, zone)
		}
	}
	sort.Slice(zones, func(i, j int) bool {
		if liveBytes[zones[i]] != liveBytes[zones[j]] {
			return liveBytes[zones[i]] < liveBytes[zones[j]]
		}
		return zones[i] < zones[j] // 存活字节相同时按编号稳定排序
	})
	return zones, liveBytes, nil
}

// zoneSegmentRow 是 migrateZoneSegments 逐段搬迁要用到的最小字段集。
type zoneSegmentRow struct {
	ID     uint64
	Offset uint64
	Length uint64
}

func (cfg *resolved) segmentsInZone(ctx context.Context, deviceRowID, zone uint64) ([]zoneSegmentRow, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT s.id, s.`offset`, s.length FROM `%s` s JOIN `%s` c ON c.id = s.content_id"+
			" WHERE s.zone = ? AND c.device_id = ?",
		cfg.zoneContentSegmentsTable, cfg.zoneContentsTable), zone, deviceRowID)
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
func (cfg *resolved) migrateZoneSegments(ctx context.Context, deviceRowID uint64, mountPoint string, zone, zoneSizeBytes uint64) error {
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

// migrateOneSegment 是 §5.2 描述的单段搬迁步骤:分配新位置 → 读旧字节
// (普通缓冲读,alloc.go writeOneSegment 的 O_DIRECT 限制只对写生效)→ 写入
// 新位置(复用 writeOneSegment)→ 原子 UPDATE 这一行的 (zone, offset)。
func (cfg *resolved) migrateOneSegment(ctx context.Context, mountPoint string, oldZone uint64, seg zoneSegmentRow, zoneSizeBytes uint64) error {
	newSeg, err := allocateContiguousSegment(mountPoint, seg.Length, zoneSizeBytes)
	if err != nil {
		return fmt.Errorf("zonewrite: allocate migration target for segment %d: %w", seg.ID, err)
	}

	oldPath := filepath.Join(mountPoint, "seq", strconv.FormatUint(oldZone, 10))
	f, err := os.Open(oldPath)
	if err != nil {
		return fmt.Errorf("zonewrite: open source zone %d: %w", oldZone, err)
	}
	src := io.NewSectionReader(f, int64(seg.Offset), int64(seg.Length))
	werr := writeOneSegment(mountPoint, newSeg, seqWriteAlignment(), src)
	closeErr := f.Close()
	if werr != nil {
		return fmt.Errorf("zonewrite: write migrated segment %d: %w", seg.ID, werr)
	}
	if closeErr != nil {
		return fmt.Errorf("zonewrite: close source zone %d after read: %w", oldZone, closeErr)
	}

	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET zone = ?, `offset` = ? WHERE id = ?", cfg.zoneContentSegmentsTable),
		newSeg.Zone, newSeg.Offset, seg.ID); err != nil {
		return fmt.Errorf("zonewrite: switch segment %d to new location: %w", seg.ID, err)
	}
	return nil
}
