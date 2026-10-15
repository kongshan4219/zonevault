package perfbaseline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPreflightAllowsSwapInButRejectsSwapOut(t *testing.T) {
	before := map[string]int64{"pswpin": 100, "pswpout": 20}
	for _, tc := range []struct {
		in, out int64
		ok      bool
	}{{100, 20, true}, {540, 20, true}, {100, 21, false}, {540, 21, false}, {99, 20, false}, {100, 19, false}} {
		if e := preflightSwapError(before, map[string]int64{"pswpin": tc.in, "pswpout": tc.out}); (e == nil) != tc.ok {
			t.Fatalf("in=%d out=%d: %v", tc.in, tc.out, e)
		}
	}
}

func TestSwapReportLabelsOverlapAndMissingCoverage(t *testing.T) {
	dir := t.TempDir()
	data := "{\"ns\":10,\"vmstat\":{\"pswpin\":100,\"pswpout\":10}}\n" +
		"{\"ns\":20,\"vmstat\":{\"pswpin\":105,\"pswpout\":10}}\n" +
		"{\"ns\":30,\"vmstat\":{\"pswpin\":105,\"pswpout\":10}}\n" +
		"{\"ns\":40,\"vmstat\":{\"pswpin\":105,\"pswpout\":11}}\n"
	if e := os.WriteFile(filepath.Join(dir, "host-samples.jsonl"), []byte(data), 0600); e != nil {
		t.Fatal(e)
	}
	rows := []requestRecord{
		{Op: "get", Phase: "measure", Start: 5, End: 9, Status: 200},
		{Op: "get", Phase: "measure", Start: 12, End: 15, Status: 200},
		{Op: "get", Phase: "measure", Start: 20, End: 30, Status: 200},
		{Op: "get", Phase: "measure", Start: 39, End: 41, Status: 200},
		{Op: "put", Phase: "measure", Start: 11, End: 35, Status: 503, Code: "CACHE_BUSY"},
	}
	r, e := swapReport(dir, sliceRequests(rows))
	if e != nil {
		t.Fatal(e)
	}
	counts := r["requestCounts"].(map[string]int)
	if counts["sampling-incomplete"] != 2 || counts["swap-in-observed"] != 1 || counts["no-swap-observed"] != 1 || counts["swap-out-observed"] != 1 {
		t.Fatal(counts)
	}
	want := []string{"sampling-incomplete", "swap-in-observed", "no-swap-observed", "sampling-incomplete", "swap-out-observed"}
	n := 0
	e = jsonLines(filepath.Join(dir, "requests-swap.jsonl"), func(b []byte) error {
		var v struct {
			Line            int    `json:"line"`
			SwapClass       string `json:"class"`
			SwapInObserved  bool   `json:"in"`
			SwapOutObserved bool   `json:"out"`
		}
		if e := json.Unmarshal(b, &v); e != nil {
			return e
		}
		if n >= len(rows) || v.Line != n+1 || v.SwapClass != want[n] {
			t.Fatalf("row %d: %+v", n, v)
		}
		if n == 3 && !v.SwapOutObserved || n == 4 && (!v.SwapInObserved || !v.SwapOutObserved) {
			t.Fatalf("overlap evidence lost: %+v", v)
		}
		n++
		return nil
	})
	if e != nil || n != len(rows) {
		t.Fatalf("rows=%d error=%v", n, e)
	}
	r, e = swapReport(t.TempDir(), sliceRequests(rows))
	if e != nil || r["requestCounts"].(map[string]int)["sampling-incomplete"] != len(rows) {
		t.Fatalf("missing samples falsely classified: %v %v", r, e)
	}
	diagnostic := t.TempDir()
	values := []any{
		map[string]any{"host": swapSample{NS: 10, VMStat: map[string]int64{"pswpin": 100, "pswpout": 10}}},
		map[string]any{"host": swapSample{NS: 20, VMStat: map[string]int64{"pswpin": 105, "pswpout": 10}}},
		map[string]any{"phase": "injected-5500ms", "lockAcquiredNS": 25},
	}
	if e = writeJSON(filepath.Join(diagnostic, "sqlite-samples.json"), values); e != nil {
		t.Fatal(e)
	}
	r, e = swapReport(diagnostic, sliceRequests(rows))
	if e != nil || r["samples"] != 2 || r["requestCounts"].(map[string]int)["swap-in-observed"] != 1 || r["requestCounts"].(map[string]int)["sampling-incomplete"] != 4 {
		t.Fatalf("diagnostic sampling: %v %v", r, e)
	}
}
