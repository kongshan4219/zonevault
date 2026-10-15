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
	"time"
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
	e := fileRequests(dir)(func(x requestRecord) error {
		rows = append(rows, x)
		return nil
	})
	return rows, e
}
func fileRequests(dir string) requestSource {
	return func(visit func(requestRecord) error) error {
		return jsonLines(filepath.Join(dir, "requests.jsonl"), func(b []byte) error {
			var x requestRecord
			if e := json.Unmarshal(b, &x); e != nil {
				return e
			}
			return visit(x)
		})
	}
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
	commits := map[string]map[string]int{}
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
		if c, ok := stages["content_committed"]; ok {
			key := req.Phase + "/" + req.Op
			if commits[key] == nil {
				commits[key] = map[string]int{}
			}
			commits[key][c.Detail]++
		}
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
			for _, kind := range []string{"gc_wait_write", "gc_executing"} {
				if at, ok := current[kind]; ok {
					g[kind+"NS"] = at.NS
				}
			}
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
	var terminalEvidence any = terminal
	if len(paths) == 0 {
		// 没有观测事件不能解释成任务未发布；普通构建靠对象与完整性证据核对终态。
		terminalEvidence = map[string]any{"accepted": len(requests), "published": nil, "failed": nil, "unfinished": nil, "unobserved": len(requests)}
	}
	return map[string]any{"instrumented": len(paths) > 0, "taskDurationsMS": durations, "taskTerminals": terminalEvidence, "contentCommitKinds": commits, "gc": gc, "gcWorkloadWindows": gcWorkloadWindows(rows, gc), "zoneResets": resets, "ordinaryBuildLimitation": "without events, publication is only a batch polling upper bound; terminal evidence is objects/integrity"}, nil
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
	result := map[string]any{"measureStartNS": start, "measureEndNS": end, "scope": "span from first timed request start to last timed request completion; includes gaps; no samples is unknown, not zero cost"}
	if start == 0 {
		return result, nil
	}
	peaks := map[string]float64{}
	first := map[string]map[string]any{}
	last := map[string]map[string]any{}
	samples := 0
	var counters resourceCounters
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
		counters.observe(s)
		peak := func(k string, v any) {
			if n, ok := v.(float64); ok {
				if _, exists := peaks[k]; !exists || n > peaks[k] {
					peaks[k] = n
				}
			}
		}
		var jointRSS float64
		rssSamples := 0
		for _, who := range []string{"server", "client"} {
			if p, ok := s[who].(map[string]any); ok {
				if st, ok := p["status"].(map[string]any); ok {
					peak(who+"RSSBytes", st["VmRSS"])
					if n, ok := st["VmRSS"].(float64); ok {
						jointRSS += n
						rssSamples++
					}
				}
				peak(who+"FDs", p["fds"])
			}
		}
		if rssSamples == 2 {
			peak("serverAndClientRSSBytes", jointRSS)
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
	result["counterDeltas"] = counters.report()
	result["observerFirstByPID"] = first
	result["observerLastByPID"] = last
	result["observerCounterDeltasByPID"] = observerDeltas(first, last)
	if len(swapFirst) > 0 {
		result["swapInPages"] = swapLast["pswpin"].(float64) - swapFirst["pswpin"].(float64)
		result["swapOutPages"] = swapLast["pswpout"].(float64) - swapFirst["pswpout"].(float64)
	}
	return result, e
}

// resourceEnvelope 单列从准备到排空/校验的采样范围，避免短于一秒的接受窗口漏掉后台开销。
func resourceEnvelope(dir string) (map[string]any, error) {
	var first, last int64
	e := jsonLines(filepath.Join(dir, "host-samples.jsonl"), func(b []byte) error {
		var s struct{ NS int64 }
		if e := json.Unmarshal(b, &s); e != nil {
			return e
		}
		if first == 0 || s.NS < first {
			first = s.NS
		}
		last = max(last, s.NS)
		return nil
	})
	if os.IsNotExist(e) {
		return sqliteResources(dir)
	}
	if e != nil {
		return nil, e
	}
	r, e := resourceReport(dir, []requestRecord{{Phase: "measure", Start: first, End: last}})
	if e != nil {
		return nil, e
	}
	r["available"] = first > 0
	r["scope"] = "all host samples: preparation, workload, drain and verification; excludes normal API cleanup after sampling stops; peaks are sampled lower bounds"
	return r, nil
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
func reportCase(dir string, source requestSource) (map[string]any, error) {
	stats := requestSummary{}
	var stageRows []requestRecord
	var start, end int64
	hasGC := false
	acceptedUpload := func(r requestRecord) bool { return strings.HasPrefix(r.Op, "upload-") && r.Status == 202 }
	e := source(func(r requestRecord) error {
		stats.add(r)
		if acceptedUpload(r) {
			stageRows = append(stageRows, r)
		}
		if r.Phase == "measure" {
			if start == 0 || r.Start < start {
				start = r.Start
			}
			end = max(end, r.End)
			hasGC = hasGC || strings.HasPrefix(r.Op, "gc-")
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	summary := stats.result()
	stats = nil
	// 只有 GC 阶段分组需要保留其有界背景负载；海量元数据请求只保留数值统计。
	if hasGC {
		if e = source(func(r requestRecord) error {
			if r.Phase == "measure" && !acceptedUpload(r) {
				stageRows = append(stageRows, r)
			}
			return nil
		}); e != nil {
			return nil, e
		}
	}
	st, e := stageReport(dir, stageRows)
	if e != nil {
		return nil, e
	}
	resources, e := resourceReport(dir, []requestRecord{{Phase: "measure", Start: start, End: end}})
	if e != nil {
		return nil, e
	}
	resources["wholeScenario"], e = resourceEnvelope(dir)
	if e != nil {
		return nil, e
	}
	swap, e := swapReport(dir, source)
	if e != nil {
		return nil, e
	}
	if e = writeJSON(filepath.Join(dir, "swap-activity.json"), swap); e != nil {
		return nil, e
	}
	if e = writeJSON(filepath.Join(dir, "stages.json"), st); e != nil {
		return nil, e
	}
	if e = writeJSON(filepath.Join(dir, "resources.json"), resources); e != nil {
		return nil, e
	}
	return summary, csvSummary(filepath.Join(dir, "summary.csv"), summary)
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
	excluded := map[string]string{}
	for _, p := range paths {
		dir := filepath.Dir(p)
		s, e := reportCase(dir, fileRequests(dir))
		if e != nil {
			return e
		}
		if e = writeJSON(filepath.Join(dir, "requests-summary.json"), s); e != nil {
			return e
		}
		name := filepath.Base(dir)
		var summary struct {
			Status                                  string
			BatchCompleteSeconds, BatchMiBPerSecond *float64
		}
		var cleanup struct{ Status string }
		se := decodeJSON(filepath.Join(dir, "summary.json"), &summary)
		ce := decodeJSON(filepath.Join(dir, "cleanup.json"), &cleanup)
		if se != nil || ce != nil || summary.Status != "completed" || cleanup.Status != "clean" {
			excluded[name] = fmt.Sprintf("summary=%s cleanup=%s; incomplete or unclean cases are not repetitions", summary.Status, cleanup.Status)
			continue
		}
		if i := strings.LastIndex(name, "-r"); i >= 0 {
			name = name[:i]
		}
		add := func(key string, value any) {
			if n, ok := value.(float64); ok {
				all[name+"/"+key] = append(all[name+"/"+key], n)
			}
		}
		if summary.BatchCompleteSeconds != nil {
			add("batch/completeSeconds", *summary.BatchCompleteSeconds)
		}
		if summary.BatchMiBPerSecond != nil {
			add("batch/MiBPerSecond", *summary.BatchMiBPerSecond)
		}
		for g, v := range s {
			m := v.(map[string]any)
			for _, metric := range []string{"opsPerSecond", "MiBPerSecond", "errorRate", "backpressureRate"} {
				add(g+"/"+metric, m[metric])
			}
			for _, percentile := range []string{"p50", "p95", "p99", "max"} {
				add(g+"/"+percentile+"MS", m["latencyMS"].(map[string]any)[percentile])
				add(g+"/ttfb/"+percentile+"MS", m["ttfbMS"].(map[string]any)[percentile])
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
		median := v[len(v)/2]
		if len(v)%2 == 0 {
			median = (v[len(v)/2-1] + median) / 2
		}
		variation[k] = map[string]any{"repetitions": len(v), "median": median, "min": v[0], "max": v[len(v)-1], "sampleCV": cv}
	}
	if e = writeJSON(filepath.Join(root, "variation.json"), variation); e != nil {
		return e
	}
	executable, _ := os.Executable()
	sources := map[string]string{}
	for _, p := range []string{"internal/perfbaseline/report.go", "internal/perfbaseline/resource_counters.go", "internal/perfbaseline/sqlite_report.go", "internal/perfbaseline/gc_report.go", "internal/perfbaseline/records.go", "internal/perfbaseline/request_summary.go", "internal/perfbaseline/swap.go"} {
		sources[p] = shaFile(p)
	}
	if e = writeJSON(filepath.Join(root, "aggregation.json"), map[string]any{"generatedUTC": time.Now().UTC(), "aggregatorSHA256": shaFile(executable), "workingTreeCommit": commandOutput("git", "rev-parse", "HEAD"), "gitStatus": commandOutput("git", "status", "--porcelain"), "sourceSHA256": sources, "excludedFromVariation": excluded, "variationSemantics": "distribution of per-run statistics from completed and clean cases; never a pooled request percentile; sample CV requires at least three runs"}); e != nil {
		return e
	}
	return checksums(root)
}
