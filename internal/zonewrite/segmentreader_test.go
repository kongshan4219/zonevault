package zonewrite

import (
	"bytes"
	"io"
	"testing"
)

// writeTestContent 在一个合成挂载点上分配、写入一份内容,返回分段列表——
// 测试 SegmentReader 用,复用 alloc_test.go 已有的 newSyntheticMount/
// AllocateSegments/writeSegments。
func writeTestContent(t *testing.T, mount string, content []byte, alignment uint64) []Segment {
	t.Helper()
	segs, err := AllocateSegments(mount, uint64(len(content)), alignment)
	if err != nil {
		t.Fatalf("AllocateSegments: %v", err)
	}
	if _, _, err := writeSegments(mount, segs, bytes.NewReader(content)); err != nil {
		t.Fatalf("writeSegments: %v", err)
	}
	return segs
}

func TestSegmentReaderReadsWholeContentFromSingleSegment(t *testing.T) {
	mount := newSyntheticMount(t, 2)
	content := []byte("hello segment reader")
	segs := writeTestContent(t, mount, content, 4096)

	r := NewSegmentReader(mount, segs, uint64(len(content)))
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("got = %q, want %q", got, content)
	}
}

func TestSegmentReaderSeekEndReturnsTotalLength(t *testing.T) {
	mount := newSyntheticMount(t, 2)
	content := []byte("0123456789")
	segs := writeTestContent(t, mount, content, 4096)

	r := NewSegmentReader(mount, segs, uint64(len(content)))
	defer r.Close()
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		t.Fatalf("Seek(0, SeekEnd): %v", err)
	}
	if size != int64(len(content)) {
		t.Fatalf("Seek(0, SeekEnd) = %d, want %d", size, len(content))
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		t.Fatalf("Seek(0, SeekStart): %v", err)
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll after rewind: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("got = %q, want %q", got, content)
	}
}

func TestSegmentReaderSeekAndReadRange(t *testing.T) {
	mount := newSyntheticMount(t, 2)
	content := []byte("0123456789")
	segs := writeTestContent(t, mount, content, 4096)

	r := NewSegmentReader(mount, segs, uint64(len(content)))
	defer r.Close()
	if _, err := r.Seek(3, io.SeekStart); err != nil {
		t.Fatalf("Seek: %v", err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(r, buf); err != nil {
		t.Fatalf("ReadFull: %v", err)
	}
	if want := "3456"; string(buf) != want {
		t.Fatalf("buf = %q, want %q", buf, want)
	}
}

func TestSegmentReaderCrossesSegmentBoundary(t *testing.T) {
	mount := newSyntheticMount(t, 8)
	content := []byte("这是跨越多个zone分段的测试内容-abcdefghijklmnopqrstuvwxyz0123456789")
	// 对齐单位取得很小,强制这份内容跨好几个 zone,专门覆盖 Read/Seek 在
	// 分段边界上的行为(docs/slices/28-range-reads.md §6 明确要求的场景)。
	segs := writeTestContent(t, mount, content, 16)
	if len(segs) < 2 {
		t.Fatalf("segs = %+v, want at least 2 segments to exercise boundary crossing", segs)
	}

	r := NewSegmentReader(mount, segs, uint64(len(content)))
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("full read across %d segments = %q, want %q", len(segs), got, content)
	}

	// 再验证一次跨段的任意子区间(不是从 0 开始、也不到末尾结束的一段
	// Range),模拟真实 Range 请求会命中的场景。
	var cumulative int64
	for i, seg := range segs {
		if i == 0 {
			cumulative = int64(seg.Length)
			continue
		}
		if cumulative > 5 && cumulative < int64(len(content))-5 {
			break
		}
		cumulative += int64(seg.Length)
	}
	start := cumulative - 3
	end := cumulative + 3
	if start < 0 || end > int64(len(content)) {
		t.Fatalf("test setup produced an out-of-range boundary window [%d,%d)", start, end)
	}
	r2 := NewSegmentReader(mount, segs, uint64(len(content)))
	defer r2.Close()
	if _, err := r2.Seek(start, io.SeekStart); err != nil {
		t.Fatalf("Seek: %v", err)
	}
	buf := make([]byte, end-start)
	if _, err := io.ReadFull(r2, buf); err != nil {
		t.Fatalf("ReadFull across boundary: %v", err)
	}
	if want := content[start:end]; !bytes.Equal(buf, want) {
		t.Fatalf("cross-boundary read = %q, want %q", buf, want)
	}
}

func TestSegmentReaderReadPastEndReturnsEOF(t *testing.T) {
	mount := newSyntheticMount(t, 2)
	content := []byte("short")
	segs := writeTestContent(t, mount, content, 4096)

	r := NewSegmentReader(mount, segs, uint64(len(content)))
	defer r.Close()
	if _, err := r.Seek(int64(len(content)), io.SeekStart); err != nil {
		t.Fatalf("Seek to end: %v", err)
	}
	buf := make([]byte, 1)
	n, err := r.Read(buf)
	if n != 0 || err != io.EOF {
		t.Fatalf("Read at end = (%d, %v), want (0, io.EOF)", n, err)
	}
}

func TestSegmentReaderSeekNegativeFails(t *testing.T) {
	mount := newSyntheticMount(t, 1)
	r := NewSegmentReader(mount, nil, 0)
	defer r.Close()
	if _, err := r.Seek(-1, io.SeekStart); err == nil {
		t.Fatalf("Seek(-1) succeeded, want an error")
	}
}

func TestSegmentReaderEmptyContentReadsEOFImmediately(t *testing.T) {
	mount := newSyntheticMount(t, 1)
	r := NewSegmentReader(mount, nil, 0)
	defer r.Close()
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		t.Fatalf("Seek(0, SeekEnd): %v", err)
	}
	if size != 0 {
		t.Fatalf("size = %d, want 0", size)
	}
	buf := make([]byte, 1)
	n, err := r.Read(buf)
	if n != 0 || err != io.EOF {
		t.Fatalf("Read on empty content = (%d, %v), want (0, io.EOF)", n, err)
	}
}
