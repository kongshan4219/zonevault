package perfbaseline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestSlowReaderRespectsReadBudgetAndRecordsFailure(t *testing.T) {
	var requests, reads atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer s.Close()
	r, e := newRecords(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer r.close()
	c := newClient(s.URL, r)
	c.readBytes = &reads
	f := &fixture{r: r, clients: []*client{nil, c}}
	o := object{ID: "test", Name: "slow", Size: 64 << 20}
	reads.Store(budgetReadBytes)
	if e = f.slowGC(context.Background(), o); e == nil || requests.Load() != 0 || len(recorded(t, r)) != 0 {
		t.Fatalf("exhausted budget issued network I/O: requests=%d error=%v", requests.Load(), e)
	}
	reads.Store(0)
	if e = f.slowGC(context.Background(), o); e == nil || requests.Load() != 1 || reads.Load() != o.Size || len(recorded(t, r)) != 1 {
		t.Fatalf("read accounting failed: requests=%d bytes=%d records=%d error=%v", requests.Load(), reads.Load(), len(recorded(t, r)), e)
	}
	x := recorded(t, r)[0]
	if x.Status != 503 || x.Op != "slow-download" || x.Phase != "diagnostic" || x.Error == "" || x.End < x.First || x.First < x.Start {
		t.Fatalf("failed read evidence lost: %+v", x)
	}
}

func TestPayloadRanges(t *testing.T) {
	all, e := io.ReadAll(payload("seed", 0, 8193))
	if e != nil {
		t.Fatal(e)
	}
	for _, r := range [][2]int64{{0, 16}, {1, 37}, {15, 200}, {16, 700}, {8000, 193}} {
		got, e := io.ReadAll(payload("seed", r[0], r[1]))
		if e != nil || !bytes.Equal(got, all[r[0]:r[0]+r[1]]) {
			t.Fatalf("range %v: %v", r, e)
		}
	}
	other, _ := io.ReadAll(payload("different", 0, 8193))
	if bytes.Equal(all, other) {
		t.Fatal("distinct seeds deduplicated")
	}
}
func TestQuantilesAndFailures(t *testing.T) {
	v := make([]float64, 1000)
	for i := range v {
		v[i] = float64(1000 - i)
	}
	q := quantiles(v)
	if q["p50"] != float64(500) || q["p95"] != float64(950) || q["p99"] != float64(990) {
		t.Fatal(q)
	}
	if quantiles([]float64{1})["p95"] != nil {
		t.Fatal("small sample tail")
	}
	s := summarize([]requestRecord{{Op: "put", Phase: "measure", Start: 1, End: 1000000001, Status: 202, Bytes: 1024}, {Op: "put", Phase: "measure", Start: 1, End: 500000001, Status: 503, Code: "CACHE_BUSY"}, {Op: "put", Phase: "measure", Start: 1, End: 700000001, Error: "deadline"}})
	g := s["measure/put"].(map[string]any)
	if g["success"] != 1 || g["failed"] != 2 || g["backpressure"] != 1 || g["bytes"] != int64(1024) {
		t.Fatal(g)
	}
	if _, e := json.Marshal(s); e != nil {
		t.Fatal(e)
	}
}
func TestClientRejectsCorruptAndTruncatedDownloads(t *testing.T) {
	o := makeObject("test", 4096, "seed")
	o.ID = "id"
	for _, mode := range []string{"ok", "range", "corrupt", "short", "bad-content-range"} {
		t.Run(mode, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(payload(o.Seed, 0, o.Size))
				if mode == "corrupt" {
					b[5] ^= 1
				}
				if mode == "short" {
					b = b[:100]
				}
				if mode == "range" || mode == "bad-content-range" {
					w.Header().Set("Content-Range", fmt.Sprintf("bytes 7-17/%d", o.Size))
					if mode == "bad-content-range" {
						w.Header().Set("Content-Range", "bytes 8-18/4096")
					}
					w.WriteHeader(206)
					b = b[7:18]
				}
				_, _ = w.Write(b)
			}))
			defer s.Close()
			r, e := newRecords(t.TempDir())
			if e != nil {
				t.Fatal(e)
			}
			defer r.close()
			c := newClient(s.URL, r)
			defer c.http.CloseIdleConnections()
			offset, length := int64(0), int64(0)
			if mode == "range" || mode == "bad-content-range" {
				offset, length = 7, 11
			}
			e = c.download(context.Background(), o, "test", offset, length, 0)
			wantError := mode != "ok" && mode != "range"
			if (e != nil) != wantError {
				t.Fatalf("error=%v", e)
			}
			if len(recorded(t, r)) != 1 {
				t.Fatal("missing attempted request")
			}
		})
	}
}
func TestClientCountsBackpressureWithoutRetry(t *testing.T) {
	var calls atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(503)
		_, _ = io.WriteString(w, `{"error":{"code":"CACHE_BUSY"}}`)
	}))
	defer s.Close()
	r, e := newRecords(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer r.close()
	c := newClient(s.URL, r)
	o := makeObject("test", 4096, "seed")
	if e = c.upload(context.Background(), &o, "test", 0); e == nil {
		t.Fatal("expected 503")
	}
	if calls.Load() != 1 || o.Accepted || recorded(t, r)[0].Code != "CACHE_BUSY" {
		t.Fatal("backpressure semantics")
	}
}
func TestParallelWindowStops(t *testing.T) {
	var n atomic.Int64
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if e := parallel(ctx, 4, 1<<30, func(int) error { n.Add(1); return errWindowDone }); e != nil {
		t.Fatal(e)
	}
	if n.Load() != 4 {
		t.Fatal(n.Load())
	}
}
func TestArrivalRecordsSaturation(t *testing.T) {
	r, e := newRecords(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer r.close()
	e = arrival(context.Background(), 40*time.Millisecond, time.Millisecond, 1, "scheduled", "test", r, func(int, int64) error { time.Sleep(10 * time.Millisecond); return nil })
	if e != nil {
		t.Fatal(e)
	}
	if len(recorded(t, r)) == 0 || recorded(t, r)[0].Code != "CLIENT_SATURATED" {
		t.Fatal("missed arrivals omitted")
	}
}
func TestAllocatedNestedFiles(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "nested")
	if e := os.Mkdir(p, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(p, "data"), make([]byte, 8192), 0600); e != nil {
		t.Fatal(e)
	}
	logical, physical, e := allocated(root)
	if e != nil || logical != 8192 || physical < 8192 {
		t.Fatalf("%d %d %v", logical, physical, e)
	}
}

func TestGCRejectsFailedNDJSONAfterHTTP200(t *testing.T) {
	for _, body := range []string{"{\"type\":\"progress\",\"done\":1}\n{\"type\":\"error\",\"code\":\"GC_FAILED\"}\n", "{\"type\":\"result\",\"failed\":true}\n", "{\"type\":\"progress\"}\n"} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" {
				_, _ = io.WriteString(w, `{"gcInProgress":false}`)
				return
			}
			_, _ = io.WriteString(w, body)
		}))
		dir := t.TempDir()
		r, e := newRecords(dir)
		if e != nil {
			t.Fatal(e)
		}
		f := &fixture{dir: dir, root: dir, r: r, opt: options{plain: true}, clients: []*client{newClient(s.URL, r)}}
		if e = f.gc(context.Background(), "shallow", "test"); e == nil {
			t.Fatal("failed/incomplete GC reported successful", body)
		}
		if f.gcUncertain.Load() {
			t.Fatal("completed server status not recognized")
		}
		r.close()
		s.Close()
	}
}

func TestReportAssociatesPublicationInsteadOfHTTP202(t *testing.T) {
	dir := t.TempDir()
	events := []event{{NS: 20, Kind: "task_enqueued", ID: "task", Path: "/file", Bytes: 4096}, {NS: 40, Kind: "task_consume", ID: "task", Path: "/file"}, {NS: 80, Kind: "content_committed", ID: "task", Path: "/file"}, {NS: 100, Kind: "file_published", ID: "task", Path: "/file"}, {NS: 110, Kind: "task_cleanup", ID: "task", Path: "/file"}}
	var b bytes.Buffer
	for _, x := range events {
		if e := json.NewEncoder(&b).Encode(x); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(filepath.Join(dir, "events-1.jsonl"), b.Bytes(), 0600); e != nil {
		t.Fatal(e)
	}
	r, e := stageReport(dir, []requestRecord{{Op: "upload-4096", Phase: "measure", Name: "file", Start: 10, End: 30, Status: 202}})
	if e != nil {
		t.Fatal(e)
	}
	term := r["taskTerminals"].(map[string]int)
	if term["published"] != 1 || term["unfinished"] != 0 {
		t.Fatal(term)
	}
	duration := r["taskDurationsMS"].(map[string]any)["measure/upload-4096/request→published"].(map[string]any)
	if duration["p50"] != float64(90)/1e6 {
		t.Fatal(duration)
	}
}

// recorded 只在小规模测试中读回已刷新的真实日志，不要求生产记录器保留内存副本。
func recorded(t *testing.T, r *records) []requestRecord {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.w.Flush(); e != nil {
		t.Fatal(e)
	}
	rows, e := loadRequests(filepath.Dir(r.f.Name()))
	if e != nil {
		t.Fatal(e)
	}
	return rows
}
