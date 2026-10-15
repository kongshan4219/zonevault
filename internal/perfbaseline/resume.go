package perfbaseline

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

func caseKey(s scenario, rep int) string {
	return fmt.Sprintf("%s-%s-r%d", s.Environment, s.Name, rep)
}

// resumeCases 只复制同矩阵、同服务二进制且已清理成功的完整证据；失败项重新执行。
// 协调器可改变准备/清理方式，原场景版本保存在 provenance.json 中，不重写原始结果。
func resumeCases(source, destination string, o options, cases []scenario, rates map[string]*float64) (map[string]map[string]any, error) {
	var m struct {
		Mode, Profile, Commit, BinarySHA256, OrdinaryBinarySHA256 string
		Plain                                                     bool
		Repetitions                                               int
		Cases                                                     []scenario
		Results                                                   []map[string]any
	}
	if e := decodeJSON(filepath.Join(source, "manifest.json"), &m); e != nil {
		return nil, e
	}
	if m.Mode != o.mode || m.Profile != o.profile || m.Plain != o.plain || m.Repetitions != o.repeat || !reflect.DeepEqual(m.Cases, cases) || m.BinarySHA256 != shaFile(o.binary) || m.OrdinaryBinarySHA256 != shaFile(o.ordinaryBinary) {
		return nil, fmt.Errorf("resume requires identical matrix and server binaries")
	}
	checks, e := os.ReadFile(filepath.Join(source, "SHA256SUMS"))
	if e != nil {
		return nil, e
	}
	hashes := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(checks)), "\n") {
		if len(line) < 67 || line[64:66] != "  " {
			return nil, fmt.Errorf("invalid source checksum line")
		}
		hashes[line[66:]] = line[:64]
	}
	if hashes["manifest.json"] != shaFile(filepath.Join(source, "manifest.json")) {
		return nil, fmt.Errorf("resume manifest checksum mismatch")
	}
	allowed := map[scenario]bool{}
	for _, s := range cases {
		allowed[s] = true
	}
	completed := map[string]map[string]any{}
	for _, r := range m.Results {
		var s scenario
		b, e := json.Marshal(r["scenario"])
		if e != nil {
			return nil, e
		}
		if e = json.Unmarshal(b, &s); e != nil {
			return nil, e
		}
		rep, ok := r["repetition"].(float64)
		if !ok || rep != math.Trunc(rep) || rep < 1 || int(rep) > o.repeat || !allowed[s] {
			return nil, fmt.Errorf("invalid resumed scenario")
		}
		if rate, ok := r["uploadArrivalRate"].(float64); ok {
			key := fmt.Sprintf("%s-%d", s.Environment, s.Zones)
			if rate <= 0 || math.IsInf(rate, 0) || math.IsNaN(rate) || (rates[key] != nil && *rates[key] != rate) {
				return nil, fmt.Errorf("inconsistent resumed arrival rate")
			}
			rates[key] = &rate
		}
		if r["status"] != "completed" {
			continue
		}
		key := caseKey(s, int(rep))
		if completed[key] != nil {
			return nil, fmt.Errorf("duplicate resumed case: %s", key)
		}
		var cleanup, summary map[string]any
		if e = decodeJSON(filepath.Join(source, key, "cleanup.json"), &cleanup); e != nil {
			return nil, e
		}
		if e = decodeJSON(filepath.Join(source, key, "summary.json"), &summary); e != nil {
			return nil, e
		}
		if cleanup["status"] != "clean" || summary["status"] != "completed" {
			return nil, fmt.Errorf("completed case lacks successful summary/cleanup: %s", key)
		}
		// 不跟随软链接、不建立硬链接，后续汇总不能改写来源文件。
		e = filepath.WalkDir(filepath.Join(source, key), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(source, path)
			if err != nil {
				return err
			}
			target := filepath.Join(destination, rel)
			if entry.IsDir() {
				return os.Mkdir(target, 0700)
			}
			if !entry.Type().IsRegular() || hashes[rel] == "" || hashes[rel] != shaFile(path) {
				return fmt.Errorf("resume evidence type/checksum mismatch: %s", rel)
			}
			return copyFile(path, target)
		})
		if e != nil {
			return nil, e
		}
		p := filepath.Join(destination, key, "provenance.json")
		if _, e = os.Stat(p); os.IsNotExist(e) {
			if e = writeJSON(p, map[string]any{"sourceRun": source, "commit": m.Commit, "sourceManifestSHA256": hashes["manifest.json"], "binarySHA256": m.BinarySHA256, "ordinaryBinarySHA256": m.OrdinaryBinarySHA256}); e != nil {
				return nil, e
			}
		}
		r["reusedEvidence"] = true
		completed[key] = r
	}
	return completed, nil
}
