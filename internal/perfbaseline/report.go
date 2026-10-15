package perfbaseline

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type event struct {
	NS                     int64 `json:"ns"`
	Kind, ID, Path, Detail string
	Bytes                  uint64
}

func jsonLines(path string, fn func([]byte) error) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64<<10), 4<<20)
	for s.Scan() {
		if e = fn(s.Bytes()); e != nil {
			return e
		}
	}
	return s.Err()
}
func loadRequests(dir string) ([]requestRecord, error) {
	var rows []requestRecord
	e := jsonLines(filepath.Join(dir, "requests.jsonl"), func(b []byte) error {
		var x requestRecord
		if e := json.Unmarshal(b, &x); e != nil {
			return e
		}
		rows = append(rows, x)
		return nil
	})
	return rows, e
}
func stageReport(dir string, rows []requestRecord) (map[string]any, error) {
	paths, e := filepath.Glob(filepath.Join(dir, "events-*.jsonl"))
	if e != nil {
		return nil, e
	}
	byID := map[string]map[string]event{}
	var events []event
	for _, p := range paths {
		if e = jsonLines(p, func(b []byte) error {
			var v event
			if e := json.Unmarshal(b, &v); e != nil {
				return e
			}
			events = append(events, v)
			if v.ID != "" && v.Kind != "zone_reset" {
				if byID[v.ID] == nil {
					byID[v.ID] = map[string]event{}
				}
				byID[v.ID][v.Kind] = v
			}
			return nil
		}); e != nil {
			return nil, e
		}
	}
	sort.Slice(events, func(i, j int) bool { return events[i].NS < events[j].NS })
	requests := map[string]requestRecord{}
	for _, x := range rows {
		if strings.HasPrefix(x.Op, "upload-") && x.Status == 202 {
			requests[x.Name] = x
		}
	}
	values := map[string][]float64{}
	terminal := map[string]int{"accepted": len(requests), "published": 0, "failed": 0, "unfinished": 0}
	seen := map[string]bool{}
	for _, stages := range byID {
		enqueued, ok := stages["task_enqueued"]
		if !ok {
			continue
		}
		req, ok := requests[filepath.Base(enqueued.Path)]
		if !ok {
			continue
		}
		seen[req.Name] = true
		if _, ok = stages["file_published"]; ok {
			terminal["published"]++
		} else if _, ok = stages["task_failed"]; ok {
			terminal["failed"]++
		} else {
			terminal["unfinished"]++
		}
		pairs := [][2]string{{"task_enqueued", "task_consume"}, {"task_consume", "content_committed"}, {"content_committed", "file_published"}, {"file_published", "task_cleanup"}}
		for _, p := range pairs {
			a, aok := stages[p[0]]
			b, bok := stages[p[1]]
			if aok && bok {
				key := req.Phase + "/" + req.Op + "/" + p[0] + "→" + p[1]
				values[key] = append(values[key], float64(b.NS-a.NS)/1e6)
			}
		}
		if p, ok := stages["file_published"]; ok {
			key := req.Phase + "/" + req.Op + "/request→published"
			values[key] = append(values[key], float64(p.NS-req.Start)/1e6)
		}
	}
	for n := range requests {
		if !seen[n] {
			terminal["unfinished"]++
		}
	}
	durations := map[string]any{}
	for k, v := range values {
		durations[k] = quantiles(v)
	}
	var gc []map[string]any
	var current map[string]event
	resets := []event{}
	for _, v := range events {
		switch v.Kind {
		case "zone_reset":
			resets = append(resets, v)
		case "gc_wait_reads":
			current = map[string]event{v.Kind: v}
		case "gc_wait_write", "gc_executing":
			if current != nil {
				current[v.Kind] = v
			}
		case "gc_end":
			if current == nil {
				continue
			}
			g := map[string]any{"kind": v.ID, "startNS": current["gc_wait_reads"].NS, "endNS": v.NS}
			pairs := [][2]string{{"gc_wait_reads", "gc_wait_write"}, {"gc_wait_write", "gc_executing"}}
			for _, p := range pairs {
				a, ok := current[p[0]]
				b, ok2 := current[p[1]]
				if ok && ok2 {
					g[p[0]+"MS"] = float64(b.NS-a.NS) / 1e6
				}
			}
			if a, ok := current["gc_executing"]; ok {
				g["executeMS"] = float64(v.NS-a.NS) / 1e6
			}
			gc = append(gc, g)
			current = nil
		}
	}
	return map[string]any{"instrumented": len(paths) > 0, "taskDurationsMS": durations, "taskTerminals": terminal, "gc": gc, "zoneResets": resets, "ordinaryBuildLimitation": "without events, publication is only a batch polling upper bound; terminal evidence is objects/integrity"}, nil
}
func resourceReport(dir string, rows []requestRecord) (map[string]any, error) {
	var start, end int64
	for _, r := range rows {
		if r.Phase != "measure" {
			continue
		}
		if start == 0 || r.Start < start {
			start = r.Start
		}
		if r.End > end {
			end = r.End
		}
	}
	result := map[string]any{"measureStartNS": start, "measureEndNS": end}
	if start == 0 {
		return result, nil
	}
	peaks := map[string]float64{}
	first := map[string]map[string]any{}
	last := map[string]map[string]any{}
	samples := 0
	swapFirst, swapLast := map[string]any{}, map[string]any{}
	e := jsonLines(filepath.Join(dir, "host-samples.jsonl"), func(b []byte) error {
		var s map[string]any
		if e := json.Unmarshal(b, &s); e != nil {
			return e
		}
		ns, _ := s["ns"].(float64)
		if int64(ns) < start || int64(ns) > end {
			return nil
		}
		samples++
		peak := func(k string, v any) {
			if n, ok := v.(float64); ok && n > peaks[k] {
				peaks[k] = n
			}
		}
		for _, who := range []string{"server", "client"} {
			if p, ok := s[who].(map[string]any); ok {
				if st, ok := p["status"].(map[string]any); ok {
					peak(who+"RSSBytes", st["VmRSS"])
				}
				peak(who+"FDs", p["fds"])
			}
		}
		if db, ok := s["databaseFiles"].(map[string]any); ok {
			for k, v := range db {
				peak(k, v)
			}
		}
		if o, ok := s["observer"].(map[string]any); ok {
			for _, k := range []string{"queueCount", "queueBytes", "cacheUsed", "oldestTaskMS", "heapAlloc", "goroutines"} {
				peak(k, o[k])
			}
			pid := fmt.Sprint(o["pid"])
			if first[pid] == nil {
				first[pid] = o
			}
			last[pid] = o
		}
		if vm, ok := s["vmstat"].(map[string]any); ok {
			if len(swapFirst) == 0 {
				swapFirst = vm
			}
			swapLast = vm
		}
		return nil
	})
	if os.IsNotExist(e) {
		e = nil
	}
	result["samples"] = samples
	result["peaks"] = peaks
	result["observerFirstByPID"] = first
	result["observerLastByPID"] = last
	if len(swapFirst) > 0 {
		result["swapInPages"] = swapLast["pswpin"].(float64) - swapFirst["pswpin"].(float64)
		result["swapOutPages"] = swapLast["pswpout"].(float64) - swapFirst["pswpout"].(float64)
	}
	return result, e
}
func csvSummary(path string, summary map[string]any) error {
	f, e := os.Create(path)
	if e != nil {
		return e
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"group", "n", "success", "failed", "backpressure", "opsPerSecond", "MiBPerSecond", "p50MS", "p95MS", "p99MS"})
	keys := []string{}
	for k := range summary {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		m := summary[k].(map[string]any)
		lat := m["latencyMS"].(map[string]any)
		row := []string{k}
		for _, x := range []string{"n", "success", "failed", "backpressure", "opsPerSecond", "MiBPerSecond"} {
			row = append(row, fmt.Sprint(m[x]))
		}
		for _, x := range []string{"p50", "p95", "p99"} {
			row = append(row, fmt.Sprint(lat[x]))
		}
		_ = w.Write(row)
	}
	w.Flush()
	return w.Error()
}
func reportCase(dir string, rows []requestRecord) error {
	st, e := stageReport(dir, rows)
	if e != nil {
		return e
	}
	resources, e := resourceReport(dir, rows)
	if e != nil {
		return e
	}
	swap, e := swapReport(dir, rows)
	if e != nil {
		return e
	}
	if e = writeJSON(filepath.Join(dir, "swap-activity.json"), swap); e != nil {
		return e
	}
	if e = writeJSON(filepath.Join(dir, "stages.json"), st); e != nil {
		return e
	}
	if e = writeJSON(filepath.Join(dir, "resources.json"), resources); e != nil {
		return e
	}
	return csvSummary(filepath.Join(dir, "summary.csv"), summarize(rows))
}

// reaggregate 只读原始 JSONL 重算，保留原始 manifest 与验收状态。
func reaggregate(root string) error {
	paths, e := filepath.Glob(filepath.Join(root, "*", "requests.jsonl"))
	if e != nil {
		return e
	}
	if len(paths) == 0 {
		return fmt.Errorf("no request evidence found")
	}
	all := map[string][]float64{}
	for _, p := range paths {
		dir := filepath.Dir(p)
		rows, e := loadRequests(dir)
		if e != nil {
			return e
		}
		if e = reportCase(dir, rows); e != nil {
			return e
		}
		s := summarize(rows)
		if e = writeJSON(filepath.Join(dir, "requests-summary.json"), s); e != nil {
			return e
		}
		name := filepath.Base(dir)
		if i := strings.LastIndex(name, "-r"); i >= 0 {
			name = name[:i]
		}
		for g, v := range s {
			m := v.(map[string]any)
			all[name+"/"+g+"/opsPerSecond"] = append(all[name+"/"+g+"/opsPerSecond"], m["opsPerSecond"].(float64))
			if p, ok := m["latencyMS"].(map[string]any)["p50"].(float64); ok {
				all[name+"/"+g+"/p50MS"] = append(all[name+"/"+g+"/p50MS"], p)
			}
		}
	}
	variation := map[string]any{}
	for k, v := range all {
		sort.Float64s(v)
		var sum, ss float64
		for _, n := range v {
			sum += n
		}
		mean := sum / float64(len(v))
		for _, n := range v {
			ss += (n - mean) * (n - mean)
		}
		cv := any(nil)
		if len(v) >= 3 && mean != 0 {
			cv = math.Sqrt(ss/float64(len(v)-1)) / mean
		}
		variation[k] = map[string]any{"repetitions": len(v), "median": v[len(v)/2], "min": v[0], "max": v[len(v)-1], "sampleCV": cv}
	}
	if e = writeJSON(filepath.Join(root, "variation.json"), variation); e != nil {
		return e
	}
	return checksums(root)
}
