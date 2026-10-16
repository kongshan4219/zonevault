//go:build zvfault

package faultprobe

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const Enabled = true

var state struct {
	sync.Mutex
	root                string
	trace, notify, gate *os.File
	id                  string
	count               int
	barriersOnly        bool
}

type arm struct {
	ID     string `json:"id"`
	Point  string `json:"point"`
	Action string `json:"action"`
	Hit    int    `json:"hit"`
	Bytes  int    `json:"bytes"`
}

// Open 由已验证独立配置的组装层调用；管道属于父控制器，无网络故障入口。
func Open(root string, notify, gate *os.File) error {
	state.Lock()
	defer state.Unlock()
	if state.trace != nil {
		return errors.New("fault probe already configured")
	}
	f, err := os.OpenFile(filepath.Join(root, "fault-events.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	state.root, state.trace, state.notify, state.gate = root, f, notify, gate
	return nil
}

// OpenBarriersOnly 用于单独的真盘专项构建，只允许调用前和启动屏障，禁止软件错误或部分写注入。
func OpenBarriersOnly(root string, notify, gate *os.File) error {
	if err := Open(root, notify, gate); err != nil {
		return err
	}
	state.Lock()
	state.barriersOnly = true
	state.Unlock()
	return nil
}

// RecordError 保留实际系统调用返回的 errno，不生成或替换错误。
func RecordError(point string, err error, detail map[string]any) {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		detail["errno"] = int(errno)
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		detail["sqliteCode"] = coded.Code()
	}
	detail["error"] = err.Error()
	emit(point, arm{}, detail)
}

func selected(point string) arm {
	state.Lock()
	defer state.Unlock()
	if state.root == "" {
		return arm{}
	}
	b, err := os.ReadFile(filepath.Join(state.root, "fault.json"))
	if os.IsNotExist(err) {
		return arm{}
	}
	var a arm
	if err != nil || json.Unmarshal(b, &a) != nil || a.ID == "" || a.Hit < 1 {
		panic("invalid fault control file")
	}
	if state.barriersOnly && (a.Action != "kill" || (a.Point != "zone.open" && a.Point != "zone.reset" && a.Point != "startup.ready")) {
		panic("real-device probe permits only pre-call and startup barriers")
	}
	if a.Point != point {
		return arm{}
	}
	if state.id != a.ID {
		state.id, state.count = a.ID, 0
	}
	state.count++
	if state.count != a.Hit {
		return arm{}
	}
	return a
}

func emit(point string, a arm, detail map[string]any) {
	state.Lock()
	defer state.Unlock()
	if state.trace == nil {
		return
	}
	b, err := json.Marshal(map[string]any{"point": point, "pid": os.Getpid(), "utc": time.Now().UTC(), "id": a.ID, "action": a.Action, "detail": detail})
	if err != nil {
		panic(err)
	}
	b = append(b, '\n')
	if _, err := state.trace.Write(b); err != nil {
		panic(err)
	}
	if a.ID != "" {
		if _, err := state.notify.Write(b); err != nil {
			panic(err)
		}
	}
}

func finish(point string, a arm, detail map[string]any) error {
	if detail == nil {
		detail = make(map[string]any)
	}
	if a.Action == "eio" {
		detail["injectedErrno"] = int(syscall.EIO)
	}
	if a.Action == "enospc" {
		detail["injectedErrno"] = int(syscall.ENOSPC)
	}
	emit(point, a, detail)
	switch a.Action {
	case "", "short":
		return nil
	case "kill":
		var b [1]byte
		if _, err := io.ReadFull(state.gate, b[:]); err != nil {
			os.Exit(125)
		}
		return nil
	case "eio":
		return syscall.EIO
	case "enospc":
		return syscall.ENOSPC
	default:
		panic("unknown fault action: " + a.Action)
	}
}

// Hit 记录成功操作的返回边界；只有 kill 可以在此暂停，错误须放在 Check 或 Write。
func Hit(point string, detail map[string]any) {
	a := selected(point)
	if a.Action != "" && a.Action != "kill" {
		panic("non-kill action at success boundary")
	}
	_ = finish(point, a, detail)
}

// Check 在执行调用之前注入软件 errno，也可阻塞以检查 Reset 前的位置账本。
func Check(point string, detail map[string]any) error { return finish(point, selected(point), detail) }

// StageWriter 为普通缓存写调用提供部分字节和软件 errno 注入。
type StageWriter struct{ File *os.File }

func (w StageWriter) Write(p []byte) (int, error) { return writePoint("cache.write", w.File, p) }

// Write 在独立普通文件上实际写入指定对齐字节后报告软件 errno 或停在屏障，
// 不模拟设备持久化语义，也不将软件 errno 记成硬件 I/O 错误。
func Write(f *os.File, p []byte) (int, error) { return writePoint("zone.write", f, p) }
func writePoint(point string, f *os.File, p []byte) (int, error) {
	a := selected(point)
	want := len(p)
	if a.ID != "" {
		want = a.Bytes
		if want < 0 || want > len(p) || (point == "zone.write" && want%os.Getpagesize() != 0) {
			panic("invalid fault write length")
		}
	}
	n, err := f.Write(p[:want])
	if err != nil {
		return n, err
	}
	detail := map[string]any{"zone": filepath.Base(f.Name()), "written": n, "requested": len(p), "writeErrno": 0}
	if err := finish(point, a, detail); err != nil {
		return n, fmt.Errorf("software injected: %w", err)
	}
	return n, nil
}
