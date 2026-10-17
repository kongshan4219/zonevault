//go:build zvfault

package faultprobe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestRealBarriersCannotInjectWritesOrErrno 确认真盘入口即使收到错误控制文件，也在写前拒绝软件注入。
func TestRealBarriersCannotInjectWritesOrErrno(t *testing.T) {
	root := t.TempDir()
	nr, nw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer nr.Close()
	defer nw.Close()
	gr, gw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer gr.Close()
	defer gw.Close()
	if err := OpenBarriersOnly(root, nw, gr); err != nil {
		t.Fatal(err)
	}
	defer func() { state.trace.Close(); state.trace = nil; state.root = ""; state.barriersOnly = false }()
	f, err := os.Create(filepath.Join(root, "unchanged"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, a := range []arm{
		{ID: "error", Point: "zone.write", Action: "eio", Hit: 1, Bytes: 4096},
		{ID: "partial", Point: "zone.write", Action: "kill", Hit: 1, Bytes: 4096},
		{ID: "wrong-boundary", Point: "zone.read", Action: "kill", Hit: 1},
		{ID: "sql-receipt", Point: "sqlite.commit.return", Action: "kill", Hit: 1},
		{ID: "deferred-error", Point: "zone.open", Action: "pause-eio", Hit: 1},
	} {
		b, _ := json.Marshal(a)
		if err := os.WriteFile(filepath.Join(root, "fault.json"), b, 0600); err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Error("unsafe control accepted")
				}
			}()
			_, _ = Write(f, bytes.Repeat([]byte{1}, 8192))
		}()
		i, _ := f.Stat()
		if i.Size() != 0 {
			t.Fatal("mutation preceded safety rejection")
		}
	}
	for _, point := range []string{"zone.open", "zone.reset", "startup.ready"} {
		b, _ := json.Marshal(arm{ID: point, Point: point, Action: "kill", Hit: 1})
		if err := os.WriteFile(filepath.Join(root, "fault.json"), b, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := gw.Write([]byte{'c'}); err != nil {
			t.Fatal(err)
		}
		Hit(point, map[string]any{"zone": 0})
	}
	RecordError("actual-error", fmt.Errorf("wrapped: %w", syscall.EROFS), map[string]any{"zone": 0})
	b, err := os.ReadFile(filepath.Join(root, "fault-events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(b), []byte{'\n'})
	if len(lines) != 4 {
		t.Fatalf("events=%d", len(lines))
	}
	var event struct {
		Detail struct {
			Errno int `json:"errno"`
		} `json:"detail"`
	}
	if err := json.Unmarshal(lines[3], &event); err != nil {
		t.Fatal(err)
	}
	if event.Detail.Errno != int(syscall.EROFS) {
		t.Fatalf("errno=%d", event.Detail.Errno)
	}
}
