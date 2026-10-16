// gc.go 实现 docs/slices/13-shallow-gc.md 描述的浅 GC:管理员手动触发、
// 同步执行完的两步回收——第一步删除已经没有任何存活 files 引用的内容账本
// (不管其分段落在哪个 zone,§3.2);第二步对第一步触及过的每个 zone,若这个
// zone 已经没有剩余分段,才物理 Reset(truncate 到 0)。和 ConsumeOne 共用
// 同一把全局锁(决策 4),任意时刻最多一次真实 zone 操作在跑。
package zonewrite

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"zonevault/internal/perftrace"

	"github.com/google/uuid"

	"zonevault/internal/faultprobe"
	"zonevault/internal/storage"
)

// ErrNoWritableDevice 对应 docs/slices/13-shallow-gc.md §4 的
// 409 NO_WRITABLE_DEVICE:系统里当前没有恰好一个 status=ok 的已登记设备,
// 零个或多个都返回这个哨兵错误,不区分具体是哪种(§3.4)。
var ErrNoWritableDevice = errors.New("zonewrite: 没有找到唯一可写设备")

// ZoneResetError 包装物理 Reset(真实设备 I/O)失败,和账本清理阶段的
// DB 错误区分开——调用方用 errors.As 识别后映射成 §4 的 500 GC_FAILED,
// 其它错误映射成 500 INTERNAL_ERROR。
type ZoneResetError struct {
	Zone uint64
	Err  error
}

func (e *ZoneResetError) Error() string {
	return fmt.Sprintf("zonewrite: gc reset zone %d: %v", e.Zone, e.Err)
}

func (e *ZoneResetError) Unwrap() error { return e.Err }

// ShallowGCResult 是 RunShallowGC 的执行结果,直接对应 §4 成功响应的两个
// 字段。ZonesReclaimed=0 就是"无可回收",不是错误。
type ShallowGCResult struct {
	ZonesReclaimed int
	BytesReclaimed uint64
}

// RunShallowGC 执行一次浅 GC(§3.2 两步算法)。err 非空时 result 里已经
// 处理成功的部分仍然是真实发生过的(§4 决策 2:不做整体回滚),调用方按
// §4 的错误表映射状态码,但不把这个中间 result 下发给客户端。
//
// onProgress 是 docs/slices/45-gc-execution-progress.md §4 新增的进度回调,
// nil 安全(不关心进度的调用方——现有全部测试——传 nil 即可,不强制每处都
// 接进度)。触发时机:①"死内容清理完、touched zone 总数已知"那一刻先调用
// 一次 onProgress(0, len(zones))建立总数;②之后每处理完一个 zone(不管
// 这个 zone 是否真的被物理 Reset,只要 zoneIsEmpty 判断过)调用一次,done
// 递增。len(zones)==0(没有 zone 需要处理)时不调用——总数为零没有进度可
// 报告,和"scanning 阶段之后直接进入终态"的前端语义对应,不是遗漏。
func (s *Service) RunShallowGC(ctx context.Context, onProgress func(done, total int)) (ShallowGCResult, error) {
	if !s.beginGC() {
		return ShallowGCResult{}, ErrGCAlreadyRunning
	}
	defer s.endGC()
	if perftrace.Enabled {
		perftrace.Event("gc_wait_reads", "shallow", "", 0, "")
		defer perftrace.Event("gc_end", "shallow", "", 0, "")
	}

	release, err := s.contentReads.acquire(ctx, true)
	if err != nil {
		return ShallowGCResult{}, err
	}
	defer release()
	if perftrace.Enabled {
		perftrace.Event("gc_wait_write", "shallow", "", 0, "")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if perftrace.Enabled {
		perftrace.Event("gc_executing", "shallow", "", 0, "")
	}

	cfg, err := s.resolve()
	if err != nil {
		return ShallowGCResult{}, err
	}

	if err := cfg.checkGCIdentityIntegrity(ctx); err != nil {
		return ShallowGCResult{}, err
	}

	device, mountPoint, ok, err := cfg.findSingleActiveDevice(ctx)
	if err != nil {
		return ShallowGCResult{}, err
	}
	if !ok {
		return ShallowGCResult{}, ErrNoWritableDevice
	}

	touched, err := cfg.reclaimDeadContentLedger(ctx, device.ID)
	if err != nil {
		return ShallowGCResult{}, fmt.Errorf("zonewrite: gc ledger cleanup: %w", err)
	}

	zones := make([]uint64, 0, len(touched))
	for zone := range touched {
		zones = append(zones, zone)
	}
	sort.Slice(zones, func(i, j int) bool { return zones[i] < zones[j] })

	if len(zones) > 0 && onProgress != nil {
		onProgress(0, len(zones))
	}

	result := ShallowGCResult{}
	for i, zone := range zones {
		empty, err := cfg.zoneIsEmpty(ctx, device.ID, zone)
		if err != nil {
			return result, fmt.Errorf("zonewrite: gc check zone %d: %w", zone, err)
		}
		if !empty {
			if onProgress != nil {
				onProgress(i+1, len(zones))
			}
			continue
		}
		if err := resetZone(mountPoint, zone); err != nil {
			return result, &ZoneResetError{Zone: zone, Err: err}
		}
		result.ZonesReclaimed++
		if onProgress != nil {
			onProgress(i+1, len(zones))
		}
	}
	result.BytesReclaimed = uint64(result.ZonesReclaimed) * device.ZoneSizeBytes
	return result, nil
}

// deadContentIDs 返回 deviceRowID 上已经没有任何文件节点引用的
// zone_contents(status='committed')行 id。docs/slices/16-defer-file-commit.md
// §3.5:files 表不再有 status 列——任何存在的文件节点本就等价于旧版的
// status='committed',判断"被引用"即可。
//
// 引用关系问 internal/files 要(ContentIDsInUse),不再 JOIN files 表:本包
// 只查自己的账本,活文件是谁说了算由 files 包自己回答。
//
// 快照刻意在账本查询之后才取:万一将来 GC 不再和写入消费共用同一把全局锁,
// 这个顺序下"查询之后新出现的引用"会落进快照被判为存活(这一轮跳过,下一轮
// 再说),反过来则会把刚被引用的内容误判成死内容删掉。取快照几乎不花钱,
// 顺序选安全的那一边。
func (cfg *resolved) deadContentIDs(ctx context.Context, deviceRowID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id FROM `%s` WHERE status = 'committed' AND device_id = ?",
		cfg.zoneContentsTable), deviceRowID[:])
	if err != nil {
		return nil, fmt.Errorf("list committed content: %w", err)
	}
	defer rows.Close()
	var committed []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan committed content id: %w", err)
		}
		committed = append(committed, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate committed content: %w", err)
	}

	inUse := cfg.files.ContentIDsInUse()
	var ids []uuid.UUID
	for _, id := range committed {
		if _, live := inUse[id]; live {
			continue
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// reclaimDeadContentLedger 是 §3.2 第一步:对每个死内容,先记下它触及过的
// zone 编号,再无条件删除它的账本(deleteContent 已经同时删 segments 和
// 内容行本身)。不用显式 SQL 事务——每个死内容的删除本身就是独立、幂等的:
// 中途失败最多是这一轮少清理几行,下一次 GC 会重新发现剩下的死内容,不会
// 有数据损坏或误删活内容的风险。
func (cfg *resolved) reclaimDeadContentLedger(ctx context.Context, deviceRowID uuid.UUID) (map[uint64]struct{}, error) {
	ids, err := cfg.deadContentIDs(ctx, deviceRowID)
	if err != nil {
		return nil, err
	}
	touched := make(map[uint64]struct{})
	for _, id := range ids {
		segments, err := cfg.segmentsOf(ctx, id)
		if err != nil {
			return touched, err
		}
		for _, seg := range segments {
			touched[seg.Zone] = struct{}{}
		}
		if err := cfg.deleteContent(ctx, id); err != nil {
			return touched, err
		}
		if faultprobe.Enabled {
			faultprobe.Hit("gc.dead-deleted", map[string]any{"id": id})
		}
	}
	return touched, nil
}

// zoneIsEmpty 是 §3.2 第二步的判定:deviceRowID 上这个 zone 编号是否已经
// 没有任何 zone_content_segments 行——按 device_id 限定,避免(理论上的)
// 跨设备 zone 编号巧合导致误判。
func (cfg *resolved) zoneIsEmpty(ctx context.Context, deviceRowID uuid.UUID, zone uint64) (bool, error) {
	var count int
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT COUNT(*) FROM `%s` s JOIN `%s` c ON c.id = s.content_id WHERE s.zone = ? AND c.device_id = ?",
		cfg.zoneContentSegmentsTable, cfg.zoneContentsTable), zone, deviceRowID[:])
	if err := row.Scan(&count); err != nil {
		return false, fmt.Errorf("count zone %d segments: %w", zone, err)
	}
	if faultprobe.Enabled {
		faultprobe.Hit("gc.zone-references", map[string]any{"zone": zone, "count": count})
	}
	return count == 0, nil
}

// resetZone 对齐决策 5:zonefs 对 zone 文件 truncate 到 0 即触发内核层面的
// Zone Reset。怎么做由 storage.ZoneFS 说了算,不引入外部工具。
func resetZone(mountPoint string, zone uint64) error {
	err := storage.NewZoneFS(mountPoint).Truncate(zone, 0)
	if perftrace.Enabled {
		detail := ""
		if err != nil {
			detail = err.Error()
		}
		perftrace.Event("zone_reset", fmt.Sprint(zone), "", 0, detail)
	}
	return err
}
