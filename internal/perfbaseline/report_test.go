package perfbaseline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOrdinaryBuildDoesNotReportUnobservedTasksAsUnfinished(t *testing.T) {
	r, e := stageReport(t.TempDir(), []requestRecord{{Op: "upload-4096", Name: "file", Status: 202}})
	if e != nil {
		t.Fatal(e)
	}
	terminal := r["taskTerminals"].(map[string]any)
	if terminal["accepted"] != 1 || terminal["unobserved"] != 1 || terminal["published"] != nil || terminal["failed"] != nil || terminal["unfinished"] != nil {
		t.Fatalf("unobserved event counters presented as known terminal state: %v", terminal)
	}
}

func TestContentCommitKindsSeparateMeasuredDedupFromPreparation(t *testing.T) {
	dir := t.TempDir()
	var data bytes.Buffer
	for i, name := range []string{"first", "repeat"} {
		detail := "written"
		if i == 1 {
			detail = "deduplicated"
		}
		for _, kind := range []string{"task_enqueued", "content_committed", "file_published"} {
			if e := json.NewEncoder(&data).Encode(event{NS: int64(i + 1), Kind: kind, ID: name, Path: "/" + name, Detail: detail}); e != nil {
				t.Fatal(e)
			}
		}
	}
	if e := os.WriteFile(filepath.Join(dir, "events-test.jsonl"), data.Bytes(), 0600); e != nil {
		t.Fatal(e)
	}
	r, e := stageReport(dir, []requestRecord{{Op: "upload-4096", Phase: "prepare", Name: "first", Status: 202}, {Op: "upload-4096", Phase: "measure", Name: "repeat", Status: 202}})
	if e != nil {
		t.Fatal(e)
	}
	commits := r["contentCommitKinds"].(map[string]map[string]int)
	if commits["prepare/upload-4096"]["written"] != 1 || commits["measure/upload-4096"]["deduplicated"] != 1 || commits["measure/upload-4096"]["written"] != 0 {
		t.Fatal(commits)
	}
}

func TestResourceEnvelopeCoversDrainAndSeparatesRestartedProcesses(t *testing.T) {
	dir := t.TempDir()
	stat := func(pid, start, user, system int) string {
		f := make([]string, 22)
		for i := range f {
			f[i] = "0"
		}
		f[0], f[1], f[2] = fmt.Sprint(pid), "(name with spaces)", "S"
		f[13], f[14], f[21] = fmt.Sprint(user), fmt.Sprint(system), fmt.Sprint(start)
		return strings.Join(f, " ")
	}
	var data bytes.Buffer
	for i := 0; i < 3; i++ {
		pid, start, user := 1, 10, 100
		if i > 0 {
			pid, start, user = 2, 20, i*20
		}
		s := map[string]any{"ns": int64(i+1) * 1e9, "server": map[string]any{"pid": pid, "stat": stat(pid, start, user, 0), "status": map[string]any{"VmRSS": 100}, "io": map[string]any{"read_bytes": i * 10}}, "client": map[string]any{"pid": 3, "stat": stat(3, 1, i*5, 0), "status": map[string]any{"VmRSS": 50}}, "observer": map[string]any{"pid": pid, "queueCount": []int{0, 10, 0}[i], "cacheUsed": []int{0, 4096, 0}[i]}, "memory": map[string]any{"MemAvailable": []int{1000, 0, 5000}[i]}, "cacheFreeBytes": 8000, "diskstats": fmt.Sprintf("8 0 sda %d 0 %d 0 0 0 0 0 0 0 0", i, i*20)}
		if e := json.NewEncoder(&data).Encode(s); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(filepath.Join(dir, "host-samples.jsonl"), data.Bytes(), 0600); e != nil {
		t.Fatal(e)
	}
	short, e := resourceReport(dir, []requestRecord{{Phase: "measure", Start: 1100000000, End: 1200000000}})
	if e != nil || short["samples"] != 0 || short["counterDeltas"].(map[string]any)["available"] != false {
		t.Fatalf("unsampled HTTP window: %v %v", short, e)
	}
	whole, e := resourceEnvelope(dir)
	if e != nil {
		t.Fatal(e)
	}
	peaks := whole["peaks"].(map[string]float64)
	deltas := whole["counterDeltas"].(map[string]any)
	p := deltas["processes"].(map[string]any)
	if peaks["queueCount"] != 10 || peaks["cacheUsed"] != 4096 || peaks["serverAndClientRSSBytes"] != 150 || deltas["minimumAvailableMemoryBytes"] != float64(0) {
		t.Fatalf("drain/zero sample lost: %v %v", peaks, deltas)
	}
	if p["server/1/10"].(map[string]any)["available"] != false || p["server/2/20"].(map[string]any)["userCPUTicks"] != int64(20) || p["client/3/1"].(map[string]any)["userCPUTicks"] != int64(10) {
		t.Fatalf("process identities mixed: %v", p)
	}
	if deltas["devices"].(map[string]any)["8:0:sda"].(map[string]int64)["readSectors"] != 40 {
		t.Fatal(deltas)
	}
}

func TestVariationExcludesIncompleteRunsAndPreservesRawEvidence(t *testing.T) {
	root := t.TempDir()
	original := map[string]string{}
	for i, seconds := range []int64{1, 3, 100} {
		dir := filepath.Join(root, fmt.Sprintf("synthetic-example-r%d", i+1))
		if e := os.Mkdir(dir, 0700); e != nil {
			t.Fatal(e)
		}
		r := requestRecord{Op: "get", Phase: "measure", Start: 1, End: 1 + seconds*1e9, Status: 200}
		// 原始记录每行一个对象。
		b, _ := json.Marshal(r)
		if e := os.WriteFile(filepath.Join(dir, "requests.jsonl"), append(b, '\n'), 0600); e != nil {
			t.Fatal(e)
		}
		status, cleanup := "completed", "clean"
		if i == 2 {
			status, cleanup = "failed", "retained"
		}
		for name, value := range map[string]any{"summary.json": map[string]any{"status": status, "batchCompleteSeconds": seconds}, "cleanup.json": map[string]any{"status": cleanup}} {
			if e := writeJSON(filepath.Join(dir, name), value); e != nil {
				t.Fatal(e)
			}
		}
		original[dir] = shaFile(filepath.Join(dir, "requests.jsonl"))
	}
	if e := reaggregate(root); e != nil {
		t.Fatal(e)
	}
	var variation, aggregation map[string]any
	if e := decodeJSON(filepath.Join(root, "variation.json"), &variation); e != nil {
		t.Fatal(e)
	}
	v := variation["synthetic-example/measure/get/opsPerSecond"].(map[string]any)
	if v["repetitions"] != float64(2) || math.Abs(v["median"].(float64)-2.0/3) > 1e-9 || v["sampleCV"] != nil {
		t.Fatal(v)
	}
	if batch := variation["synthetic-example/batch/completeSeconds"].(map[string]any); batch["median"] != float64(2) || batch["repetitions"] != float64(2) {
		t.Fatal(batch)
	}
	if e := decodeJSON(filepath.Join(root, "aggregation.json"), &aggregation); e != nil {
		t.Fatal(e)
	}
	if len(aggregation["excludedFromVariation"].(map[string]any)) != 1 {
		t.Fatal(aggregation)
	}
	for dir, hash := range original {
		if shaFile(filepath.Join(dir, "requests.jsonl")) != hash {
			t.Fatal("aggregation rewrote raw requests")
		}
	}
}

func TestGCWindowsKeepCrossBoundaryLatencyAndExcludeCleanup(t *testing.T) {
	rows := []requestRecord{
		{Op: "get", Phase: "measure", Start: 1e9, End: 2e9, Status: 200, Bytes: 1024},
		{Op: "get", Phase: "measure", Start: 4e9, End: 8e9, Status: 200, Bytes: 2048},
		{Op: "get", Phase: "measure", Start: 9e9, End: 10e9, Status: 200, Bytes: 4096},
		{Op: "gc-deep", Phase: "measure", Start: 3e9, End: 8e9, Status: 200},
		{Op: "gc-shallow", Phase: "cleanup", Start: 12e9, End: 13e9, Status: 200},
	}
	events := []map[string]any{{"kind": "deep", "startNS": int64(3e9), "gc_wait_writeNS": int64(6e9), "gc_executingNS": int64(7e9), "endNS": int64(8e9)}}
	r := gcWorkloadWindows(rows, events)
	if len(r) != 1 || r[0]["instrumented"] != true {
		t.Fatal(r)
	}
	w := r[0]["windows"].(map[string]any)
	wait := w["waitReads"].(map[string]any)
	cohort := wait["startedCohorts"].(map[string]any)["measure/get"].(map[string]any)
	if cohort["latencyMS"].(map[string]any)["p50"] != float64(4000) || cohort["opsPerSecond"] != nil || len(wait["completed"].(map[string]map[string]any)) != 0 {
		t.Fatalf("crossing request truncated or throughput misattributed: %v", wait)
	}
	execute := w["execute"].(map[string]any)
	if execute["completed"].(map[string]map[string]any)["get"]["bytes"] != int64(2048) || execute["boundaryCrossingRequests"].(map[string]int)["get"] != 1 {
		t.Fatal(execute)
	}
	plain := gcWorkloadWindows(rows, nil)[0]
	if plain["instrumented"] != false || plain["windows"].(map[string]any)["waitReads"] != nil {
		t.Fatalf("invented plain-build lock phases: %v", plain)
	}
}

func TestObserverDeltasDoNotSubtractCumulativeMaximaOrPoolLevels(t *testing.T) {
	first := map[string]map[string]any{"1": {"pools": map[string]any{"write": map[string]any{"WaitCount": float64(2), "WaitDuration": float64(10), "InUse": float64(1)}}, "trace": map[string]any{"sql": map[string]any{"exec": map[string]any{"Count": float64(10), "TotalNS": float64(100), "MaxNS": float64(50), "Busy": float64(0)}}}}}
	last := map[string]map[string]any{"1": {"pools": map[string]any{"write": map[string]any{"WaitCount": float64(5), "WaitDuration": float64(25), "InUse": float64(0)}}, "trace": map[string]any{"sql": map[string]any{"exec": map[string]any{"Count": float64(14), "TotalNS": float64(200), "MaxNS": float64(75), "Busy": float64(0)}, "commit": map[string]any{"Count": float64(3)}}}}}
	r := observerDeltas(first, last)["1"].(map[string]any)
	pool := r["poolWait"].(map[string]any)["write"].(map[string]float64)
	sql := r["sql"].(map[string]any)
	exec := sql["exec"].(map[string]float64)
	if pool["WaitCount"] != 3 || pool["WaitDuration"] != 15 || exec["Count"] != 4 || exec["TotalNS"] != 100 || sql["commit"].(map[string]float64)["Count"] != 3 {
		t.Fatal(r)
	}
	if _, ok := exec["MaxNS"]; ok {
		t.Fatal("cumulative maximum is not an interval difference")
	}
	if _, ok := pool["InUse"]; ok {
		t.Fatal("connection level is not a cumulative counter")
	}
}

func TestSQLiteResourcesKeepInjectionCoverageUnknown(t *testing.T) {
	dir := t.TempDir()
	rows := []map[string]any{
		{"phase": "natural-c1-readerfalse", "files": map[string]any{"metadata.db-wal": 42}, "host": map[string]any{"ns": 1e9}},
		{"phase": "natural-c1-readerfalse", "files": map[string]any{"metadata.db-wal": 84}, "host": map[string]any{"ns": 2e9}},
		{"phase": "injected-5500ms", "lockAcquiredNS": 3e9},
	}
	if e := writeJSON(filepath.Join(dir, "sqlite-samples.json"), rows); e != nil {
		t.Fatal(e)
	}
	r, e := resourceEnvelope(dir)
	if e != nil {
		t.Fatal(e)
	}
	byPhase := r["byPhase"].(map[string]any)
	if len(byPhase) != 1 || byPhase["natural-c1-readerfalse"].(map[string]any)["peaks"].(map[string]float64)["metadata.db-wal"] != 84 {
		t.Fatal(r)
	}
}
