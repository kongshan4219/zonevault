package perfbaseline

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"time"
)

// arrival 在固定时间点投递；工作者忙时记录未发出事件，不积累无界 goroutine。
func arrival(ctx context.Context, d time.Duration, interval time.Duration, workers int, op, phase string, r *records, fn func(int, int64) error) error {
	jobs := make(chan struct {
		i int
		t int64
	})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if e := fn(j.i, j.t); e != nil {
					mu.Lock()
					if len(errs) < 20 {
						errs = append(errs, e)
					}
					mu.Unlock()
				}
			}
		}()
	}
	start := time.Now()
	base := mono()
	i := 0
	for offset := time.Duration(0); offset < d; offset += interval {
		wait := time.Until(start.Add(offset))
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				close(jobs)
				wg.Wait()
				return ctx.Err()
			case <-timer.C:
			}
		}
		if ctx.Err() != nil {
			break
		}
		scheduled := base + int64(offset)
		select {
		case jobs <- struct {
			i int
			t int64
		}{i, scheduled}:
		default:
			r.add(requestRecord{Op: op, Phase: phase, Start: mono(), Scheduled: scheduled, End: mono(), Code: "CLIENT_SATURATED", Error: "scheduled attempt not issued"})
		}
		i++
	}
	close(jobs)
	wg.Wait()
	return errors.Join(append(errs, ctx.Err())...)
}
func mixedSize(i int) int64 {
	if i%20 < 16 {
		return 4096
	}
	if i%20 < 19 {
		return 1 << 20
	}
	return 64 << 20
}
func (f *fixture) mixedPool(ctx context.Context) ([]object, error) {
	a := []object{makeObject("mixed-small", 4096, "mixed-small"), makeObject("mixed-medium", 1<<20, "mixed-medium"), makeObject("mixed-large", 64<<20, "mixed-large")}
	return a, f.prepare(ctx, a, f.clients[1])
}
func (f *fixture) pilot(ctx context.Context) (float64, error) {
	a := objectsFor("rate-pilot", 1<<20, 8, false)
	start := mono()
	if e := f.prepare(ctx, a, f.clients[1]); e != nil {
		return 0, e
	}
	seconds := float64(mono()-start) / 1e9
	// 取完整落地速率的一半，并用每周期 1 GiB 限制平均字节预算。
	rate := math.Min(float64(len(a))/seconds/2, float64(GiB)/(300*(.8*4096+.15*(1<<20)+.05*(64<<20))))
	if rate <= 0 {
		return 0, fmt.Errorf("invalid pilot rate")
	}
	if e := f.verify(ctx, a, f.clients[1]); e != nil {
		return 0, e
	}
	if f.opt.rate != nil {
		if *f.opt.rate == 0 {
			*f.opt.rate = rate
		}
		rate = *f.opt.rate
	}
	return rate, nil
}
func (f *fixture) mixedWindow(ctx context.Context, s scenario, pool []object, rate float64, phase string, duration time.Duration, trigger func() error) ([]object, error) {
	interval := time.Duration(float64(time.Second) / rate)
	count := int((duration + interval - 1) / interval)
	a := make([]object, count)
	for i := range a {
		a[i] = makeObject(fmt.Sprintf("mixed-%s-%05d", phase, i), mixedSize(i), fmt.Sprintf("mixed-%s-seed-%05d", phase, i))
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	var triggerError error
	run := func(fn func() error) {
		wg.Add(1)
		go func() { defer wg.Done(); e := fn(); mu.Lock(); errs = append(errs, e); mu.Unlock() }()
	}
	run(func() error {
		return arrival(ctx, duration, interval, s.Concurrency, "upload-scheduled", phase, f.r, func(i int, t int64) error {
			if i >= len(a) {
				return fmt.Errorf("arrival count overflow")
			}
			return f.clients[1].upload(ctx, &a[i], phase, t)
		})
	})
	run(func() error {
		return arrival(ctx, duration, 500*time.Millisecond, s.Concurrency, "download-scheduled", phase, f.r, func(i int, t int64) error {
			j := 0
			if i%20 >= 16 {
				j = 1
			}
			if i%20 == 19 {
				j = 2
			}
			return f.clients[1].download(ctx, pool[j], phase, 0, 0, t)
		})
	})
	run(func() error {
		return arrival(ctx, duration, 500*time.Millisecond, 1, "metadata-scheduled", phase, f.r, func(i int, t int64) error {
			p := "/api/v1/files?pageSize=200"
			op := "list"
			if i%2 == 1 {
				p = "/api/v1/files/search?q=mixed&pageSize=200"
				op = "search"
			}
			return f.clients[1].metadata(ctx, p, op, phase, t)
		})
	})
	if trigger != nil {
		run(func() error {
			timer := time.NewTimer(60 * time.Second)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				triggerError = trigger()
				return triggerError
			}
		})
	}
	wg.Wait()
	_ = writeJSON(filepath.Join(f.dir, "objects-"+phase+".json"), a)
	// 背压和未发出属于测量结果，内容完整性由接受对象逐一验证。
	if e := f.verify(ctx, a, f.clients[1]); e != nil {
		return a, e
	}
	return a, errors.Join(ctx.Err(), triggerError)
}
func (f *fixture) mixedScenario(ctx context.Context, s scenario, result map[string]any) error {
	pool, e := f.mixedPool(ctx)
	if e != nil {
		return e
	}
	if _, e = f.seed(ctx, s.Files, "tree4", pool[0]); e != nil {
		return e
	}
	rate, e := f.pilot(ctx)
	if e != nil {
		return e
	}
	result["uploadArrivalRate"] = rate
	if _, e = f.mixedWindow(ctx, s, pool, rate, "warmup", 30*time.Second, nil); e != nil {
		return e
	}
	if _, e = f.mixedWindow(ctx, s, pool, rate, "measure", 300*time.Second, nil); e != nil {
		return e
	}
	return f.verify(ctx, pool, f.clients[1])
}
