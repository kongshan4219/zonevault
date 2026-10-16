package perfbaseline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"zonevault/internal/instancelock"
)

type options struct {
	binary, mode, profile, filter, out string
	zones, repeat                      int
	trial                              int
	cache                              int64
	plain                              bool
	rate                               *float64
	ordinaryBinary                     string
}
type scenario struct {
	Name, Family, Layout             string
	Environment                      string
	Size                             int64
	Count, Concurrency, Files, Zones int
	GC                               string
	Duplicate                        bool
	Plain                            bool
}

func matrix(smoke bool) []scenario {
	if smoke {
		return []scenario{{Name: "smoke", Family: "smoke", Size: 4096, Count: 8, Concurrency: 2, Zones: 64}}
	}
	var out []scenario
	for _, n := range []int{1000, 10000, 100000} {
		out = append(out, scenario{Name: fmt.Sprintf("M-flat-%d", n), Family: "M", Layout: "flat", Files: n, Zones: 51632})
	}
	for _, d := range []string{"tree4", "deep8", "deep32"} {
		out = append(out, scenario{Name: "M-" + d + "-100000", Family: "M", Layout: d, Files: 100000, Zones: 51632})
	}
	for _, v := range []struct {
		size int64
		n    int
	}{{4096, 1024}, {1 << 20, 256}, {64 << 20, 32}} {
		for _, c := range []int{1, 4, 16} {
			for _, family := range []string{"W", "R"} {
				out = append(out, scenario{Name: fmt.Sprintf("%s-%d-c%d", family, v.size, c), Family: family, Size: v.size, Count: v.n, Concurrency: c, Zones: 51632})
			}
		}
	}
	out = append(out, scenario{Name: "R-cross-zone-1GiB", Family: "cross", Size: 1 << 30, Count: 1, Concurrency: 1, Zones: 51632})
	for _, c := range []int{1, 4} {
		out = append(out, scenario{Name: fmt.Sprintf("X-%d-%d", c, c), Family: "X", Concurrency: c, Files: 10000, Zones: 51632})
	}
	out = append(out, scenario{Name: "B-unique", Family: "B", Size: 64 << 20, Count: 64, Concurrency: 16, Zones: 51632}, scenario{Name: "B-duplicate", Family: "B", Size: 64 << 20, Count: 64, Concurrency: 16, Duplicate: true, Zones: 51632})
	for _, g := range []string{"none", "shallow", "deep", "slow"} {
		out = append(out, scenario{Name: "G-" + g, Family: "G", GC: g, Concurrency: 4, Zones: 51632})
	}
	out = append(out, scenario{Name: "L-sqlite", Family: "L"})
	out = append(out, scenario{Name: "W-4096-c4-z64", Family: "W", Size: 4096, Count: 1024, Concurrency: 4, Zones: 64}, scenario{Name: "X-4-4-z64", Family: "X", Concurrency: 4, Files: 10000, Zones: 64})
	return out
}

func shaFile(path string) string {
	f, e := os.Open(path)
	if e != nil {
		return "unavailable"
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "unavailable"
	}
	return hex.EncodeToString(h.Sum(nil))
}
func commandOutput(name string, args ...string) string {
	b, e := exec.Command(name, args...).Output()
	if e != nil {
		return e.Error()
	}
	return strings.TrimSpace(string(b))
}

// Run 是专项脚本入口；不读取生产配置，省略 -execute 时只输出矩阵。
func Run(args []string) error {
	var o options
	fs := flag.NewFlagSet("performance-baseline", flag.ContinueOnError)
	fs.StringVar(&o.binary, "binary", "build/zonevaultd-perf", "待测二进制")
	fs.StringVar(&o.ordinaryBinary, "ordinary-binary", "build/zonevaultd", "正式构建开销对照二进制，标准真机矩阵自动执行")
	fs.StringVar(&o.mode, "mode", "both", "both、synthetic 或 real；both 共用总预算")
	fs.StringVar(&o.profile, "profile", "standard", "standard 或 smoke（工具自检，不是性能结果）")
	fs.StringVar(&o.filter, "cases", ".*", "场景名正则")
	fs.IntVar(&o.repeat, "repetitions", 3, "标准矩阵重复次数；偏离 3 时标为部分结果")
	fs.StringVar(&o.out, "out", "", "全新证据目录，默认 build/performance-baseline/时间")
	fs.BoolVar(&o.plain, "plain", false, "正式构建开销对照，仅 real 的 W-1MiB-c1/c4、X-4-4、G-deep")
	execute := fs.Bool("execute", false, "通过资源与身份复核后执行")
	summaryRoot := fs.String("summarize", "", "从已有证据目录重算汇总，不启动服务")
	carryFrom := fs.String("carry-budget-from", "", "继承已结束运行的累计读写和时间预算，不复用数据或测试实例")
	resumeFrom := fs.String("resume-from", "", "继承累计预算及同矩阵、同服务构建的已完成且清理成功的场景证据")
	cleanupTime := fs.Duration("accounted-cleanup-time", 0, "额外恢复清理的实际耗时，计入累计十四小时预算")
	cleanupRetained := fs.String("cleanup-retained", "", "经标记与锁核对后清理本工具已停止的残留场景，须同时 -execute")
	if e := fs.Parse(args); e != nil {
		return e
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if *summaryRoot != "" {
		return reaggregate(*summaryRoot)
	}
	if *cleanupRetained != "" {
		if !*execute {
			return fmt.Errorf("retained cleanup requires -execute")
		}
		return recoverRetained(*cleanupRetained, o.binary, o.out)
	}
	if (o.mode != "synthetic" && o.mode != "real" && o.mode != "both") || (o.profile != "standard" && o.profile != "smoke") || o.repeat < 1 || o.repeat > 3 {
		return fmt.Errorf("invalid mode/profile/repetitions")
	}
	if o.profile == "smoke" {
		o.repeat = 1
	}
	if o.plain && o.mode != "real" {
		return fmt.Errorf("plain production build cannot inject synthetic scanner")
	}
	filter, e := regexp.Compile(o.filter)
	if e != nil {
		return e
	}
	var cases []scenario
	modes := []string{o.mode}
	if o.mode == "both" {
		modes = []string{"synthetic", "real"}
	}
	for _, mode := range modes {
		for _, s := range matrix(o.profile == "smoke") {
			if !filter.MatchString(s.Name) {
				continue
			}
			if mode == "real" && ((s.Zones == 64 && s.Family != "smoke") || s.Family == "M" || s.Family == "L") {
				continue
			}
			if o.plain && s.Name != "W-1048576-c1" && s.Name != "W-1048576-c4" && s.Name != "X-4-4" && s.Name != "G-deep" {
				continue
			}
			s.Environment = mode
			cases = append(cases, s)
			if mode == "real" && !o.plain && o.profile == "standard" && (s.Name == "W-1048576-c1" || s.Name == "W-1048576-c4" || s.Name == "X-4-4" || s.Name == "G-deep") {
				s.Plain = true
				s.Name += "-plain"
				cases = append(cases, s)
			}
		}
	}
	if len(cases) == 0 {
		return fmt.Errorf("no matching scenarios")
	}
	if !*execute {
		b, _ := json.MarshalIndent(cases, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	var carried budgetCarry
	if *resumeFrom != "" {
		if *carryFrom != "" {
			return fmt.Errorf("resume-from already carries budget; do not also set carry-budget-from")
		}
		*carryFrom = *resumeFrom
	}
	if *carryFrom != "" {
		carried, e = carryBudget(*carryFrom)
		if e != nil {
			return e
		}
	}
	if *cleanupTime < 0 || carried.ElapsedNS+*cleanupTime >= budgetDuration {
		return fmt.Errorf("invalid or exhausted cleanup time budget")
	}
	carried.ElapsedNS += *cleanupTime
	o.binary, e = filepath.Abs(o.binary)
	if e != nil {
		return e
	}
	if _, e = os.Stat(o.binary); e != nil {
		return e
	}
	o.ordinaryBinary, e = filepath.Abs(o.ordinaryBinary)
	if e != nil {
		return e
	}
	for _, s := range cases {
		if s.Plain {
			if _, e = os.Stat(o.ordinaryBinary); e != nil {
				return e
			}
			break
		}
	}
	if o.out == "" {
		o.out = filepath.Join("build", "performance-baseline", time.Now().UTC().Format("20060102T150405Z")+"-"+o.mode+"-"+o.profile)
	}
	o.out, e = filepath.Abs(o.out)
	if e != nil {
		return e
	}
	if e = os.Mkdir(o.out, 0700); os.IsNotExist(e) {
		if e = os.MkdirAll(filepath.Dir(o.out), 0700); e == nil {
			e = os.Mkdir(o.out, 0700)
		}
	}
	if e != nil {
		return e
	}
	manifest := map[string]any{"startedUTC": time.Now().UTC(), "status": "preflight", "mode": o.mode, "profile": o.profile, "plain": o.plain, "repetitions": o.repeat, "cases": cases, "commit": commandOutput("git", "rev-parse", "HEAD"), "gitStatus": commandOutput("git", "status", "--porcelain"), "binary": o.binary, "binarySHA256": shaFile(o.binary), "go": runtime.Version(), "goBuildInfo": commandOutput("go", "version", "-m", o.binary), "kernel": readText("/proc/version"), "cpuInfo": readText("/proc/cpuinfo"), "mounts": readText("/proc/mounts"), "clock": "CLOCK_MONOTONIC", "payload": "AES-256-CTR(key=SHA256(seed),initial counter=0)", "budgets": map[string]any{"timeHours": budgetDuration.Hours(), "incrementalCacheGiB": 8, "minimumFreeGiB": 8, "minimumAvailableMemoryGiB": 2, "writeGiB": budgetWriteBytes / GiB, "readGiB": budgetReadBytes / GiB, "serverAndClientRSSGiB": 1}, "samplingSeconds": 1, "cacheScanSeconds": 10}
	manifest["ordinaryBinary"] = o.ordinaryBinary
	manifest["requestEvidence"] = map[string]any{"format": "streamed complete JSONL; swap labels v2 reference source line numbers", "rawLimitMiB": 512, "swapLabelLimitMiB": 384, "auxiliaryReserveMiB": 128}
	manifest["swapPolicy"] = swapPolicy
	manifest["carriedBudget"] = carried
	manifest["carriedBudgetFrom"] = *carryFrom
	manifest["accountedCleanupTimeNS"] = *cleanupTime
	manifest["resumedFrom"] = *resumeFrom
	manifest["ordinaryBinarySHA256"] = shaFile(o.ordinaryBinary)
	if o.mode != "synthetic" {
		p, e := realDevice()
		if e != nil {
			manifest["devicePreflightError"] = e.Error()
		} else {
			manifest["devicePreflight"] = p
		}
	}
	sources := map[string]string{}
	_ = filepath.Walk("internal/perfbaseline", func(p string, i os.FileInfo, e error) error {
		if e == nil && !i.IsDir() {
			sources[p] = shaFile(p)
		}
		return nil
	})
	sources["scripts/performance-baseline.go"] = shaFile("scripts/performance-baseline.go")
	manifest["scriptSHA256"] = sources
	if e = writeJSON(filepath.Join(o.out, "manifest.json"), manifest); e != nil {
		return e
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	ctx, deadline := context.WithTimeout(ctx, budgetDuration-carried.ElapsedNS)
	defer deadline()
	var reads, writes atomic.Int64
	reads.Store(carried.ReservedReadBytes)
	writes.Store(carried.ReservedWriteBytes)
	rates := map[string]*float64{}
	results := []map[string]any{}
	var resumed map[string]map[string]any
	if *resumeFrom != "" {
		resumed, e = resumeCases(*resumeFrom, o.out, o, cases, rates)
		if e != nil {
			return e
		}
	}
	defer func() {
		manifest["finishedUTC"] = time.Now().UTC()
		manifest["reservedReadBytes"] = reads.Load()
		manifest["reservedWriteBytes"] = writes.Load()
		manifest["results"] = results
		manifest["calibrationRates"] = rates
		_ = writeJSON(filepath.Join(o.out, "manifest.json"), manifest)
		_ = reaggregate(o.out)
		_ = checksums(o.out)
	}()
	if e = preflight(ctx, o.out, o.profile == "smoke"); e != nil {
		manifest["status"] = "blocked"
		manifest["reason"] = e.Error()
		return e
	}
	lock, e := instancelock.Acquire("/srv/cache/zonevault-performance.lock")
	if e != nil {
		return e
	}
	defer lock.Release()
	for rep := 1; rep <= o.repeat; rep++ {
		ordered := append([]scenario(nil), cases...)
		if o.profile == "standard" {
			rand.New(rand.NewSource(int64(31+rep))).Shuffle(len(ordered), func(i, j int) { ordered[i], ordered[j] = ordered[j], ordered[i] })
		}
		_ = writeJSON(filepath.Join(o.out, fmt.Sprintf("order-r%d.json", rep)), ordered)
		for _, s := range ordered {
			if prior := resumed[caseKey(s, rep)]; prior != nil {
				results = append(results, prior)
				fmt.Printf("%s REUSE %s repetition %d (same server binaries, clean prior evidence)\n", time.Now().UTC().Format(time.RFC3339), s.Name, rep)
				continue
			}
			if e = ctx.Err(); e != nil {
				manifest["status"] = "partial"
				return e
			}
			if s.Environment == "real" {
				if _, e := realDevice(); e != nil {
					results = append(results, map[string]any{"scenario": s, "repetition": rep, "status": "blocked-device", "reason": e.Error()})
					continue
				}
			}
			dir := filepath.Join(o.out, fmt.Sprintf("%s-%s-r%d", s.Environment, s.Name, rep))
			if e = os.Mkdir(dir, 0700); e != nil {
				return e
			}
			fmt.Printf("%s START %s repetition %d\n", time.Now().UTC().Format(time.RFC3339), s.Name, rep)
			if e = resourceCheck(2*GiB, 0); e != nil && o.profile != "smoke" {
				manifest["status"] = "partial-resource-stop"
				manifest["reason"] = e.Error()
				return e
			}
			co := o
			co.trial = rep
			co.mode = s.Environment
			if s.Plain {
				co.binary = o.ordinaryBinary
				co.plain = true
			}
			rateKey := fmt.Sprintf("%s-%d", s.Environment, s.Zones)
			if rates[rateKey] == nil {
				rates[rateKey] = new(float64)
			}
			co.rate = rates[rateKey]
			co.cache = 2 * GiB
			if s.Family == "B" {
				co.cache = 128 << 20
			}
			co.zones = s.Zones
			if co.mode == "real" {
				co.zones = 51632
			}
			record, e := runCase(ctx, dir, co, s, rep, &reads, &writes)
			results = append(results, record)
			fmt.Printf("%s END %s repetition %d status=%v\n", time.Now().UTC().Format(time.RFC3339), s.Name, rep, record["status"])
			if e != nil {
				manifest["status"] = "partial-failed"
				manifest["reason"] = e.Error()
				return e
			}
		}
	}
	manifest["status"] = "completed"
	for _, r := range results {
		if r["status"] == "blocked-device" {
			manifest["status"] = "partial-device-blocked"
		}
	}
	if o.profile == "smoke" && manifest["status"] == "completed" {
		manifest["status"] = "tool-smoke-completed"
	}
	return nil
}

func runCase(ctx context.Context, dir string, o options, s scenario, rep int, reads, writes *atomic.Int64) (result map[string]any, err error) {
	result = map[string]any{"scenario": s, "repetition": rep, "startedUTC": time.Now().UTC(), "status": "started"}
	r, e := newRecords(dir)
	if e != nil {
		return result, e
	}
	defer func() {
		err = errors.Join(err, r.close())
		result["finishedUTC"] = time.Now().UTC()
		if err != nil {
			result["status"] = "failed"
			result["error"] = err.Error()
		} else {
			result["status"] = "completed"
		}
		requests, reportErr := reportCase(dir, fileRequests(dir))
		result["requests"] = requests
		err = errors.Join(err, reportErr)
		if err != nil {
			result["status"] = "failed"
			result["error"] = err.Error()
		}
		err = errors.Join(err, writeJSON(filepath.Join(dir, "summary.json"), result))
	}()
	if s.Family == "L" {
		err = sqliteScenario(ctx, dir, r, o.profile == "smoke")
		return
	}
	f, e := newFixture(ctx, dir, o, r, reads, writes)
	if e != nil {
		if f != nil {
			removeErr := os.RemoveAll(f.root)
			_ = f.lock.Release()
			status := "clean-unstarted"
			if removeErr != nil {
				status = "retained"
			}
			_ = writeJSON(filepath.Join(dir, "cleanup.json"), map[string]any{"status": status, "root": f.root, "initializationError": e.Error(), "cleanupError": errText(removeErr)})
		}
		return result, e
	}
	defer func() { err = errors.Join(err, f.cleanup()) }()
	if e = f.start(ctx); e != nil {
		return result, e
	}
	if e = f.register(ctx); e != nil {
		return result, e
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.sample(ctx, cancel)
	switch s.Family {
	case "smoke":
		err = f.smoke(ctx, result)
	case "W", "B":
		err = f.uploadScenario(ctx, s, result)
	case "R", "cross":
		err = f.downloadScenario(ctx, s, result)
	case "M":
		err = f.metadataScenario(ctx, s, result)
	case "X":
		err = f.mixedScenario(ctx, s, result)
	case "G":
		err = f.gcScenario(ctx, s, result)
	default:
		err = fmt.Errorf("unknown family")
	}
	if p := f.fault.Load(); p != nil {
		err = errors.Join(err, errors.New(*p))
	}
	if err == nil {
		err = f.checkDatabase(ctx, "integrity.json")
	}
	return
}

func checksums(dir string) error {
	var paths []string
	err := filepath.Walk(dir, func(p string, i os.FileInfo, e error) error {
		if e != nil {
			return e
		}
		if !i.IsDir() && i.Name() != "SHA256SUMS" {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(paths)
	var b strings.Builder
	for _, p := range paths {
		rel, _ := filepath.Rel(dir, p)
		fmt.Fprintf(&b, "%s  %s\n", shaFile(p), rel)
	}
	return os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(b.String()), 0600)
}
