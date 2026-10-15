package perfbaseline

import "math"

// requestSource 逐条读取完整请求，不在测量进程中保留全部记录副本。
type requestSource func(func(requestRecord) error) error

func sliceRequests(rows []requestRecord) requestSource {
	return func(visit func(requestRecord) error) error {
		for _, r := range rows {
			if e := visit(r); e != nil {
				return e
			}
		}
		return nil
	}
}

// requestSummary 仅保留计数与精确分位数所需的数值，不保留请求字符串或对象副本。
type requestSummary map[string]*requestGroup

type requestGroup struct {
	latency, first, scheduled, successfulLatency, failedLatency []float64
	codes                                                       map[string]int
	success, failed, backpressure, censored, notIssued, n       int
	bytes, start, end                                           int64
}

func (s requestSummary) add(x requestRecord) {
	key := x.Phase + "/" + x.Op
	g := s[key]
	if g == nil {
		g = &requestGroup{codes: map[string]int{}}
		s[key] = g
	}
	g.n++
	if g.start == 0 || x.Start < g.start {
		g.start = x.Start
	}
	g.end = max(g.end, x.End)
	if x.Code == "CLIENT_SATURATED" {
		g.notIssued++
		g.scheduled = append(g.scheduled, float64(x.End-x.Scheduled)/1e6)
		return
	}
	if x.Censored {
		g.censored++
	}
	latency := float64(x.End-x.Start) / 1e6
	if x.Error != "" || x.Status < 200 || x.Status >= 300 {
		g.failed++
		g.failedLatency = append(g.failedLatency, latency)
	} else {
		g.success++
		g.successfulLatency = append(g.successfulLatency, latency)
		g.bytes += x.Bytes
	}
	if x.Code == "CACHE_BUSY" {
		g.backpressure++
	}
	if x.Code != "" {
		g.codes[x.Code]++
	}
	g.latency = append(g.latency, latency)
	if x.First > 0 {
		g.first = append(g.first, float64(x.First-x.Start)/1e6)
	}
	if x.Scheduled > 0 {
		g.scheduled = append(g.scheduled, float64(x.End-x.Scheduled)/1e6)
	}
}

func (s requestSummary) result() map[string]any {
	out := map[string]any{}
	for key, g := range s {
		seconds := math.Max(float64(g.end-g.start)/1e9, 1e-9)
		n := g.n - g.notIssued
		out[key] = map[string]any{"n": n, "notIssued": g.notIssued, "censored": g.censored, "successLatencyMS": quantiles(g.successfulLatency), "failedOrCensoredLatencyMS": quantiles(g.failedLatency), "success": g.success, "failed": g.failed, "backpressure": g.backpressure, "codes": g.codes, "latencyMS": quantiles(g.latency), "ttfbMS": quantiles(g.first), "scheduledMS": quantiles(g.scheduled), "seconds": seconds, "bytes": g.bytes, "opsPerSecond": float64(g.success) / seconds, "MiBPerSecond": float64(g.bytes) / (1 << 20) / seconds, "errorRate": float64(g.failed) / float64(max(1, n)), "backpressureRate": float64(g.backpressure) / float64(max(1, n))}
	}
	return out
}
