package perfbaseline

import (
	"fmt"
	"os"
	"path/filepath"
)

// sqliteResources 按已捕获的诊断窗口差分；没有连续采样的窗口不能补成零资源开销。
func sqliteResources(dir string) (map[string]any, error) {
	var rows []map[string]any
	e := decodeJSON(filepath.Join(dir, "sqlite-samples.json"), &rows)
	if os.IsNotExist(e) {
		return map[string]any{"available": false, "reason": "no host or SQLite diagnostic resource samples"}, nil
	}
	if e != nil {
		return nil, e
	}
	type window struct {
		counters    resourceCounters
		peaks       map[string]float64
		first, last map[string]map[string]any
	}
	windows := map[string]*window{}
	for _, r := range rows {
		host, ok := r["host"].(map[string]any)
		if !ok {
			continue
		}
		phase, _ := r["phase"].(string)
		w := windows[phase]
		if w == nil {
			w = &window{peaks: map[string]float64{}, first: map[string]map[string]any{}, last: map[string]map[string]any{}}
			windows[phase] = w
		}
		host["diagnostic"] = r["process"]
		w.counters.observe(host)
		peak := func(key string, value any) {
			if n, ok := value.(float64); ok {
				if _, exists := w.peaks[key]; !exists || n > w.peaks[key] {
					w.peaks[key] = n
				}
			}
		}
		if files, ok := r["files"].(map[string]any); ok {
			for name, size := range files {
				peak(name, size)
			}
		}
		process, _ := r["process"].(map[string]any)
		if status, ok := process["status"].(map[string]any); ok {
			peak("diagnosticRSSBytes", status["VmRSS"])
		}
		peak("diagnosticFDs", process["fds"])
		if observer, ok := r["observer"].(map[string]any); ok {
			observer["trace"] = observer["sql"]
			pid := fmt.Sprint(process["pid"])
			if w.first[pid] == nil {
				w.first[pid] = observer
			}
			w.last[pid] = observer
		}
	}
	byPhase := map[string]any{}
	for phase, w := range windows {
		byPhase[phase] = map[string]any{"counterDeltas": w.counters.report(), "peaks": w.peaks, "observerCounterDeltasByPID": observerDeltas(w.first, w.last)}
	}
	return map[string]any{"available": len(windows) > 0, "byPhase": byPhase, "scope": "captured SQLite diagnostic windows; database and workload share one process; absent or insufficient samples mean unknown; earlier runs sampled natural windows only"}, nil
}
