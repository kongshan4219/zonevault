package perfbaseline

import "strings"

type timeWindow struct {
	name       string
	start, end int64
}

// gcWorkloadWindows 只关联正式计时 GC；准备和清理 GC 不能混入阶段性能。
func gcWorkloadWindows(rows []requestRecord, events []map[string]any) []map[string]any {
	var background, calls []requestRecord
	var start, end int64
	for _, r := range rows {
		if r.Phase != "measure" {
			continue
		}
		if start == 0 || r.Start < start {
			start = r.Start
		}
		end = max(end, r.End)
		if strings.HasPrefix(r.Op, "gc-") {
			calls = append(calls, r)
		} else {
			background = append(background, r)
		}
	}
	var out []map[string]any
	for _, call := range calls {
		windows := []timeWindow{{"beforeTrigger", start, call.Start}}
		instrumented := false
		for _, event := range events {
			a, aok := event["startNS"].(int64)
			b, bok := event["gc_wait_writeNS"].(int64)
			c, cok := event["gc_executingNS"].(int64)
			d, dok := event["endNS"].(int64)
			if aok && bok && cok && dok && event["kind"] == strings.TrimPrefix(call.Op, "gc-") && call.Start <= a && a <= b && b <= c && c <= d && d <= call.End {
				windows = append(windows, timeWindow{"dispatch", call.Start, a}, timeWindow{"waitReads", a, b}, timeWindow{"waitWrite", b, c}, timeWindow{"execute", c, d}, timeWindow{"recovery", d, end})
				instrumented = true
				break
			}
		}
		if !instrumented {
			windows = append(windows, timeWindow{"gcHTTP", call.Start, call.End}, timeWindow{"recovery", call.End, end})
		}
		phases := map[string]any{}
		for _, w := range windows {
			phases[w.name] = windowStatistics(background, w)
		}
		out = append(out, map[string]any{"kind": call.Op, "requestStartNS": call.Start, "requestEndNS": call.End, "instrumented": instrumented, "windows": phases, "semantics": "request latency cohorts use start time and retain latency across boundaries; completion throughput attributes entire successful payload to its completion window, not on-wire transfer; overlapping counts may repeat across windows; no event means only HTTP bounds are known"})
	}
	return out
}

func windowStatistics(rows []requestRecord, w timeWindow) map[string]any {
	started := []requestRecord{}
	completed := map[string]map[string]any{}
	overlaps := map[string]int{}
	seconds := float64(w.end-w.start) / 1e9
	for _, r := range rows {
		if r.Start >= w.start && r.Start < w.end {
			started = append(started, r)
		}
		if r.Code == "CLIENT_SATURATED" {
			continue
		}
		if r.Start < w.end && r.End > w.start && (r.Start < w.start || r.End > w.end) {
			overlaps[r.Op]++
		}
		if r.End > w.start && r.End <= w.end {
			m := completed[r.Op]
			if m == nil {
				m = map[string]any{"success": 0, "failed": 0, "bytes": int64(0)}
				completed[r.Op] = m
			}
			if r.Error == "" && r.Status >= 200 && r.Status < 300 {
				m["success"] = m["success"].(int) + 1
				m["bytes"] = m["bytes"].(int64) + r.Bytes
			} else {
				m["failed"] = m["failed"].(int) + 1
			}
		}
	}
	cohorts := summarize(started)
	for _, v := range cohorts {
		m := v.(map[string]any)
		// 分组首尾跨度不等于 GC 阶段长度；不在到达组中重复输出歧义吞吐。
		delete(m, "opsPerSecond")
		delete(m, "MiBPerSecond")
		delete(m, "seconds")
	}
	for _, m := range completed {
		if seconds > 0 {
			m["opsPerSecond"] = float64(m["success"].(int)) / seconds
			m["MiBPerSecond"] = float64(m["bytes"].(int64)) / (1 << 20) / seconds
		}
	}
	return map[string]any{"startNS": w.start, "endNS": w.end, "seconds": seconds, "startedCohorts": cohorts, "completed": completed, "boundaryCrossingRequests": overlaps}
}
