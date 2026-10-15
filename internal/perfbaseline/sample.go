package perfbaseline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func (f *fixture) sample(parent context.Context, cancelLoad context.CancelFunc) {
	ctx, stop := context.WithCancel(parent)
	f.stopSample = stop
	f.sampleDone = make(chan struct{})
	go func() {
		defer close(f.sampleDone)
		out, e := os.OpenFile(filepath.Join(f.dir, "host-samples.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		fail := func(e error) { s := e.Error(); f.fault.CompareAndSwap(nil, &s); cancelLoad() }
		if e != nil {
			fail(e)
			return
		}
		defer out.Close()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		bad := 0
		tick := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			tick++
			pid := int(f.pid.Load())
			s := host()
			s["client"] = process(os.Getpid())
			if pid > 0 {
				s["server"] = process(pid)
			}
			s["databaseFiles"] = fileSizes(f.root)
			if tick%10 == 0 {
				t := mono()
				l, p, e := allocated(f.cfg.UploadCache.Dir)
				s["cacheFiles"] = map[string]any{"logical": l, "allocated": p, "scanNS": mono() - t}
				if e != nil {
					fail(e)
					return
				}
				if l > 2*GiB+(64<<20) {
					fail(fmt.Errorf("cache file budget exceeded"))
					return
				}
				competitors, e := competingProcesses(pid)
				if e != nil || len(competitors) > 0 {
					fail(fmt.Errorf("measurement contention: %v %v", competitors, e))
					return
				}
			}
			rss := numbers(fmt.Sprintf("/proc/%d/status", pid))["VmRSS"] + numbers("/proc/self/status")["VmRSS"]
			if numbers("/proc/meminfo")["MemAvailable"] < 512<<20 || rss > GiB {
				bad++
			} else {
				bad = 0
			}
			if bad >= 10 {
				fail(fmt.Errorf("resource stop: memory <512MiB or combined RSS >1GiB for 10 seconds"))
				return
			}
			var obs map[string]any
			if e := decodeJSON(filepath.Join(f.root, "observations", "latest.json"), &obs); e == nil {
				s["observer"] = obs
				if tr, ok := obs["trace"].(map[string]any); ok {
					if tr["dropped"] != float64(0) || tr["writeError"] != "" {
						fail(fmt.Errorf("server trace lost evidence: %v", tr))
						return
					}
				}
			}
			if p := f.fault.Load(); p != nil {
				fail(fmt.Errorf("%s", *p))
				return
			}
			if msg := readText(filepath.Join(f.root, "observations", "observer-error.txt")); msg != "" {
				fail(fmt.Errorf("observer: %s", msg))
				return
			}
			var dbBytes int64
			for _, n := range fileSizes(f.root) {
				dbBytes += n
			}
			if dbBytes > GiB {
				fail(fmt.Errorf("database file budget exceeded"))
				return
			}
			r := f.r
			r.mu.Lock()
			re := r.err
			r.mu.Unlock()
			if re != nil {
				fail(re)
				return
			}
			if e = resourceCheck(0, pid); e != nil {
				fail(e)
				return
			}
			b, e := json.Marshal(s)
			if e != nil {
				fail(e)
				return
			}
			if _, e = out.Write(append(b, '\n')); e != nil {
				fail(e)
				return
			}
		}
	}()
}
