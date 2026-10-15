package perfbaseline

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

type swapInterval struct {
	StartNS      int64 `json:"startNS"`
	EndNS        int64 `json:"endNS"`
	SwapInPages  int64 `json:"swapInPages"`
	SwapOutPages int64 `json:"swapOutPages"`
}

type swapSample struct {
	NS     int64            `json:"ns"`
	VMStat map[string]int64 `json:"vmstat"`
}

// swapReport 按相邻主机采样区间保守标记重叠请求；它不能把主机换页归因于被测进程。
func swapReport(dir string, source requestSource) (map[string]any, error) {
	var first, previous int64
	var prevIn, prevOut int64
	var intervals []swapInterval
	samples := 0
	consume := func(s swapSample) error {
		in, okIn := s.VMStat["pswpin"]
		out, okOut := s.VMStat["pswpout"]
		if !okIn || !okOut || s.NS <= previous || in < prevIn || out < prevOut {
			return fmt.Errorf("invalid or decreasing swap sample")
		}
		if samples == 0 {
			first = s.NS
		} else if in != prevIn || out != prevOut {
			intervals = append(intervals, swapInterval{previous, s.NS, in - prevIn, out - prevOut})
		}
		previous, prevIn, prevOut = s.NS, in, out
		samples++
		return nil
	}
	err := jsonLines(filepath.Join(dir, "host-samples.jsonl"), func(b []byte) error {
		var s swapSample
		if e := json.Unmarshal(b, &s); e != nil {
			return e
		}
		return consume(s)
	})
	if os.IsNotExist(err) {
		// L 场景的主机采样嵌在独立 SQLite 诊断中；锁注入无采样段仍标为覆盖不足。
		var values []struct {
			Host swapSample `json:"host"`
		}
		err = decodeJSON(filepath.Join(dir, "sqlite-samples.json"), &values)
		if err == nil {
			for _, v := range values {
				if v.Host.NS == 0 {
					continue
				}
				if err = consume(v.Host); err != nil {
					break
				}
			}
		}
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	f, err := os.Create(filepath.Join(dir, "requests-swap.jsonl"))
	if err != nil {
		return nil, err
	}
	w := bufio.NewWriterSize(f, 256<<10)
	groups := map[string]requestSummary{}
	counts := map[string]int{}
	line, labelBytes := 0, 0
	err = source(func(r requestRecord) error {
		line++
		covered := samples >= 2 && r.Start >= first && r.End <= previous
		in, out := false, false
		i := sort.Search(len(intervals), func(i int) bool { return intervals[i].EndNS > r.Start })
		for ; i < len(intervals) && intervals[i].StartNS < r.End; i++ {
			in = in || intervals[i].SwapInPages > 0
			out = out || intervals[i].SwapOutPages > 0
		}
		class := "no-swap-observed"
		if in {
			class = "swap-in-observed"
		}
		if out {
			class = "swap-out-observed"
		}
		if !covered {
			class = "sampling-incomplete"
		}
		v := struct {
			Line                  int    `json:"line"`
			SwapClass             string `json:"class"`
			SamplingCoversRequest bool   `json:"covered"`
			SwapInObserved        bool   `json:"in"`
			SwapOutObserved       bool   `json:"out"`
		}{line, class, covered, in, out}
		b, e := json.Marshal(v)
		if e != nil {
			return e
		}
		if labelBytes+len(b)+1 > 384<<20 {
			return fmt.Errorf("swap label evidence budget exceeded")
		}
		if _, e = w.Write(append(b, '\n')); e != nil {
			return e
		}
		labelBytes += len(b) + 1
		if groups[class] == nil {
			groups[class] = requestSummary{}
		}
		groups[class].add(r)
		counts[class]++
		return nil
	})
	if e := errors.Join(err, w.Flush(), f.Close()); e != nil {
		return nil, e
	}
	summaries := map[string]any{}
	for class, stats := range groups {
		summaries[class] = stats.result()
	}
	return map[string]any{"policy": swapPolicy, "labelFormat": "v2: line is the 1-based line number in requests.jsonl; class/covered/in/out label that complete source record", "sourceSHA256": shaFile(filepath.Join(dir, "requests.jsonl")), "samples": samples, "coverageStartNS": first, "coverageEndNS": previous, "intervals": intervals, "requestCounts": counts, "groups": summaries, "limitation": "shared-host swap counters; interval overlap is conservative and does not attribute swap to the server; no-swap-observed is not proof of an isolated host; subgroup throughput uses each subgroup's elapsed span, not active time"}, nil
}
