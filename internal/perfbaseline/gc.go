package perfbaseline

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

func (f *fixture) gc(ctx context.Context, kind, phase string) error {
	path := "/api/v1/admin/gc/run"
	var body io.Reader
	if kind == "deep" {
		path = "/api/v1/admin/gc/deep/run"
		body = bytes.NewBufferString(`{"threshold":50,"count":2}`)
		if f.writeBytes.Add(512<<20) > budgetWriteBytes {
			return fmt.Errorf("GC move budget exhausted")
		}
	}
	x := requestRecord{Op: "gc-" + kind, Phase: phase, Start: mono()}
	f.lastGCStart.Store(x.Start)
	f.gcUncertain.Store(true)
	c := f.clients[0]
	req, e := http.NewRequestWithContext(ctx, "POST", c.base+path, body)
	if e != nil {
		return e
	}
	req.Header.Set("Content-Type", "application/json")
	resp, e := c.http.Do(req)
	terminal := false
	log, le := os.OpenFile(filepath.Join(f.dir, "gc-progress.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if le != nil {
		return le
	}
	defer log.Close()
	if e == nil {
		x.First = mono()
		x.Status = resp.StatusCode
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		for scanner.Scan() {
			var v map[string]any
			if je := json.Unmarshal(scanner.Bytes(), &v); je != nil {
				e = je
				break
			}
			b, _ := json.Marshal(map[string]any{"ns": mono(), "phase": phase, "kind": kind, "event": v})
			if _, we := log.Write(append(b, '\n')); we != nil {
				e = we
				break
			}
			if v["type"] == "result" || v["type"] == nil {
				terminal = true
			}
			if v["type"] == "error" || v["failed"] == true {
				e = fmt.Errorf("GC failed: %v", v)
			}
		}
		resp.Body.Close()
		e = errors.Join(e, scanner.Err())
		if x.Status != 200 {
			e = fmt.Errorf("GC HTTP %d", x.Status)
		}
		if !terminal && e == nil {
			e = fmt.Errorf("GC stream has no terminal result")
		}
	}
	x.End = mono()
	x.Error = errText(e)
	f.r.add(x)
	// HTTP 超时或取消不代表后台停止；独立观察其终态后再允许清理。
	if e != nil {
		waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if we := f.waitGC(waitCtx); we != nil {
			return errors.Join(e, we)
		}
	}
	f.gcUncertain.Store(false)
	return e
}
func (f *fixture) waitGC(ctx context.Context) error {
	for {
		var s struct {
			GC bool  `json:"gcRunning"`
			NS int64 `json:"ns"`
		}
		e := decodeJSON(filepath.Join(f.root, "observations", "latest.json"), &s)
		if e == nil && mono()-s.NS < int64(3*time.Second) && s.NS > f.lastGCStart.Load() && !s.GC {
			f.gcUncertain.Store(false)
			return nil
		}
		if f.opt.plain {
			var v struct {
				GC bool `json:"gcInProgress"`
			}
			if e = f.clients[0].json(ctx, "GET", "/api/v1/admin/zones/usage", nil, 200, &v); e == nil && !v.GC {
				f.gcUncertain.Store(false)
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("GC terminal state unknown; retain instance: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
}
func (f *fixture) slowGC(ctx context.Context, o object) (err error) {
	c := f.clients[1]
	if c.readBytes != nil && c.readBytes.Add(o.Size) > budgetReadBytes {
		return c.budgetError("cumulative read budget exceeded")
	}
	// 慢读诊断同样预扣读预算；总耗时包含持有响应、读回和等待 GC 收尾，单列为诊断。
	x := requestRecord{Op: "slow-download", Phase: "diagnostic", Name: o.Name, Start: mono()}
	defer func() {
		x.End = mono()
		recordError(&x, err)
		f.r.add(x)
	}()
	req, _ := http.NewRequestWithContext(ctx, "GET", c.base+"/api/v1/files/"+o.ID+"/content", nil)
	resp, e := c.http.Do(req)
	if e != nil {
		return e
	}
	x.First = mono()
	x.Status = resp.StatusCode
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("slow reader HTTP %d", resp.StatusCode)
	}
	h := sha256.New()
	if x.Bytes, e = io.CopyN(h, resp.Body, 1); e != nil {
		return e
	}
	start := mono()
	done := make(chan error, 1)
	go func() { done <- f.gc(ctx, "deep", "measure") }()
	// 让观测刷新 gc_wait_reads；无钩子的正式构建不用于慢读诊断。
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		var s struct {
			GC bool `json:"gcRunning"`
		}
		_ = decodeJSON(filepath.Join(f.root, "observations", "latest.json"), &s)
		if s.GC {
			break
		}
		select {
		case e := <-done:
			return fmt.Errorf("GC finished before held reader released: %v", e)
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("GC waiting not observed")
		case <-time.After(100 * time.Millisecond):
		}
	}
	var reply struct{ Error struct{ Code string } }
	if e = f.clients[0].json(ctx, "POST", "/api/v1/admin/gc/run", nil, 409, &reply); e != nil {
		return e
	}
	if reply.Error.Code != "GC_ALREADY_RUNNING" {
		return fmt.Errorf("unexpected overlapping GC code")
	}
	remaining := 30*time.Second - time.Duration(mono()-start)
	if remaining > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(remaining):
		}
	}
	n, e := io.Copy(h, resp.Body)
	x.Bytes += n
	if e != nil {
		return e
	}
	if n+1 != o.Size || hex.EncodeToString(h.Sum(nil)) != o.SHA {
		return fmt.Errorf("slow reader integrity mismatch")
	}
	select {
	case e := <-done:
		return e
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (f *fixture) gcScenario(ctx context.Context, s scenario, result map[string]any) error {
	a := objectsFor("gc-source", 64<<20, 32, false)
	c := f.clients[1]
	if e := f.prepare(ctx, a, c); e != nil {
		return e
	}
	if e := f.verify(ctx, a, c); e != nil {
		return e
	}
	// 按正常写入的实际段核对 8 个完整源 zone，不能靠修改账本制造比例。
	db, e := f.readDB()
	if e != nil {
		return e
	}
	rows, e := db.QueryContext(ctx, "SELECT zone,sum(length),count(*) FROM zone_content_segments GROUP BY zone ORDER BY zone")
	if e != nil {
		db.Close()
		return e
	}
	layout := []map[string]int64{}
	for rows.Next() {
		var z, n, count int64
		if e = rows.Scan(&z, &n, &count); e != nil {
			break
		}
		layout = append(layout, map[string]int64{"zone": z, "bytes": n, "segments": count})
		if z != int64(len(layout)-1) || n != 256<<20 || count != 4 {
			e = fmt.Errorf("GC source layout does not match eight full zones")
			break
		}
	}
	rows.Close()
	db.Close()
	if e != nil {
		return e
	}
	if len(layout) != 8 {
		return fmt.Errorf("expected eight source zones")
	}
	_ = writeJSON(filepath.Join(f.dir, "gc-source-layout.json"), layout)
	// zone 2 的唯一存活对象同时保留跨账号引用；zone 3 的唯一引用只留在回收站。
	cross := a[8]
	cross.Name = "cross-account-live"
	cross.ID = ""
	cross.Accepted = false
	if e = f.prepare(ctx, []object{cross}, f.clients[2]); e != nil {
		return e
	}
	trashName := a[12].Name
	keep := []object{}
	var dead []string
	for i, o := range a {
		z := i / 4
		live := z / 2
		if i%4 >= live {
			dead = append(dead, o.ID)
		} else if i != 12 {
			keep = append(keep, o)
		}
	}
	if e = c.json(ctx, "POST", "/api/v1/files/batch/delete", map[string]any{"ids": dead}, 204, nil); e != nil {
		return e
	}
	if e = c.json(ctx, "POST", "/api/v1/files/trash/empty", nil, 204, nil); e != nil {
		return e
	}
	if e = c.json(ctx, "DELETE", "/api/v1/files/"+a[12].ID, nil, 204, nil); e != nil {
		return e
	}
	var trash struct{ Items []node }
	if e = c.json(ctx, "GET", "/api/v1/files/trash?pageSize=200", nil, 200, &trash); e != nil {
		return e
	}
	if len(trash.Items) != 1 || trash.Items[0].Name != trashName {
		return fmt.Errorf("GC trash reference missing")
	}
	var candidates map[string]any
	if e = f.clients[0].json(ctx, "GET", "/api/v1/admin/gc/deep/candidates?threshold=50", nil, 200, &candidates); e != nil {
		return e
	}
	result["candidatesBefore"] = candidates
	// 0% 两个及 25% 两个候选；50%/75% 不应进入阈值候选。
	if candidates["candidateZones"] != float64(4) {
		return fmt.Errorf("expected four threshold candidates, got %v", candidates)
	}
	pool, e := f.mixedPool(ctx)
	if e != nil {
		return e
	}
	rate, e := f.pilot(ctx)
	if e != nil {
		return e
	}
	result["uploadArrivalRate"] = rate
	var trigger func() error
	switch s.GC {
	case "shallow", "deep":
		trigger = func() error { return f.gc(ctx, s.GC, "measure") }
	case "slow":
		trigger = func() error { return f.slowGC(ctx, keep[len(keep)-1]) }
	}
	if _, e = f.mixedWindow(ctx, s, pool, rate, "measure", 300*time.Second, trigger); e != nil {
		return e
	}
	if e = c.json(ctx, "POST", "/api/v1/files/trash/restore", map[string]any{"ids": []string{trash.Items[0].ID}}, 200, nil); e != nil {
		return e
	}
	keep = append(keep, a[12])
	if e = f.verify(ctx, keep, c); e != nil {
		return e
	}
	crosses, e := f.clients[2].list(ctx, "")
	if e != nil {
		return e
	}
	if len(crosses) != 1 {
		return fmt.Errorf("cross account live count")
	}
	cross.ID = crosses[0].ID
	if e = f.clients[2].download(ctx, cross, "integrity", 0, 0, 0); e != nil {
		return e
	}
	zs, e := zoneSizes(f.mount)
	if e != nil {
		return e
	}
	result["sourceZonesAfter"] = map[string]int64{}
	after := result["sourceZonesAfter"].(map[string]int64)
	for i := 0; i < 8; i++ {
		z := fmt.Sprint(i)
		after[z] = zs[z]
	}
	// 新写入可能复用已回收 zone；段和内容验证是最终一致性的判据，保留实际长度供解释。
	return writeJSON(filepath.Join(f.dir, "gc-live-objects.json"), keep)
}
