package perfbaseline

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

func parallel(ctx context.Context, n, count int, fn func(int) error) error {
	var next atomic.Int64
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				i := int(next.Add(1)) - 1
				if i >= count {
					return
				}
				if e := fn(i); e != nil {
					if e == errWindowDone {
						return
					}
					mu.Lock()
					if len(errs) < 20 {
						errs = append(errs, e)
					}
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return errors.Join(append(errs, ctx.Err())...)
}
func objectsFor(prefix string, size int64, n int, duplicate bool) []object {
	a := make([]object, n)
	for i := range a {
		seed := prefix + "-" + strconv.Itoa(i)
		if duplicate {
			seed = prefix + "-duplicate"
		}
		a[i] = makeObject(fmt.Sprintf("%s-%05d", prefix, i), size, seed)
	}
	return a
}
func (f *fixture) uploadScenario(ctx context.Context, s scenario, result map[string]any) error {
	generated := mono()
	a := objectsFor(s.Name, s.Size, s.Count, s.Duplicate)
	result["payloadPreparationSeconds"] = float64(mono()-generated) / 1e9
	c := f.clients[1]
	d := 5 * time.Minute
	if s.Family == "B" {
		d = time.Minute
	}
	submit, cancel := context.WithTimeout(ctx, d)
	start := mono()
	// 非 202 请求已经逐次记录；只有被接受对象进入落地完整性校验。
	e := parallel(submit, s.Concurrency, len(a), func(i int) error { return c.upload(submit, &a[i], "measure", 0) })
	cancel()
	result["submissionError"] = errText(e)
	if e = f.resolve(ctx, a, c); e != nil {
		return e
	}
	seconds := float64(mono()-start) / 1e9
	result["batchCompleteSeconds"] = seconds
	var accepted int64
	for _, o := range a {
		if o.Accepted {
			accepted += o.Size
		}
	}
	result["batchMiBPerSecond"] = float64(accepted) / (1 << 20) / seconds
	if e = f.verify(ctx, a, c); e != nil {
		return e
	}
	return writeJSON(f.dir+"/objects.json", a)
}
func errText(e error) string {
	if e == nil {
		return ""
	}
	return e.Error()
}
func (f *fixture) prepare(ctx context.Context, a []object, c *client) error {
	// 准备阶段串行提交并排空，防止准备背压改变计时数据集。
	for i := range a {
		if e := c.upload(ctx, &a[i], "prepare", 0); e != nil {
			return e
		}
		if e := f.drain(ctx); e != nil {
			return e
		}
	}
	return f.resolve(ctx, a, c)
}

// downloadBatchEnd 限制准备队列规模；单个跨 zone 对象单独提交，由缓存总预算约束。
func downloadBatchEnd(a []object, start int) int {
	end := start
	var bytes int64
	for end < len(a) && end-start < 32 {
		if end > start && bytes+a[end].Size > 256<<20 {
			break
		}
		bytes += a[end].Size
		end++
	}
	return end
}

func (f *fixture) prepareDownloads(ctx context.Context, a []object, c *client) error {
	// 仅改变下载预置阶段，避免每个小对象都等待一次空队列轮询；GC 源布局继续逐个排空。
	for start := 0; start < len(a); {
		end := downloadBatchEnd(a, start)
		for i := start; i < end; i++ {
			if e := c.upload(ctx, &a[i], "prepare", 0); e != nil {
				return e
			}
		}
		if e := f.drain(ctx); e != nil {
			return e
		}
		start = end
	}
	return f.resolve(ctx, a, c)
}
func (f *fixture) downloadScenario(ctx context.Context, s scenario, result map[string]any) error {
	a := objectsFor(s.Name, s.Size, s.Count, false)
	c := f.clients[1]
	result["preparation"] = "sequential HTTP submission in batches of at most 32 objects / 256 MiB; a single larger object is submitted alone; drain after each batch"
	if e := f.prepareDownloads(ctx, a, c); e != nil {
		return e
	}
	if e := f.verify(ctx, a, c); e != nil {
		return e
	}
	if s.Family == "cross" {
		if e := c.download(ctx, a[0], "measure", 0, 0, 0); e != nil {
			return e
		}
		for _, boundary := range []int64{256 << 20, 512 << 20, 768 << 20} {
			if e := c.download(ctx, a[0], "measure-boundary", boundary-(512<<10), 1<<20, 0); e != nil {
				return e
			}
		}
		return writeJSON(f.dir+"/objects.json", a)
	}
	if e := f.downloadWindow(ctx, c, a, s.Concurrency, 30*time.Second, GiB, "warmup", result); e != nil {
		return e
	}
	if e := f.downloadWindow(ctx, c, a, s.Concurrency, 120*time.Second, 8*GiB, "measure", result); e != nil {
		return e
	}
	return writeJSON(f.dir+"/objects.json", a)
}
func (f *fixture) downloadWindow(ctx context.Context, c *client, a []object, concurrency int, d time.Duration, limit int64, phase string, result map[string]any) error {
	start := time.Now()
	window, cancel := context.WithCancel(ctx)
	defer cancel()
	var next, bytes atomic.Int64
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failures []error
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if window.Err() != nil || time.Since(start) >= d {
					return
				}
				i := int(next.Add(1)) - 1
				o := a[i%len(a)]
				offset, length := int64(0), o.Size
				requestLength := int64(0)
				if o.Size >= 1<<20 && i%5 == 4 {
					length = 1 << 20
					offset = (o.Size - length) / 2
					requestLength = length
				}
				if bytes.Add(length) > limit {
					return
				}
				if e := c.download(window, o, phase, offset, requestLength, 0); e != nil {
					mu.Lock()
					failures = append(failures, e)
					mu.Unlock()
					cancel()
					return
				}
			}
		}()
	}
	wg.Wait()
	result[phase+"Window"] = map[string]any{"seconds": time.Since(start).Seconds(), "reservedBytes": bytes.Load(), "byteBounded": bytes.Load() >= limit, "configuredSeconds": d.Seconds(), "configuredBytes": limit}
	return errors.Join(append(failures, ctx.Err())...)
}
func (f *fixture) smoke(ctx context.Context, result map[string]any) error {
	a := objectsFor("smoke", 4096, 8, false)
	if e := parallel(ctx, 2, len(a), func(i int) error { return f.clients[1].upload(ctx, &a[i], "smoke", 0) }); e != nil {
		return e
	}
	if e := f.verify(ctx, a, f.clients[1]); e != nil {
		return e
	}
	if e := f.clients[1].download(ctx, a[0], "smoke-range", 31, 1024, 0); e != nil {
		return e
	}
	if e := f.clients[1].metadata(ctx, "/api/v1/files/search?q=smoke&pageSize=200", "search", "smoke", 0); e != nil {
		return e
	}
	if e := f.gc(ctx, "deep", "smoke"); e != nil {
		return e
	}
	if e := f.verify(ctx, a, f.clients[1]); e != nil {
		return e
	}
	d, e := f.seed(ctx, 32, "deep8", a[0])
	if e != nil {
		return e
	}
	if e = f.verifyDataset(ctx, d); e != nil {
		return e
	}
	if e = f.downloadWindow(ctx, f.clients[1], a, 2, 100*time.Millisecond, 1<<20, "smoke-download", result); e != nil {
		return e
	}
	if e = sqliteScenario(ctx, f.dir, f.r, true); e != nil {
		return e
	}
	result["notPerformanceBaseline"] = true
	return writeJSON(f.dir+"/objects.json", a)
}
