package perfbaseline

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResumePreservesEvidenceAndRejectsMismatch(t *testing.T) {
	for _, change := range []string{"none", "binary", "matrix", "unclean", "tampered", "failed"} {
		t.Run(change, func(t *testing.T) {
			source, destination := t.TempDir(), t.TempDir()
			binary := filepath.Join(t.TempDir(), "server")
			if e := os.WriteFile(binary, []byte("same binary"), 0600); e != nil {
				t.Fatal(e)
			}
			o := options{binary: binary, ordinaryBinary: binary, mode: "synthetic", profile: "standard", repeat: 3}
			s := scenario{Name: "X-4-4", Environment: "synthetic", Family: "X", Zones: 51632}
			key := caseKey(s, 1)
			if e := os.Mkdir(filepath.Join(source, key), 0700); e != nil {
				t.Fatal(e)
			}
			result := map[string]any{"scenario": s, "repetition": 1, "status": "completed", "uploadArrivalRate": 1.25}
			cleanup := map[string]any{"status": "clean"}
			if change == "failed" {
				result["status"] = "failed"
			}
			if change == "unclean" {
				cleanup["status"] = "retained"
			}
			m := map[string]any{"mode": o.mode, "profile": o.profile, "repetitions": 3, "commit": "source-commit", "cases": []scenario{s}, "results": []any{result}, "binarySHA256": shaFile(binary), "ordinaryBinarySHA256": shaFile(binary)}
			for name, value := range map[string]any{"manifest.json": m, key + "/summary.json": result, key + "/cleanup.json": cleanup} {
				if e := writeJSON(filepath.Join(source, name), value); e != nil {
					t.Fatal(e)
				}
			}
			if e := checksums(source); e != nil {
				t.Fatal(e)
			}
			original := shaFile(filepath.Join(source, key, "summary.json"))
			cases := []scenario{s}
			switch change {
			case "binary":
				_ = os.WriteFile(binary, []byte("different binary"), 0600)
			case "matrix":
				cases[0].Zones = 64
			case "tampered":
				result["extra"] = "changed"
				_ = writeJSON(filepath.Join(source, key, "summary.json"), result)
			}
			rates := map[string]*float64{}
			got, e := resumeCases(source, destination, o, cases, rates)
			if change != "none" && change != "failed" {
				if e == nil {
					t.Fatal("unsafe reuse accepted")
				}
				return
			}
			if e != nil || rates["synthetic-51632"] == nil || *rates["synthetic-51632"] != 1.25 {
				t.Fatalf("resume=%v rates=%v error=%v", got, rates, e)
			}
			if change == "failed" {
				if len(got) != 0 {
					t.Fatal("failed case reused")
				}
				return
			}
			if got[key]["reusedEvidence"] != true || shaFile(filepath.Join(destination, key, "summary.json")) != original {
				t.Fatal("copied evidence lost provenance or changed")
			}
			_ = os.WriteFile(filepath.Join(destination, key, "summary.json"), []byte("new derived output"), 0600)
			if shaFile(filepath.Join(source, key, "summary.json")) != original {
				t.Fatal("destination mutation changed source")
			}
		})
	}
}
