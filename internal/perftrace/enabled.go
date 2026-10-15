//go:build zvperf

package perftrace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// Enabled 只在显式测试构建中为真，正常构建的调用由编译器消除。
const Enabled = true

type Record struct {
	NS     int64  `json:"ns"`
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	Path   string `json:"path,omitempty"`
	Bytes  uint64 `json:"bytes,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Timing 的桶上界依次为 0.1/0.5/1/5/10/50/100/500/1000/5000 毫秒及更长。
type Timing struct {
	Count, Errors, Busy, Canceled uint64
	TotalNS, MaxNS                int64
	Buckets                       [11]uint64
}

type recorder struct {
	mu      sync.Mutex
	f       *os.File
	w       *bufio.Writer
	n       int64
	dropped uint64
	err     error
	closed  bool
	timing  map[string]Timing
}

var active atomic.Pointer[recorder]

// Now 返回同一主机进程间可比较的单调时间，不使用墙上时钟相减。
func Now() int64 {
	var t unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &t); err != nil {
		panic(err)
	}
	return t.Nano()
}

// Open 仅由校验过独立 fixture 的测试启动入口调用。
func Open(path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	r := &recorder{f: f, w: bufio.NewWriterSize(f, 256<<10), timing: make(map[string]Timing)}
	if !active.CompareAndSwap(nil, r) {
		f.Close()
		return nil, errors.New("performance recorder already open")
	}
	return func() error {
		active.CompareAndSwap(r, nil)
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.closed {
			return r.err
		}
		r.closed = true
		r.err = errors.Join(r.err, r.w.Flush(), r.f.Close())
		return r.err
	}, nil
}

// Event 记录不含认证或 SQL 参数的阶段事件，输出上限 256 MiB。
func Event(kind, id, path string, size uint64, detail string) {
	r := active.Load()
	if r == nil {
		return
	}
	b, err := json.Marshal(Record{Now(), kind, id, path, size, detail})
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.err != nil || r.n+int64(len(b))+1 > 256<<20 {
		r.dropped++
		return
	}
	n, e := r.w.Write(append(b, '\n'))
	r.n += int64(n)
	r.err = e
}

// SQL 仅聚合计时和驱动错误码，绝不记录 SQL 文本、参数或密码。
func SQL(kind string, start int64, err error) {
	r := active.Load()
	if r == nil {
		return
	}
	d := Now() - start
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.timing[kind]
	t.Count++
	t.TotalNS += d
	if d > t.MaxNS {
		t.MaxNS = d
	}
	if err != nil {
		t.Errors++
		var code interface{ Code() int }
		if errors.As(err, &code) && (code.Code()&255 == 5 || code.Code()&255 == 6) {
			t.Busy++
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Canceled++
		}
	}
	i := 0
	for _, limit := range []int64{100000, 500000, 1000000, 5000000, 10000000, 50000000, 100000000, 500000000, 1000000000, 5000000000} {
		if d <= limit {
			break
		}
		i++
	}
	t.Buckets[i]++
	r.timing[kind] = t
}

// Snapshot 同时刷新阶段事件，返回从启动累计的统计；调用者计算区间差分。
func Snapshot() map[string]any {
	r := active.Load()
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.w.Flush(); err != nil {
		r.err = err
	}
	t := make(map[string]Timing, len(r.timing))
	for k, v := range r.timing {
		t[k] = v
	}
	msg := ""
	if r.err != nil {
		msg = r.err.Error()
	}
	return map[string]any{"sql": t, "eventBytes": r.n, "dropped": r.dropped, "writeError": msg, "utc": time.Now().UTC()}
}
