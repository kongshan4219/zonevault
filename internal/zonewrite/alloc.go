// alloc.go 实现 docs/slices/10-zone-write.md §1 决策 3/§3.6 的顺序 zone
// 分配:不持久化游标,每次现场扫描真实 <mount>/seq/ 目录状态,直接移植参考
// 项目 /home/kongshan/Documents/project/go/src/smr-manager 的
// internal/smr/zone_alloc.go(AllocateZonesFromDir)核心思路——不改算法
// 本身,只按 ZoneVault 自己的类型/命名重写。
//
// 不排除 zone 0:参考项目排除 zone 0 是它自己的业务规则,ZoneVault 目前没有
// 任何 zone 分配逻辑,不该照搬(切片 06 docs/slices/06-device-discovery.md
// §3.3 已经就同一个问题做过一次同样的决定)。
package zonewrite

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"

	"zonevault/internal/storage"
)

// Segment 描述一份内容落在某个 zone 文件里的一段:[Offset, Offset+Length)
// 是真实内容字节(逻辑长度,不含对齐补零),按 SegmentOrder 拼接还原整份
// 内容(docs/slices/10-zone-write.md §3.3)。
type Segment struct {
	Zone   uint64
	Offset uint64
	Length uint64
}

// alignmentForZone 把 ZoneFS 的对齐口径按 zone 大小收窄:合成测试设备的
// zone 可能比一页还小,这时按 zone 大小对齐,否则一个 zone 都放不下。
func alignmentForZone(zoneSize, alignment uint64) uint64 {
	if zoneSize > 0 && zoneSize < alignment {
		return zoneSize
	}
	return alignment
}

func isAligned(value, alignment uint64) bool {
	return alignment == 0 || value%alignment == 0
}

func alignUp(value, alignment uint64) uint64 {
	if alignment == 0 || value == 0 {
		return value
	}
	remainder := value % alignment
	if remainder == 0 {
		return value
	}
	return value + alignment - remainder
}

// AllocateSegments 为 size 字节的内容分配写入位置:按 zone 编号从小到大扫描
// (storage.ZoneFS.List 已经排好序),优先用还有对齐剩余空间的 zone(多文件
// 共享同一个 zone 的剩余空间),不够再找下一个空 zone,一份内容可以跨多个
// zone。size 为 0 时仍然按 1 字节分配(和参考项目一致:sequential zone 没有
// "写 0 字节"这回事,至少占一个对齐单位)。
func AllocateSegments(mountPoint string, size, zoneSize uint64) ([]Segment, error) {
	zfs := storage.NewZoneFS(mountPoint)
	zones, err := zfs.List()
	if err != nil {
		return nil, fmt.Errorf("zonewrite: list zones: %w", err)
	}

	remaining := size
	if remaining == 0 {
		remaining = 1
	}
	alignment := alignmentForZone(zoneSize, zfs.Alignment())

	var segments []Segment
	for _, z := range zones {
		offset := z.WrittenBytes
		if offset >= zoneSize {
			continue // 这个 zone 已经写满
		}
		if !isAligned(offset, alignment) {
			// 理论上不会发生:决策 4 的崩溃/失败回滚保证 truncate 到对齐
			// 边界。真的出现只能是这个 zone 被本项目之外的手段写过,跳过
			// 它比硬套对齐规则去写更安全。
			continue
		}
		available := zoneSize - offset
		alignedAvailable := available - available%alignment
		if alignedAvailable == 0 {
			continue
		}
		chunk := remaining
		if chunk > alignedAvailable {
			chunk = alignedAvailable
		}
		segments = append(segments, Segment{Zone: z.Number, Offset: offset, Length: chunk})
		remaining -= chunk
		if remaining == 0 {
			return segments, nil
		}
	}
	return nil, fmt.Errorf("zonewrite: not enough seq zone space available: need %d more byte(s)", remaining)
}

// allocateContiguousSegment 和 AllocateSegments 同一套扫描逻辑,但只接受
// "被单个 zone 完整装下"的分配——docs/slices/17-deep-gc.md §1 决策 4:深 GC
// 迁移一个已有 segment 时不能把它拆到多个新 zone 里,否则要重新编号
// segment_order。找不到足够大的连续空间时返回 error,调用方按迁移失败处理,
// 不重试(§1 决策 5)。
func allocateContiguousSegment(mountPoint string, length, zoneSize uint64, excluded ...uint64) (Segment, error) {
	zfs := storage.NewZoneFS(mountPoint)
	zones, err := zfs.List()
	if err != nil {
		return Segment{}, fmt.Errorf("zonewrite: list zones: %w", err)
	}

	need := length
	if need == 0 {
		need = 1
	}
	alignment := alignmentForZone(zoneSize, zfs.Alignment())

zonesLoop:
	for _, z := range zones {
		for _, source := range excluded {
			if z.Number == source {
				continue zonesLoop
			}
		}
		offset := z.WrittenBytes
		if offset >= zoneSize {
			continue // 这个 zone 已经写满
		}
		if !isAligned(offset, alignment) {
			continue // 理由同 AllocateSegments 同一处判断
		}
		available := zoneSize - offset
		alignedAvailable := available - available%alignment
		if alignedAvailable < need {
			continue // 剩余空间不够整段放下,不跨 zone 拆分
		}
		return Segment{Zone: z.Number, Offset: offset, Length: need}, nil
	}
	return Segment{}, fmt.Errorf("zonewrite: not enough contiguous seq zone space available: need %d byte(s)", need)
}

// writeSegments 把 src 的内容按 segments 描述的顺序真实追加写进对应的 zone
// 文件:每段只写 Length 个逻辑字节。对齐补零、O_DIRECT 这些"怎么往 zonefs
// 里写字节"的细节都在 storage.ZoneFS.AppendFrom 里,本包只决定"写哪几段"
// ——补零不计入任何 Segment 记录,下一次分配靠 List 的真实文件大小自然跳过
// 它,读取时只按 Length 取,补零永远读不到。sha256(去重键,不变)和 md5
// (docs/slices/26-s3-object-read-write.md §1.5/§3.5,只给 S3 的 ETag 展示用)
// 用 io.TeeReader + io.MultiWriter 在读 src 的同时一并累积,覆盖跨多段的
// 完整内容,不区分段边界,不需要为 md5 单独再读一遍文件。
//
// 决策 7 的全局锁保证调用这个函数时不会有别的写入者并发追加到同一个 zone,
// 这是 AppendFrom 的追加语义要求调用方保证的前提。
func writeSegments(mountPoint string, segments []Segment, src io.Reader) (sha256Hex, md5Hex string, err error) {
	zfs := storage.NewZoneFS(mountPoint)
	sh, mh := sha256.New(), md5.New()
	tee := io.TeeReader(src, io.MultiWriter(sh, mh))
	for _, seg := range segments {
		if err := zfs.AppendFrom(seg.Zone, tee, seg.Length); err != nil {
			return "", "", fmt.Errorf("zonewrite: %w", err)
		}
	}
	return hex.EncodeToString(sh.Sum(nil)), hex.EncodeToString(mh.Sum(nil)), nil
}

// truncateSegments 是决策 4 的崩溃/失败回滚:把每个段涉及的 zone 文件
// truncate 回它记录的起始 Offset,丢弃这次写入(可能只写了一部分)留下的
// 全部字节,和参考项目 operations.go 的 RecoverPendingWrites 是同一个技术。
//
// 只对 Offset == 0 的段真的调用 Truncate:真实 zonefs 只支持 truncate 到 0
// (触发 Zone Reset)或 zone 满容量(触发 Finish),截断到其它任意偏移会被
// 内核拒绝返回 EPERM(2026-09-13 真机定位确认,见 docs/slices/
// 16-defer-file-commit.md 追加记录)——顺序 zone 的写指针只能整体复位,没有
// "回退到任意中间位置"这个硬件操作,这是这个设计从移植参考项目时就带着的
// 限制,不是偶发故障。Offset 非 0 的段因此不再尝试 truncate,只记一条信息
// 日志;残留的物理空间留给深度 GC(docs/slices/17-deep-gc.md/
// 18-orphan-zone-reclaim.md)的孤儿 zone 探测事后收编——那条链路本来就是为
// "zone 物理占用比 DB 认知更多"这类情况设计的。
func truncateSegments(mountPoint string, segments []Segment) error {
	zfs := storage.NewZoneFS(mountPoint)
	var firstErr error
	for _, seg := range segments {
		if seg.Offset != 0 {
			log.Printf("zonewrite: zone %d 的回滚目标偏移 %d 非零,真实 zonefs 不支持截断到非零偏移,跳过(残留物理空间留给深度 GC 处理)", seg.Zone, seg.Offset)
			continue
		}
		if err := zfs.Truncate(seg.Zone, seg.Offset); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("zonewrite: %w", err)
		}
	}
	return firstErr
}

// emptyMD5Hex 是 0 字节内容的 MD5,标准库现算(不是抄来的魔法字符串),供
// ConsumeOne 处理 0 字节任务时直接使用——这类任务不分配真实 zone、不走
// writeAndVerify 的真实读流程,没有别的地方能产出这个值。
func emptyMD5Hex() string {
	return hex.EncodeToString(md5.New().Sum(nil))
}
