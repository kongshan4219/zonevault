// zonefs.go 是"一个已挂载 zonefs 的顺序 zone 区长什么样、怎么读写"这件事的
// 唯一实现处。本包本来就拥有 zonefs 布局的知识(status.go 的
// checkZonefsLayout/checkSeqWritable 判定 <mount>/seq 是否正常),这里把
// "真的按这个布局读写字节"补齐,让上层只谈 zone 编号、偏移和长度:
//
//   - zone 文件路径是 <mount>/seq/<十进制编号>
//   - 顺序 zone 只能追加,写入必须 O_DIRECT,地址/长度/偏移三者都要按页对齐
//   - truncate 到 0 就是内核层面的 Zone Reset,truncate 到某偏移就是回滚
//
// 这些规则以后要变(换对齐口径、换 zonefs 的目录约定、换写入系统调用),
// 只改这一个文件。internal/zonewrite 负责的是"往哪个 zone 写、什么时候回收"
// 这类策略,不该同时持有布局细节。
package storage

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"syscall"
	"unsafe"
	"zonevault/internal/faultprobe"
)

// ZoneFS 是某个已挂载 zonefs 的顺序 zone 区访问入口。零值不可用,
// MountPoint 必须是 CheckDeviceStatus 判定为 ok 的那个挂载点。
type ZoneFS struct {
	MountPoint string
}

// NewZoneFS 按挂载点构造访问入口。它只是记住这个路径,不做任何 I/O——
// 挂载点是否真的可用由 CheckDeviceStatus 负责判定。
func NewZoneFS(mountPoint string) ZoneFS {
	return ZoneFS{MountPoint: mountPoint}
}

// ZoneState 是 seq/ 目录里一个顺序 zone 文件的当前状态。WrittenBytes 是文件
// 的真实大小,也就是这个 zone 的写指针位置——顺序 zone 没有"文件中间有空洞"
// 这回事,所以文件大小就是已写入字节数,不需要任何持久化游标。
type ZoneState struct {
	Number       uint64
	WrittenBytes uint64
}

// zonePath 是本文件唯一拼接 zone 文件路径的地方。
func (z ZoneFS) zonePath(zone uint64) string {
	return filepath.Join(z.MountPoint, "seq", strconv.FormatUint(zone, 10))
}

// Alignment 是顺序 zone 追加写入必须对齐的字节数,取系统页大小,取不到时
// 兜底 4096。O_DIRECT 的对齐要求和补零口径都由它决定,上层算"物理占用了
// 多少字节"时必须用同一个值。
func (z ZoneFS) Alignment() uint64 {
	align := os.Getpagesize()
	if align <= 0 {
		return 4096
	}
	return uint64(align)
}

// List 返回 seq/ 下全部 zone 文件的当前状态,按 zone 编号从小到大排序。
// 目录项和文件名不是十进制数字的条目直接跳过——它们不是 zone 文件。
// 单个条目 Info() 失败时跳过它而不是整体失败:调用方(分配、用量统计)
// 的语义都是"能用的 zone 里挑",少看见一个不影响正确性。
func (z ZoneFS) List() ([]ZoneState, error) {
	entries, err := os.ReadDir(filepath.Join(z.MountPoint, "seq"))
	if err != nil {
		return nil, fmt.Errorf("storage: read seq dir: %w", err)
	}
	zones := make([]ZoneState, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		number, perr := strconv.ParseUint(e.Name(), 10, 64)
		if perr != nil {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		zones = append(zones, ZoneState{Number: number, WrittenBytes: uint64(info.Size())})
	}
	sort.Slice(zones, func(i, j int) bool { return zones[i].Number < zones[j].Number })
	return zones, nil
}

// AppendFrom 从 src 读 length 个字节追加写进 zone,物理写入按 Alignment()
// 向上补零(补零不属于内容,上层只按 length 记账,读取时也只按 length 取)。
//
// 用 O_DIRECT:真实 HM-SMR 盘上(内核 7.1.9 + 4Kn 盘)对顺序 zone 文件的
// 缓冲写会在文件系统层就被拒绝,返回 EIO 且完全不留内核日志(2026-08-30
// 切片 10 真机验收现场排查确认,详见 docs/slices/10-zone-write.md §6);
// 换成 O_DIRECT 后写入正常。O_DIRECT 要求内存地址、长度、文件偏移都对齐,
// 所以不能先写内容再单独写补零(两次系统调用),必须拼成一个对齐好的缓冲区
// 一次写完。用 O_APPEND 而不是先 Seek 再写:顺序 zone 就是追加语义;调用方
// 需要自己保证同一时刻只有一个写入者(zonewrite 用全局锁保证)。
func (z ZoneFS) AppendFrom(zone uint64, src io.Reader, length uint64) error {
	if faultprobe.Enabled {
		faultprobe.Hit("zone.open", map[string]any{"zone": zone, "length": length})
	}
	f, err := os.OpenFile(z.zonePath(zone), os.O_WRONLY|os.O_APPEND|syscall.O_DIRECT, 0)
	if err != nil {
		if faultprobe.Enabled {
			faultprobe.RecordError("zone.open.failed", err, map[string]any{"zone": zone})
		}
		return fmt.Errorf("storage: open zone %d: %w", zone, err)
	}
	defer f.Close()

	alignment := z.Alignment()
	physical := alignUpBytes(length, alignment)
	buf := newAlignedBuffer(physical, alignment)
	if n, err := io.ReadFull(src, buf[:length]); err != nil {
		if faultprobe.Enabled {
			detail := map[string]any{"targetZone": zone, "bytes": n, "length": length}
			if section, ok := src.(*zoneSection); ok {
				detail["sourcePath"] = section.file.Name()
			}
			faultprobe.RecordError("zone.source-read.failed", err, detail)
		}
		return fmt.Errorf("storage: read content for zone %d: %w", zone, err)
	}
	// buf[length:] 保留 make 时的零值,就是对齐补零,不需要再单独写。

	var n int
	if faultprobe.Enabled {
		n, err = faultprobe.Write(f, buf)
	} else {
		n, err = f.Write(buf)
	}
	if err != nil {
		return fmt.Errorf("storage: write zone %d: %w", zone, err)
	}
	if uint64(n) != physical {
		return fmt.Errorf("storage: short write to zone %d: wrote %d, want %d", zone, n, physical)
	}
	if faultprobe.Enabled {
		faultprobe.Hit("zone.appended", map[string]any{"zone": zone, "physical": physical, "length": length})
	}
	return nil
}

// Truncate 把 zone 文件截断到 offset 字节。offset 为 0 时 zonefs 会触发内核
// 层面的 Zone Reset(整个 zone 回到空闲);非 0 时是把写指针回退到某个对齐
// 边界,用于丢弃一次没写完的追加。标准 os.Truncate,不引入外部工具。
func (z ZoneFS) Truncate(zone, offset uint64) error {
	if faultprobe.Enabled {
		if err := faultprobe.Check("zone.reset", map[string]any{"zone": zone, "offset": offset}); err != nil {
			return err
		}
	}
	if err := os.Truncate(z.zonePath(zone), int64(offset)); err != nil {
		if faultprobe.Enabled {
			faultprobe.RecordError("zone.reset.failed", err, map[string]any{"zone": zone, "offset": offset})
		}
		return fmt.Errorf("storage: truncate zone %d to %d: %w", zone, offset, err)
	}
	if faultprobe.Enabled {
		faultprobe.Hit("zone.reset.done", map[string]any{"zone": zone, "offset": offset})
	}
	return nil
}

// OpenSection 打开 zone 文件里 [offset, offset+length) 这一段的只读视图。
// 读走普通缓冲 I/O(AppendFrom 的 O_DIRECT 限制只对写生效),调用方用完
// 必须 Close。
func (z ZoneFS) OpenSection(zone, offset, length uint64) (io.ReadCloser, error) {
	if faultprobe.Enabled {
		if err := faultprobe.Check("zone.read", map[string]any{"zone": zone, "offset": offset, "length": length}); err != nil {
			return nil, err
		}
	}
	f, err := os.Open(z.zonePath(zone))
	if err != nil {
		return nil, fmt.Errorf("storage: open zone %d: %w", zone, err)
	}
	return &zoneSection{
		Reader: io.NewSectionReader(f, int64(offset), int64(length)),
		file:   f,
	}, nil
}

// zoneSection 把 SectionReader 和它底下的文件句柄绑在一起,让调用方只需要
// 关心一个 io.ReadCloser。
type zoneSection struct {
	io.Reader
	file *os.File
}

func (s *zoneSection) Close() error { return s.file.Close() }

// alignUpBytes 把 value 向上取整到 alignment 的整数倍。
func alignUpBytes(value, alignment uint64) uint64 {
	if alignment == 0 || value == 0 {
		return value
	}
	if remainder := value % alignment; remainder != 0 {
		return value + alignment - remainder
	}
	return value
}

// newAlignedBuffer 分配一段起始地址按 alignment 字节对齐、长度正好是
// alignment 整数倍的缓冲区。O_DIRECT 要求内存地址本身也对齐,标准库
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
