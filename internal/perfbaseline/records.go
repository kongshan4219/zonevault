package perfbaseline

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

type requestRecord struct {
	Op        string `json:"op"`
	Phase     string `json:"phase"`
	Name      string `json:"name,omitempty"`
	Start     int64  `json:"startNS"`
	Scheduled int64  `json:"scheduledNS,omitempty"`
	First     int64  `json:"firstNS,omitempty"`
	End       int64  `json:"endNS"`
	Status    int    `json:"status"`
	Code      string `json:"code,omitempty"`
	Bytes     int64  `json:"bytes"`
	Error     string `json:"error,omitempty"`
	Censored  bool   `json:"censored,omitempty"`
}

func recordError(x *requestRecord, e error) {
	if e == nil {
		return
	}
	x.Error = e.Error()
	var timeout net.Error
	x.Censored = errors.Is(e, context.Canceled) || errors.Is(e, context.DeadlineExceeded) || (errors.As(e, &timeout) && timeout.Timeout())
}

type records struct {
	mu    sync.Mutex
	f     *os.File
	w     *bufio.Writer
	all   []requestRecord
	err   error
	bytes int
}

func newRecords(dir string) (*records, error) {
	f, e := os.OpenFile(filepath.Join(dir, "requests.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return nil, e
	}
	return &records{f: f, w: bufio.NewWriterSize(f, 256<<10)}, nil
}
func (r *records) add(x requestRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return
	}
	b, e := json.Marshal(x)
	if e != nil {
		r.err = e
		return
	}
	if r.bytes+len(b) > 256<<20 {
		r.err = errors.New("request evidence budget exceeded")
		return
	}
	n, e := r.w.Write(append(b, '\n'))
	r.bytes += n
	r.err = e
	r.all = append(r.all, x)
}
func (r *records) close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return errors.Join(r.err, r.w.Flush(), r.f.Close())
}
func writeJSON(path string, v any) error {
	b, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}
	return os.WriteFile(path, append(b, '\n'), 0600)
}

// quantiles 使用 nearest-rank；样本不足的尾百分位不输出数值。
func quantiles(values []float64) map[string]any {
	sort.Float64s(values)
	m := map[string]any{"n": len(values)}
	if len(values) == 0 {
		return m
	}
	q := func(p float64) float64 { return values[int(math.Ceil(p*float64(len(values))))-1] }
	m["p50"] = q(.5)
	m["max"] = values[len(values)-1]
	if len(values) >= 100 {
		m["p95"] = q(.95)
	} else {
		m["p95"] = nil
	}
	if len(values) >= 1000 {
		m["p99"] = q(.99)
	} else {
		m["p99"] = nil
	}
	return m
}
func summarize(rows []requestRecord) map[string]any {
	groups := make(map[string][]requestRecord)
	for _, x := range rows {
		groups[x.Phase+"/"+x.Op] = append(groups[x.Phase+"/"+x.Op], x)
	}
	out := map[string]any{}
	for k, group := range groups {
		var latency, first, scheduled, successfulLatency, failedLatency []float64
		codes := map[string]int{}
		success, failed, backpressure, censored, notIssued := 0, 0, 0, 0, 0
		var bytes, start, end int64
		for _, x := range group {
			if start == 0 || x.Start < start {
				start = x.Start
			}
			if x.End > end {
				end = x.End
			}
			if x.Code == "CLIENT_SATURATED" {
				notIssued++
				scheduled = append(scheduled, float64(x.End-x.Scheduled)/1e6)
				continue
			}
			if x.Censored {
				censored++
			}
			if x.Error != "" || x.Status < 200 || x.Status >= 300 {
				failed++
				failedLatency = append(failedLatency, float64(x.End-x.Start)/1e6)
			} else {
				success++
				successfulLatency = append(successfulLatency, float64(x.End-x.Start)/1e6)
				bytes += x.Bytes
			}
			if x.Code == "CACHE_BUSY" {
				backpressure++
			}
			if x.Code != "" {
				codes[x.Code]++
			}
			latency = append(latency, float64(x.End-x.Start)/1e6)
			if x.First > 0 {
				first = append(first, float64(x.First-x.Start)/1e6)
			}
			if x.Scheduled > 0 {
				scheduled = append(scheduled, float64(x.End-x.Scheduled)/1e6)
			}
		}
		seconds := math.Max(float64(end-start)/1e9, 1e-9)
		out[k] = map[string]any{"n": len(group) - notIssued, "notIssued": notIssued, "censored": censored, "successLatencyMS": quantiles(successfulLatency), "failedOrCensoredLatencyMS": quantiles(failedLatency), "success": success, "failed": failed, "backpressure": backpressure, "codes": codes, "latencyMS": quantiles(latency), "ttfbMS": quantiles(first), "scheduledMS": quantiles(scheduled), "seconds": seconds, "bytes": bytes, "opsPerSecond": float64(success) / seconds, "MiBPerSecond": float64(bytes) / (1 << 20) / seconds, "errorRate": float64(failed) / float64(max(1, len(group)-notIssued)), "backpressureRate": float64(backpressure) / float64(max(1, len(group)-notIssued))}
	}
	return out
}
