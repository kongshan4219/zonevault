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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"syscall"
	"unsafe"
)

// Segment 描述一份内容落在某个 zone 文件里的一段:[Offset, Offset+Length)
// 是真实内容字节(逻辑长度,不含对齐补零),按 SegmentOrder 拼接还原整份
// 内容(docs/slices/10-zone-write.md §3.3)。
type Segment struct {
	Zone   uint64
	Offset uint64
	Length uint64
}

// seqWriteAlignment 是 zonefs 顺序 zone 追加写入必须对齐的字节数,取系统
// 页大小,取不到时兜底 4096(和参考项目 zone_alloc.go 的
// seqWriteAlignment 一致)。
func seqWriteAlignment() uint64 {
	align := os.Getpagesize()
	if align <= 0 {
		return 4096
	}
	return uint64(align)
}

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

func numericZoneName(name string) uint64 {
	v, err := strconv.ParseUint(name, 10, 64)
	if err != nil {
		return ^uint64(0) // 非数字文件名排到最后,分配时会因为解析失败被跳过
	}
	return v
}

// AllocateSegments 为 size 字节的内容分配写入位置:按 zone 编号从小到大扫描
// <mountPoint>/seq,优先用还有对齐剩余空间的 zone(多文件共享同一个 zone 的
// 剩余空间),不够再找下一个空 zone,一份内容可以跨多个 zone。size 为 0 时
// 仍然按 1 字节分配(和参考项目一致:sequential zone 没有"写 0 字节"这回事,
// 至少占一个对齐单位)。
func AllocateSegments(mountPoint string, size, zoneSize uint64) ([]Segment, error) {
	entries, err := os.ReadDir(filepath.Join(mountPoint, "seq"))
	if err != nil {
		return nil, fmt.Errorf("zonewrite: read seq dir: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool {
		return numericZoneName(entries[i].Name()) < numericZoneName(entries[j].Name())
	})

	remaining := size
	if remaining == 0 {
		remaining = 1
	}
	alignment := alignmentForZone(zoneSize, seqWriteAlignment())

	var segments []Segment
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		zone, perr := strconv.ParseUint(e.Name(), 10, 64)
		if perr != nil {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		offset := uint64(info.Size())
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
		segments = append(segments, Segment{Zone: zone, Offset: offset, Length: chunk})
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
func allocateContiguousSegment(mountPoint string, length, zoneSize uint64) (Segment, error) {
	entries, err := os.ReadDir(filepath.Join(mountPoint, "seq"))
	if err != nil {
		return Segment{}, fmt.Errorf("zonewrite: read seq dir: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool {
		return numericZoneName(entries[i].Name()) < numericZoneName(entries[j].Name())
	})

	need := length
	if need == 0 {
		need = 1
	}
	alignment := alignmentForZone(zoneSize, seqWriteAlignment())

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		zone, perr := strconv.ParseUint(e.Name(), 10, 64)
		if perr != nil {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		offset := uint64(info.Size())
		if offset >= zoneSize {
			continue // 这个 zone 已经写满,包括正在被迁移搬空的源 zone 本身
		}
		if !isAligned(offset, alignment) {
			continue // 理由同 AllocateSegments 同一处判断
		}
		available := zoneSize - offset
		alignedAvailable := available - available%alignment
		if alignedAvailable < need {
			continue // 剩余空间不够整段放下,不跨 zone 拆分
		}
		return Segment{Zone: zone, Offset: offset, Length: need}, nil
	}
	return Segment{}, fmt.Errorf("zonewrite: not enough contiguous seq zone space available: need %d byte(s)", need)
}

// writeSegments 把 src 的内容按 segments 描述的顺序真实追加写进对应的 zone
// 文件:每段只写 Length 个逻辑字节,物理写入按 alignment 向上补零对齐(补零
// 不计入任何 Segment 记录,下一次分配靠 os.Stat 的真实文件大小自然跳过它,
// 读取时只按 Length 取,补零永远读不到)。用 O_APPEND 而不是先 Seek 再写:
// zonefs 顺序 zone 文件是追加语义,决策 7 的全局锁保证调用这个函数时不会
// 有别的写入者并发追加到同一个 zone。sha256 用 io.TeeReader 在读 src 的
// 同时累积,覆盖跨多段的完整内容,不区分段边界。
func writeSegments(mountPoint string, segments []Segment, alignment uint64, src io.Reader) (sha256Hex string, err error) {
	h := sha256.New()
	tee := io.TeeReader(src, h)
	for _, seg := range segments {
		if err := writeOneSegment(mountPoint, seg, alignment, tee); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeOneSegment 用 O_DIRECT 追加写:真实 /mnt/smr/sda 这台驱动上(内核
// 7.1.9 + 这块 4Kn HM-SMR 盘)对顺序 zone 文件的缓冲写(不带 O_DIRECT)会
// 在文件系统层就被拒绝,返回 EIO 且完全不留内核日志(2026-08-30 切片 10
// 真机验收现场排查确认,详见 docs/slices/10-zone-write.md §6);换成
// O_DIRECT 后写入正常。O_DIRECT 要求内存地址、长度、文件偏移都按对齐边界
// 对齐,所以不能再像缓冲写那样先写内容、再单独写补零(两次系统调用),必须
// 拼成一个对齐好的缓冲区一次性写完。
func writeOneSegment(mountPoint string, seg Segment, alignment uint64, src io.Reader) error {
	path := filepath.Join(mountPoint, "seq", strconv.FormatUint(seg.Zone, 10))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|syscall.O_DIRECT, 0)
	if err != nil {
		return fmt.Errorf("zonewrite: open zone %d: %w", seg.Zone, err)
	}
	defer f.Close()

	physical := alignUp(seg.Length, alignment)
	buf := newAlignedBuffer(physical, alignment)
	if _, err := io.ReadFull(src, buf[:seg.Length]); err != nil {
		return fmt.Errorf("zonewrite: read content for zone %d: %w", seg.Zone, err)
	}
	// buf[seg.Length:] 保留 make 时的零值,就是对齐补零,不需要再单独写。

	n, err := f.Write(buf)
	if err != nil {
		return fmt.Errorf("zonewrite: write zone %d: %w", seg.Zone, err)
	}
	if uint64(n) != physical {
		return fmt.Errorf("zonewrite: short write to zone %d: wrote %d, want %d", seg.Zone, n, physical)
	}
	return nil
}

// newAlignedBuffer 分配一段起始地址按 alignment 字节对齐、长度正好是
// alignment 整数倍的缓冲区,O_DIRECT 要求内存地址本身也对齐,标准库
// make([]byte, n) 不保证这一点,这是 Go 生态里给 O_DIRECT 分配缓冲区的常见
// 手法:多要 alignment 字节,再在里面切出对齐的那一段。
func newAlignedBuffer(size, alignment uint64) []byte {
	if alignment <= 1 {
		return make([]byte, size)
	}
	raw := make([]byte, size+alignment)
	addr := uintptr(unsafe.Pointer(&raw[0]))
	offset := uint64(0)
	if rem := uint64(addr) % alignment; rem != 0 {
		offset = alignment - rem
	}
	return raw[offset : offset+size : offset+size]
}

// truncateSegments 是决策 4 的崩溃/失败回滚:把每个段涉及的 zone 文件
// truncate 回它记录的起始 Offset,丢弃这次写入(可能只写了一部分)留下的
// 全部字节,和参考项目 operations.go 的 RecoverPendingWrites 用的是同一个
// os.Truncate 技术。
func truncateSegments(mountPoint string, segments []Segment) error {
	var firstErr error
	for _, seg := range segments {
		path := filepath.Join(mountPoint, "seq", strconv.FormatUint(seg.Zone, 10))
		if err := os.Truncate(path, int64(seg.Offset)); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("zonewrite: truncate zone %d to %d: %w", seg.Zone, seg.Offset, err)
			}
		}
	}
	return firstErr
}
