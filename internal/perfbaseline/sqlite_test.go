package perfbaseline

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestSQLiteDiagnosticResourceBudgetRequiresConsecutiveBadSamples(t *testing.T) {
	bad := 0
	for i := 0; i < 9; i++ {
		if e := diagnosticResourceError(256<<20, 64<<20, 0, &bad); e != nil {
			t.Fatal(e)
		}
	}
	if e := diagnosticResourceError(2*GiB, 64<<20, 0, &bad); e != nil || bad != 0 {
		t.Fatal("healthy sample did not reset sustained violation")
	}
	for i := 0; i < 10; i++ {
		e := diagnosticResourceError(2*GiB, GiB+1, 0, &bad)
		if (e != nil) != (i == 9) {
			t.Fatalf("sample=%d error=%v", i, e)
		}
	}
	bad = 0
	if diagnosticResourceError(2*GiB, 64<<20, GiB+1, &bad) == nil {
		t.Fatal("database limit ignored")
	}
}

func TestSQLiteDiagnosticKeepsSamplesAndCleansUpAfterGuardStop(t *testing.T) {
	dir := t.TempDir()
	r, e := newRecords(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer r.close()
	e = sqliteDiagnostic(context.Background(), dir, r, false, func() error { return errors.New("test host contention") })
	if e == nil || !strings.Contains(e.Error(), "test host contention") {
		t.Fatalf("guard cause lost: %v", e)
	}
	var samples []map[string]any
	if e = decodeJSON(filepath.Join(dir, "sqlite-samples.json"), &samples); e != nil || len(samples) == 0 || samples[0]["resourceStop"] != "test host contention" {
		t.Fatalf("failure samples lost: %v %v", samples, e)
	}
	assertDiagnosticClean(t, dir)
}

func TestSQLiteDiagnosticSmokeUsesRealMigrationsAndTerminatesSampler(t *testing.T) {
	dir := t.TempDir()
	r, e := newRecords(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer r.close()
	if e = sqliteDiagnostic(context.Background(), dir, r, true, func() error { return nil }); e != nil {
		t.Fatal(e)
	}
	var integrity struct{ IntegrityCheck string }
	if e = decodeJSON(filepath.Join(dir, "integrity.json"), &integrity); e != nil || integrity.IntegrityCheck != "ok" {
		t.Fatalf("integrity: %+v %v", integrity, e)
	}
	seen := map[string]bool{}
	for _, row := range recorded(t, r) {
		seen[row.Phase] = true
	}
	if !seen["natural-c16-readertrue"] || !seen["injected-10ms"] {
		t.Fatal("diagnostic did not reach final natural and injected phases", seen)
	}
	assertDiagnosticClean(t, dir)
}

func assertDiagnosticClean(t *testing.T, dir string) {
	t.Helper()
	var cleanup struct {
		Status         string
		FixtureRemoved bool
	}
	if e := decodeJSON(filepath.Join(dir, "cleanup.json"), &cleanup); e != nil || cleanup.Status != "clean" || !cleanup.FixtureRemoved {
		t.Fatalf("diagnostic cleanup: %+v %v", cleanup, e)
	}
}
