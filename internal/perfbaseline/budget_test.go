package perfbaseline

import (
	"path/filepath"
	"testing"
	"time"
)

func TestCarryBudgetPreservesCumulativeCosts(t *testing.T) {
	dir := t.TempDir()
	start := time.Now().UTC()
	m := map[string]any{"status": "partial-failed", "startedUTC": start, "finishedUTC": start.Add(10 * time.Minute), "reservedReadBytes": 22 * GiB, "reservedWriteBytes": 4 * GiB, "carriedBudget": budgetCarry{ElapsedNS: 5 * time.Minute, ReservedReadBytes: 2 * GiB}}
	if e := writeJSON(filepath.Join(dir, "manifest.json"), m); e != nil {
		t.Fatal(e)
	}
	b, e := carryBudget(dir)
	if e != nil || b.ElapsedNS != 15*time.Minute || b.ReservedReadBytes != 22*GiB || b.ReservedWriteBytes != 4*GiB || len(b.ManifestSHA256) != 64 {
		t.Fatalf("budget=%+v error=%v", b, e)
	}
	for _, change := range []map[string]any{{"status": "preflight"}, {"finishedUTC": time.Time{}}, {"reservedReadBytes": budgetReadBytes}, {"reservedWriteBytes": budgetWriteBytes}, {"reservedWriteBytes": -1}, {"carriedBudget": budgetCarry{ElapsedNS: budgetDuration}}, {"carriedBudget": budgetCarry{ElapsedNS: -time.Second}}} {
		bad := map[string]any{}
		for k, v := range m {
			bad[k] = v
		}
		for k, v := range change {
			bad[k] = v
		}
		if e := writeJSON(filepath.Join(dir, "manifest.json"), bad); e != nil {
			t.Fatal(e)
		}
		if _, e := carryBudget(dir); e == nil {
			t.Fatalf("invalid budget accepted: %v", change)
		}
	}
}

func TestCarryBudgetAfterApprovedExtensionPreservesOldLimitCosts(t *testing.T) {
	dir := t.TempDir()
	start := time.Now().UTC()
	m := map[string]any{"status": "partial", "startedUTC": start, "finishedUTC": start.Add(5*time.Hour + 15*time.Minute), "reservedReadBytes": 513 * GiB, "reservedWriteBytes": 200 * GiB, "carriedBudget": budgetCarry{ElapsedNS: 5 * time.Hour, ReservedReadBytes: 256 * GiB, ReservedWriteBytes: 100 * GiB}}
	if e := writeJSON(filepath.Join(dir, "manifest.json"), m); e != nil {
		t.Fatal(e)
	}
	b, e := carryBudget(dir)
	if e != nil || b.ElapsedNS != 10*time.Hour+15*time.Minute || b.ReservedReadBytes != 513*GiB || b.ReservedWriteBytes != 200*GiB {
		t.Fatalf("approved extension lost carried costs: budget=%+v error=%v", b, e)
	}
}

func TestDownloadPreparationBoundedBatches(t *testing.T) {
	for _, tc := range []struct {
		n       int
		size    int64
		batches int
	}{{1024, 4096, 32}, {256, 1 << 20, 8}, {32, 64 << 20, 8}, {1, GiB, 1}} {
		a := make([]object, tc.n)
		for i := range a {
			a[i].Size = tc.size
		}
		batches := 0
		for start := 0; start < len(a); {
			end := downloadBatchEnd(a, start)
			if end <= start || end > len(a) || end-start > 32 || (end-start > 1 && int64(end-start)*tc.size > 256<<20) {
				t.Fatalf("unbounded batch: start=%d end=%d size=%d", start, end, tc.size)
			}
			start = end
			batches++
		}
		if batches != tc.batches {
			t.Fatalf("%+v: batches=%d", tc, batches)
		}
	}
}
