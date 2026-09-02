// usage.go 实现 docs/slices/14-zone-usage.md 描述的 Zone 用量只读快照:
// 现场扫描唯一可写设备的真实 zone 文件大小算出写入进度三分类,外加一条纯
// 只读 SQL 算出"如果现在跑一次浅 GC 会回收哪些 zone"。不获取 Service.mu
// 那把写入/GC 用的全局锁(§5"并发决策")——纯展示用途,读到写入中途的
// 中间值不影响正确性,下次刷新自然纠正,不值得为它排队等一次真实写入。
package zonewrite

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// ZoneUsageResult 是 ZoneUsage 的成功结果,直接对应
// docs/slices/14-zone-usage.md §3.3/§4 的响应字段。
type ZoneUsageResult struct {
	DevicePath       string
	TotalZones       int
	IdleZones        int
	PartialZones     int
	FullZones        int
	ReclaimableZones int
	ReclaimableBytes uint64
}

// ZoneUsage 返回唯一可写设备当前的 zone 用量快照。available=false 对应
// §3.2 第一步"零个或多个 status=ok 设备",不是错误(err 为 nil)。
func (s *Service) ZoneUsage(ctx context.Context) (result ZoneUsageResult, available bool, err error) {
	cfg, err := s.resolve()
	if err != nil {
		return ZoneUsageResult{}, false, err
	}

	device, mountPoint, ok, err := cfg.findSingleActiveDevice(ctx)
	if err != nil {
		return ZoneUsageResult{}, false, err
	}
	if !ok {
		return ZoneUsageResult{}, false, nil
	}

	idle, partialZones, fullZones, _, err := scanZoneWriteProgress(mountPoint, device.ZoneSizeBytes)
	if err != nil {
		return ZoneUsageResult{}, false, fmt.Errorf("zonewrite: scan zone usage: %w", err)
	}

	reclaimableZones, err := cfg.reclaimableZoneCount(ctx, device.ID)
	if err != nil {
		return ZoneUsageResult{}, false, fmt.Errorf("zonewrite: reclaimable zone count: %w", err)
	}

	return ZoneUsageResult{
		DevicePath:       device.DevicePath,
		TotalZones:       idle + len(partialZones) + len(fullZones),
		IdleZones:        idle,
		PartialZones:     len(partialZones),
		FullZones:        len(fullZones),
		ReclaimableZones: reclaimableZones,
		ReclaimableBytes: uint64(reclaimableZones) * device.ZoneSizeBytes,
	}, true, nil
}

// scanZoneWriteProgress 对齐 alloc.go AllocateSegments 的"不信任任何持久化
// 字段,只信真实文件大小"原则:现场 os.Stat 每个 zone 文件,按大小分三类。
// fullZones/partialZones 都下发具体的 zone 编号(而不只是计数)——
// docs/slices/17-deep-gc.md §5.3:深 GC 候选计算需要拿 fullZones 和存活字节
// 查询结果做交集;docs/slices/18-orphan-zone-reclaim.md §5.1:孤儿检测还需要
// 遍历"已写满 ∪ 部分写入"的全部 zone(孤儿 zone 不一定已写满,如真实
// zone 13)、并且需要每个非空闲 zone 的真实物理字节数(sizes,键覆盖
// partialZones ∪ fullZones)去和 DB 高水位比较,一并下发,复用这一次扫描,
// 不再单独重复一遍同样的 os.ReadDir/os.Stat 循环。
func scanZoneWriteProgress(mountPoint string, zoneSizeBytes uint64) (idle int, partialZones, fullZones []uint64, sizes map[uint64]uint64, err error) {
	entries, err := os.ReadDir(filepath.Join(mountPoint, "seq"))
	if err != nil {
		return 0, nil, nil, nil, fmt.Errorf("read seq dir: %w", err)
	}
	sizes = make(map[uint64]uint64)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		zone, perr := strconv.ParseUint(e.Name(), 10, 64)
		if perr != nil {
			continue // 非数字文件名不是 zone 文件,和 alloc.go numericZoneName 同一个过滤
		}
		info, ierr := e.Info()
		if ierr != nil {
			return 0, nil, nil, nil, fmt.Errorf("stat zone file %s: %w", e.Name(), ierr)
		}
		switch size := uint64(info.Size()); {
		case size == 0:
			idle++
		case size < zoneSizeBytes:
			partialZones = append(partialZones, zone)
			sizes[zone] = size
		default:
			fullZones = append(fullZones, zone)
			sizes[zone] = size
		}
	}
	return idle, partialZones, fullZones, sizes, nil
}

// reclaimableZoneCount 是 §3.2 第三步的只读预测:一个 zone 涉及的每一份
// 内容都已经没有存活文件引用,就是"如果现在跑一次浅 GC 会回收它"——和
// gc.go 两步算法最终会产生的效果等价,但不做任何删除/Reset。docs/slices/
// 16-defer-file-commit.md §3.5:files 表不再有 status 列,任何存在的文件节点
// 本就等价于旧版的 status='committed',判断"被引用"即可。
//
// 只查本包自己的两张账本表,存活判定问 internal/files 要(理由见 gc.go
// deadContentIDs)。只统计 committed 内容:一个 zone 里若只有 pending 段,
// 它压根不该被算成"可回收",和 gc.go 的实际行为保持一致。
func (cfg *resolved) reclaimableZoneCount(ctx context.Context, deviceRowID uint64) (int, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT s.zone, c.id FROM `%s` s JOIN `%s` c ON c.id = s.content_id"+
			" WHERE c.device_id = ? AND c.status = 'committed'",
		cfg.zoneContentSegmentsTable, cfg.zoneContentsTable), deviceRowID)
	if err != nil {
		return 0, fmt.Errorf("query committed zone segments: %w", err)
	}
	defer rows.Close()
	type zoneContent struct{ zone, contentID uint64 }
	var pairs []zoneContent
	for rows.Next() {
		var p zoneContent
		if err := rows.Scan(&p.zone, &p.contentID); err != nil {
			return 0, fmt.Errorf("scan zone segment: %w", err)
		}
		pairs = append(pairs, p)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate zone segments: %w", err)
	}

	inUse := cfg.files.ContentIDsInUse()
	hasLive := make(map[uint64]bool)
	for _, p := range pairs {
		_, live := inUse[p.contentID]
		hasLive[p.zone] = hasLive[p.zone] || live // 键不存在时零值 false,正好是"还没见过存活内容"
	}
	count := 0
	for _, live := range hasLive {
		if !live {
			count++
		}
	}
	return count, nil
}
