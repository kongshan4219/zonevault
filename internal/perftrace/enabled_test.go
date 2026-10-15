//go:build zvperf

package perftrace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type busyError struct{}

func (busyError) Error() string { return "busy" }
func (busyError) Code() int     { return 5 }
func TestRecorderConcurrentCloseAndSQL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	close, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	SQL("exec", Now(), fmtWrappedBusy())
	SQL("exec", Now(), context.Canceled)
	s := Snapshot()
	timing := s["sql"].(map[string]Timing)["exec"]
	if timing.Count != 2 || timing.Busy != 1 || timing.Canceled != 1 {
		t.Fatal(timing)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				Event("task", "id", "file", 10, "")
			}
		}()
	}
	if e = close(); e != nil {
		t.Fatal(e)
	}
	wg.Wait()
	if e = close(); e != nil {
		t.Fatal(e)
	}
	info, e := os.Stat(path)
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal("record permissions", e)
	}
	if _, e = Open(path); !os.IsExist(e) {
		t.Fatal("must not overwrite previous evidence", e)
	}
}
func fmtWrappedBusy() error { return errors.Join(errors.New("wrapper"), busyError{}) }
func TestRecorderBudgetIsVisible(t *testing.T) {
	close, e := Open(filepath.Join(t.TempDir(), "events.jsonl"))
	if e != nil {
		t.Fatal(e)
	}
	defer close()
	r := active.Load()
	r.n = 256 << 20
	Event("x", "", "", 0, "")
	if Snapshot()["dropped"] != uint64(1) {
		t.Fatal("silent dropped event")
	}
}
