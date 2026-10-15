package perfbaseline

import (
	"fmt"
	"strconv"
	"strings"
)

type processSnapshot struct {
	ns, userTicks, systemTicks int64
	io                         map[string]any
}
type processInterval struct {
	first, last processSnapshot
	samples     int
}
type resourceCounters struct {
	firstNS, lastNS                 int64
	processes                       map[string]*processInterval
	firstDisk, lastDisk             map[string][]int64
	minimumMemory, minimumCacheFree float64
	memorySeen, cacheFreeSeen       bool
}

// observe 按进程身份累积计数，服务重启后不跨 PID/启动时间相减。
func (r *resourceCounters) observe(s map[string]any) {
	ns, _ := s["ns"].(float64)
	if r.firstNS == 0 {
		r.firstNS = int64(ns)
		r.processes = map[string]*processInterval{}
	}
	r.lastNS = int64(ns)
	if m, ok := s["memory"].(map[string]any); ok {
		if n, ok := m["MemAvailable"].(float64); ok {
			if !r.memorySeen || n < r.minimumMemory {
				r.minimumMemory = n
			}
			r.memorySeen = true
		}
	}
	if n, ok := s["cacheFreeBytes"].(float64); ok {
		if !r.cacheFreeSeen || n < r.minimumCacheFree {
			r.minimumCacheFree = n
		}
		r.cacheFreeSeen = true
	}
	for _, who := range []string{"server", "client", "diagnostic"} {
		p, ok := s[who].(map[string]any)
		if !ok {
			continue
		}
		stat, _ := p["stat"].(string)
		end := strings.LastIndex(stat, ")")
		if end < 0 {
			continue
		}
		fields := strings.Fields(stat[end+1:])
		if len(fields) < 20 {
			continue
		}
		user, ue := strconv.ParseInt(fields[11], 10, 64)
		system, se := strconv.ParseInt(fields[12], 10, 64)
		if ue != nil || se != nil {
			continue
		}
		key := fmt.Sprintf("%s/%v/%s", who, p["pid"], fields[19])
		io, _ := p["io"].(map[string]any)
		x := processSnapshot{int64(ns), user, system, io}
		if r.processes[key] == nil {
			r.processes[key] = &processInterval{first: x}
		}
		r.processes[key].last = x
		r.processes[key].samples++
	}
	if text, ok := s["diskstats"].(string); ok {
		disk := diskCounters(text)
		if r.firstDisk == nil {
			r.firstDisk = disk
		}
		r.lastDisk = disk
	}
}

func diskCounters(text string) map[string][]int64 {
	out := map[string][]int64{}
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 14 {
			continue
		}
		v := make([]int64, 11)
		valid := true
		for i := range v {
			var e error
			v[i], e = strconv.ParseInt(f[i+3], 10, 64)
			valid = valid && e == nil
		}
		if valid {
			out[strings.Join(f[:3], ":")] = v
		}
	}
	return out
}

func (r *resourceCounters) report() map[string]any {
	if r.firstNS == 0 {
		return map[string]any{"available": false, "reason": "no eligible host samples"}
	}
	processes, disks := map[string]any{}, map[string]any{}
	for key, p := range r.processes {
		x := map[string]any{"samples": p.samples, "sampleSpanSeconds": float64(p.last.ns-p.first.ns) / 1e9, "available": false}
		if p.samples >= 2 && p.last.ns > p.first.ns && p.last.userTicks >= p.first.userTicks && p.last.systemTicks >= p.first.systemTicks {
			x["available"] = true
			x["userCPUTicks"] = p.last.userTicks - p.first.userTicks
			x["systemCPUTicks"] = p.last.systemTicks - p.first.systemTicks
			io := map[string]float64{}
			for field, a := range p.first.io {
				av, aok := a.(float64)
				bv, bok := p.last.io[field].(float64)
				if aok && bok && bv >= av {
					io[field] = bv - av
				}
			}
			x["ioDelta"] = io
		}
		processes[key] = x
	}
	for key, a := range r.firstDisk {
		b, ok := r.lastDisk[key]
		if !ok || r.lastNS <= r.firstNS {
			continue
		}
		x := map[string]int64{}
		for name, index := range map[string]int{"readOps": 0, "readSectors": 2, "readMS": 3, "writeOps": 4, "writeSectors": 6, "writeMS": 7, "ioBusyMS": 9, "weightedIOMS": 10} {
			if b[index] >= a[index] {
				x[name] = b[index] - a[index]
			}
		}
		disks[key] = x
	}
	var memory, free any
	if r.memorySeen {
		memory = r.minimumMemory
	}
	if r.cacheFreeSeen {
		free = r.minimumCacheFree
	}
	return map[string]any{"available": true, "sampleSpanSeconds": float64(r.lastNS-r.firstNS) / 1e9, "processes": processes, "devices": disks, "minimumAvailableMemoryBytes": memory, "minimumCacheFreeBytes": free, "units": "CPU uses /proc clock ticks (divide by captured producer-host CLK_TCK); disk sectors are 512 bytes; device/partition layers must not be summed; device counters include host background I/O; insufficient samples mean unavailable"}
}

// observerDeltas 只对可累加计数相减；累计 MaxNS 不是区间最大值，不能相减或冒充区间分位数。
func observerDeltas(first, last map[string]map[string]any) map[string]any {
	object := func(m map[string]any, key string) map[string]any { v, _ := m[key].(map[string]any); return v }
	delta := func(a, b map[string]any, keys ...string) map[string]float64 {
		out := map[string]float64{}
		for _, key := range keys {
			av, aok := a[key].(float64)
			bv, bok := b[key].(float64)
			if bok && (aok || a == nil) && bv >= av {
				out[key] = bv - av
			}
		}
		return out
	}
	out := map[string]any{}
	for pid, b := range last {
		a := first[pid]
		pools, sql := map[string]any{}, map[string]any{}
		for _, kind := range []string{"read", "write"} {
			pools[kind] = delta(object(object(a, "pools"), kind), object(object(b, "pools"), kind), "WaitCount", "WaitDuration")
		}
		for method, raw := range object(object(b, "trace"), "sql") {
			end, ok := raw.(map[string]any)
			if ok {
				sql[method] = delta(object(object(object(a, "trace"), "sql"), method), end, "Count", "Errors", "Busy", "Canceled", "TotalNS")
			}
		}
		out[pid] = map[string]any{"poolWait": pools, "sql": sql, "goGC": delta(a, b, "numGC", "gcPauseNS"), "trace": delta(object(a, "trace"), object(b, "trace"), "dropped", "eventBytes"), "limitation": "sample interval counters; pool waiting is not SQLite engine locking; SQL Errors includes expected no-row errors"}
	}
	return out
}
