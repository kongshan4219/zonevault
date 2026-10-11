// segmentreader.go 实现 docs/slices/28-range-reads.md §1.3/§1.4a:把一份内容
// 的分段列表包装成 io.ReadSeeker + io.Closer,交给标准库 net/http.ServeContent
// 处理 Range/条件请求——不用自己解析 Range 头、不用自己拼 206/416/
// multipart/byteranges。
package zonewrite

import (
	"context"
	"errors"
	"fmt"
	"io"

	"zonevault/internal/storage"
)

// SegmentReader 把一份按 zone/offset/length 排好序的分段列表(ContentLocation.
// Segments,已经按 segment_order 排序)包装成 io.ReadSeeker + io.Closer。
// Seek 只做偏移量计算和边界检查、关闭当前打开的分段,真正的定位(打开对应
// zone 文件的对应区间)发生在下一次 Read 里——分段数量通常是个位数,重新
// 定位的开销可以忽略,换来实现更简单、不用在 Seek 里判断"新偏移是否还落在
// 当前打开的分段里"这类容易算错的边界情况。
type SegmentReader struct {
	ctx        context.Context
	mountPoint string
	segments   []Segment
	total      int64

	pos    int64
	curEnd int64
	closed bool
	cur    io.ReadCloser // 当前定位到的分段,已经打开;nil 表示还没打开
}

// NewSegmentReader 构造一个 SegmentReader。segments 必须已经按
// segment_order 排好序(zonewrite.ResolveContent 返回的 ContentLocation.
// Segments 保证这一点)。
func NewSegmentReader(mountPoint string, segments []Segment, totalLength uint64) *SegmentReader {
	return NewSegmentReaderContext(context.Background(), mountPoint, segments, totalLength)
}

// NewSegmentReaderContext 构造可取消的分段读取器；取消在每次读取前检查，
// 不承诺中断已经进入内核的文件读取。调用方仍必须 Close 并释放内容读取保护。
func NewSegmentReaderContext(ctx context.Context, mountPoint string, segments []Segment, totalLength uint64) *SegmentReader {
	return &SegmentReader{ctx: ctx, mountPoint: mountPoint, segments: segments, total: int64(totalLength)}
}

// Seek 实现 io.Seeker。
func (r *SegmentReader) Seek(offset int64, whence int) (int64, error) {
	if r.closed {
		return 0, errors.New("zonewrite: SegmentReader is closed")
	}
	if err := r.ctx.Err(); err != nil {
		r.closeCurrent()
		return 0, err
	}
	var newPos int64
	switch whence {
	case io.SeekStart:
		newPos = offset
	case io.SeekCurrent:
		newPos = r.pos + offset
	case io.SeekEnd:
		newPos = r.total + offset
	default:
		return 0, errors.New("zonewrite: SegmentReader.Seek: invalid whence")
	}
	if newPos < 0 {
		return 0, errors.New("zonewrite: SegmentReader.Seek: negative position")
	}
	if newPos != r.pos {
		r.closeCurrent()
	}
	r.pos = newPos
	return r.pos, nil
}

// Read 实现 io.Reader:按当前偏移定位到对应分段、按需打开
// storage.OpenSection,一个分段读完就关闭它、继续定位下一段,直到真正读到
// 数据、遇到错误,或者到达内容末尾。
func (r *SegmentReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, errors.New("zonewrite: SegmentReader is closed")
	}
	if err := r.ctx.Err(); err != nil {
		r.closeCurrent()
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if r.pos >= r.total {
			return 0, io.EOF
		}
		if r.cur == nil {
			if err := r.openCurrent(); err != nil {
				return 0, err
			}
		}
		n, err := r.cur.Read(p)
		r.pos += int64(n)
		if err == io.EOF {
			r.closeCurrent()
			if r.pos < r.curEnd {
				return n, io.ErrUnexpectedEOF
			}
			if n > 0 {
				return n, nil
			}
			continue // 这一段恰好读完,继续定位下一段(不向调用方返回 0,nil)
		}
		return n, err
	}
}

// Close 实现 io.Closer,关闭当前打开的分段(如果有)。
func (r *SegmentReader) Close() error {
	r.closed = true
	return r.closeCurrent()
}

func (r *SegmentReader) closeCurrent() error {
	if r.cur == nil {
		return nil
	}
	err := r.cur.Close()
	r.cur = nil
	return err
}

// openCurrent 按 r.pos 找到对应的分段并整段打开(从 r.pos 到该分段末尾,不
// 只是 p 需要的那一点),这样同一分段内的后续 Read 不用重复定位。
func (r *SegmentReader) openCurrent() error {
	var cumulative int64
	for _, seg := range r.segments {
		segEnd := cumulative + int64(seg.Length)
		if r.pos < segEnd {
			localOffset := uint64(r.pos - cumulative)
			remaining := uint64(segEnd - r.pos)
			section, err := storage.NewZoneFS(r.mountPoint).OpenSection(seg.Zone, seg.Offset+localOffset, remaining)
			if err != nil {
				return err
			}
			r.cur = section
			r.curEnd = segEnd
			return nil
		}
		cumulative = segEnd
	}
	// r.pos < r.total 但没有分段能覆盖到——分段列表和 total 不一致,理论上
	// 不会发生(zone_content_segments 的 length 之和就是 zone_contents 记的
	// size_bytes),如实报错而不是静默返回空内容。
	return fmt.Errorf("zonewrite: SegmentReader: position %d has no matching segment (total=%d)", r.pos, r.total)
}
