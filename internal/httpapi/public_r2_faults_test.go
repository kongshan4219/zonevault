package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"zonevault/internal/s3sync"
)

type r2Case struct {
	name   string
	repeat int
	run    func(*r2FaultFixture)
}

// 公网异常专项必须同时显式启用和指定私有配置；默认测试完全离线。
func TestPublicR2Faults(t *testing.T) {
	if os.Getenv("ZONEVAULT_R2_FAULTS") != "1" {
		t.Skip("set ZONEVAULT_R2_FAULTS=1 and ZONEVAULT_PUBLIC_S3_CONFIG explicitly")
	}
	cli := newPublicS3CLI(t)
	keys, err := cli.keys()
	if err != nil {
		t.Fatal(err)
	}
	uploads, err := cli.multipart()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 || len(uploads) != 0 {
		t.Fatal("authorized bucket is not empty; preserve all objects and multipart sessions")
	}
	prefix := "zonevault-r2-fault-" + uuid.NewString() + "-"
	dir := os.Getenv("ZONEVAULT_R2_EVIDENCE_DIR")
	if dir == "" {
		dir = filepath.Join("..", "..", "build", "validation", "r2-faults", strings.TrimSuffix(prefix, "-"))
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	allowed, _ := filepath.Abs(filepath.Join("..", "..", "build", "validation", "r2-faults"))
	if !strings.HasPrefix(dir, allowed+string(os.PathSeparator)) {
		t.Fatal("evidence directory must be a run subdirectory of build/validation/r2-faults")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	rev, _ := exec.Command("git", "rev-parse", "HEAD").Output()
	dirty, _ := exec.Command("git", "status", "--porcelain").Output()
	metadata := map[string]any{"prefix": prefix, "commit": strings.TrimSpace(string(rev)), "dirty": len(dirty) != 0, "startedAt": time.Now().UTC(), "initialObjects": len(keys), "initialMultipart": len(uploads), "sdkMaxAttempts": 2, "listMaxKeys": 2, "faultSource": "test-client-or-fixture"}
	write := func(name string, value any) {
		data, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Error(err)
			return
		}
		if err = os.WriteFile(filepath.Join(dir, name), append(data, '\n'), 0600); err != nil {
			t.Error(err)
		}
	}
	write("manifest.json", metadata)
	t.Logf("prefix=%s evidence=%s", prefix, dir)
	t.Cleanup(func() {
		cli.cleanup(t, prefix)
		keys, kerr := cli.keys()
		uploads, uerr := cli.multipart()
		write("cleanup.json", map[string]any{"objects": keys, "multipart": uploads, "readable": kerr == nil && uerr == nil, "passed": !t.Failed(), "finishedAt": time.Now().UTC()})
		if kerr != nil || uerr != nil {
			t.Error("independent final inventory failed")
		}
	})
	cases := r2NetworkCases()
	cases = append(cases, r2PublicationCases()...)
	cases = append(cases, r2ConflictCases()...)
	for _, test := range cases {
		for repetition := 1; repetition <= test.repeat; repetition++ {
			name := fmt.Sprintf("%s/r%d", test.name, repetition)
			t.Run(name, func(t *testing.T) {
				casePrefix := prefix + strings.ReplaceAll(name, "/", "-") + "-"
				f := newR2FaultFixture(t, cli, casePrefix, dir)
				test.run(f)
			})
		}
	}
}

func r2NetworkCases() []r2Case {
	cases := []r2Case{}
	for _, mode := range []string{"before", "timeout"} {
		for _, baseline := range []bool{false, true} {
			cases = append(cases, r2Case{fmt.Sprintf("A1-%s-baseline-%v", mode, baseline), 1, func(f *r2FaultFixture) {
				if baseline {
					f.seedBaseline(f.key("keep.bin"), []byte("baseline"))
				}
				local, remote := f.key("local.bin"), f.key("remote.bin")
				data := r2Sample('a', 4096)
				f.putLocal(local, data)
				f.putRemote(remote, data)
				before := f.snapshot("before-fault")
				rule := &r2FaultRule{Operation: "ListObjectsV2", Mode: mode}
				f.fault(rule)
				_, body := f.sync("GET", 502)
				if !bytes.Contains(body, []byte("UPSTREAM_UNREACHABLE")) {
					f.t.Fatal("wrong preview code")
				}
				after := f.snapshot("after-preview")
				if !reflect.DeepEqual(before, withLabel(after, before.Label)) {
					f.t.Fatal("preview changed state")
				}
				f.sync("POST", 502)
				f.requireHits(rule, 2)
				after = f.snapshot("after-fault")
				if !after.LastSyncFailed || after.LastSyncAt == nil || !reflect.DeepEqual(before.Baseline, after.Baseline) || !reflect.DeepEqual(before.Files, after.Files) || len(after.Queue) != 0 || len(after.Cache) != 0 {
					f.t.Fatal("list failure changed data or missed attempt status")
				}
				f.fault(nil)
				r := f.run()
				f.counts(r, 1, 1, 0, 0, 0, 0)
				f.drain()
				f.assertLocal(remote, data)
				f.assertRemote(local, data)
				f.stable()
			}})
		}
	}
	for _, mode := range []string{"before", "timeout", "once"} {
		cases = append(cases, r2Case{"A2-page-" + mode, 1, func(f *r2FaultFixture) {
			for i := 0; i < 5; i++ {
				f.putRemote(f.key(fmt.Sprintf("remote-%d.bin", i)), []byte{byte(i)})
			}
			before := f.snapshot("before-fault")
			rule := &r2FaultRule{Operation: "ListObjectsV2", Mode: mode, ContinuationOnly: true}
			if mode == "once" {
				rule.Mode = "before"
				rule.MaxHits = 1
			}
			f.fault(rule)
			if mode == "once" {
				f.counts(f.run(), 0, 5, 0, 0, 0, 0)
			} else {
				f.sync("POST", 502)
				after := f.snapshot("after-fault")
				if len(after.Queue) != 0 || !reflect.DeepEqual(before.Baseline, after.Baseline) {
					f.t.Fatal("partial list used")
				}
			}
			f.requireHits(rule, 1)
			f.fault(nil)
			if mode != "once" {
				f.counts(f.run(), 0, 5, 0, 0, 0, 0)
			}
			f.drain()
			for i := 0; i < 5; i++ {
				f.assertLocal(f.key(fmt.Sprintf("remote-%d.bin", i)), []byte{byte(i)})
			}
			f.stable()
		}})
	}
	for _, op := range []string{"GetObject", "PutObject"} {
		for _, mode := range []string{"before", "timeout"} {
			for _, once := range []bool{false, true} {
				id := "A3"
				if op == "PutObject" {
					id = "A5"
				}
				cases = append(cases, r2Case{fmt.Sprintf("%s-%s-once-%v", id, mode, once), 1, func(f *r2FaultFixture) {
					key, data := f.key("zz-object.bin"), r2Sample('b', 4096)
					if op == "GetObject" {
						f.putRemote(key, data)
					} else {
						f.putLocal(key, data)
					}
					control := r2Control(f)
					before := f.snapshot("before-fault")
					rule := &r2FaultRule{Operation: op, Key: key, Mode: mode}
					if once {
						rule.MaxHits = 1
					}
					f.fault(rule)
					r := f.run()
					u, d, fail := 1, 0, 1
					if once {
						fail = 0
						if op == "GetObject" {
							d = 1
						} else {
							u = 2
						}
					}
					f.counts(r, u, d, 0, 0, 0, fail)
					f.requireHits(rule, 1)
					if !once {
						r2FailedKey(f, r, key)
						f.unchanged(before, key)
					}
					f.assertRemote(control, []byte("control-success"))
					f.fault(nil)
					if !once {
						r = f.run()
						if op == "GetObject" {
							f.counts(r, 0, 1, 0, 0, 0, 0)
						} else {
							f.counts(r, 1, 0, 0, 0, 0, 0)
						}
					}
					f.drain()
					f.assertLocal(key, data)
					f.assertRemote(key, data)
					f.stable()
				}})
			}
		}
	}
	for _, mode := range []string{"body", "body-timeout"} {
		for _, overwrite := range []bool{false, true} {
			cases = append(cases, r2Case{fmt.Sprintf("A4-%s-overwrite-%v", mode, overwrite), 1, func(f *r2FaultFixture) {
				key := f.key("zz-large.bin")
				old := []byte("old-valid")
				if overwrite {
					f.seedBaseline(key, old)
				}
				data := r2Sample('d', 11<<20)
				f.putRemote(key, data)
				control := r2Control(f)
				before := f.snapshot("before-fault")
				rule := &r2FaultRule{Operation: "GetObject", Key: key, Mode: mode, Limit: 1 << 20}
				f.fault(rule)
				r := f.run()
				f.counts(r, 1, 0, 0, 0, 0, 1)
				r2FailedKey(f, r, key)
				f.requireHits(rule, 1)
				f.unchanged(before, key)
				after := f.snapshot("after-partial-body")
				if len(after.Queue) != 0 || len(after.Cache) != 0 || after.Remaining != f.s.UploadCache.MaxBytes {
					f.t.Fatal("partial stage leaked")
				}
				if overwrite {
					f.assertLocal(key, old)
				} else if _, ok := f.node(key); ok {
					f.t.Fatal("partial file published")
				}
				f.assertRemote(control, []byte("control-success"))
				f.fault(nil)
				f.counts(f.run(), 0, 1, 0, 0, 0, 0)
				f.drain()
				f.assertLocal(key, data)
				f.assertRemote(key, data)
				f.stable()
			}})
		}
	}
	for _, mode := range []string{"request-body", "request-timeout"} {
		for _, overwrite := range []bool{false, true} {
			cases = append(cases, r2Case{fmt.Sprintf("A6-%s-overwrite-%v", mode, overwrite), 1, func(f *r2FaultFixture) {
				key := f.key("zz-multipart.bin")
				old := []byte("old-object")
				if overwrite {
					f.seedBaseline(key, old)
				}
				data := r2Sample('m', 11<<20)
				f.putLocal(key, data)
				control := r2Control(f)
				before := f.snapshot("before-fault")
				rule := &r2FaultRule{Operation: "UploadPart", Key: key, Part: "2", Mode: mode, Limit: 64 << 10}
				f.fault(rule)
				r := f.run()
				f.counts(r, 1, 0, 0, 0, 0, 1)
				r2FailedKey(f, r, key)
				f.requireHits(rule, 1)
				f.unchanged(before, key)
				f.assertLocal(key, data)
				if overwrite {
					f.assertRemote(key, old)
				} else {
					keys, err := f.cli.keys()
					if err != nil {
						f.t.Fatal(err)
					}
					for _, k := range keys {
						if k == key {
							f.t.Fatal("partial multipart became object")
						}
					}
				}
				uploads, err := f.cli.multipart()
				if err != nil {
					f.t.Fatal(err)
				}
				f.record(map[string]any{"phase": "sdk-abort-check", "multipart": uploads})
				f.assertRemote(control, []byte("control-success"))
				f.fault(nil)
				f.counts(f.run(), 1, 0, 0, 0, 0, 0)
				f.assertRemote(key, data)
				f.stable()
			}})
		}
	}
	for _, large := range []bool{false, true} {
		cases = append(cases, r2Case{fmt.Sprintf("A7-lost-multipart-%v", large), 3, func(f *r2FaultFixture) {
			key, size, op := f.key("zz-lost.bin"), 4096, "PutObject"
			if large {
				size = 11 << 20
				op = "CompleteMultipartUpload"
			}
			data := r2Sample('l', size)
			f.putLocal(key, data)
			control := r2Control(f)
			before := f.snapshot("before-fault")
			rule := &r2FaultRule{Operation: op, Key: key, Mode: "lost"}
			f.fault(rule)
			r := f.run()
			f.counts(r, 1, 0, 0, 0, 0, 1)
			r2FailedKey(f, r, key)
			f.requireHits(rule, 1)
			f.unchanged(before, key)
			f.assertRemote(key, data)
			f.assertRemote(control, []byte("control-success"))
			f.fault(nil)
			r2Settle(f, data)
			f.assertLocal(key, data)
			f.assertRemote(key, data)
			f.stable()
		}})
	}
	for _, mode := range []string{"before", "lost"} {
		repeat := 1
		if mode == "lost" {
			repeat = 3
		}
		cases = append(cases, r2Case{"A8-delete-" + mode, repeat, func(f *r2FaultFixture) {
			key, data := f.key("zz-delete.bin"), []byte("delete-version")
			f.seedBaseline(key, data)
			f.deleteLocal(key)
			control := r2Control(f)
			before := f.snapshot("before-fault")
			rule := &r2FaultRule{Operation: "DeleteObject", Key: key, Mode: mode}
			f.fault(rule)
			r := f.run()
			f.counts(r, 1, 0, 0, 0, 0, 1)
			r2FailedKey(f, r, key)
			f.requireHits(rule, 1)
			f.unchanged(before, key)
			if mode == "before" {
				f.assertRemote(key, data)
			} else {
				f.absent(key)
			}
			f.assertRemote(control, []byte("control-success"))
			f.fault(nil)
			want := 0
			if mode == "before" {
				want = 1
			}
			f.counts(f.run(), 0, 0, 0, want, 0, 0)
			f.absent(key)
			f.stable()
		}})
	}
	cases = append(cases, r2Case{"A9-final-transaction", 3, func(f *r2FaultFixture) {
		up, down := f.key("zz-upload.bin"), f.key("remote-download.bin")
		data := []byte("committed-remotely")
		f.putLocal(up, data)
		f.putRemote(down, data)
		before := f.snapshot("before-fault")
		drop := f.trigger("reject_baseline", "BEFORE INSERT ON `"+f.tables+"s3_sync_baseline_entries` BEGIN SELECT RAISE(ABORT,'injected final baseline failure'); END")
		_, body := f.sync("POST", 500)
		if !bytes.Contains(body, []byte("INTERNAL_ERROR")) {
			f.t.Fatal("wrong final error")
		}
		f.assertRemote(up, data)
		after := f.snapshot("after-final-error")
		if !reflect.DeepEqual(before.Baseline, after.Baseline) || len(after.Queue) != 1 || !after.LastSyncFailed {
			f.t.Fatal("final transaction invariant")
		}
		drop()
		f.drain()
		f.assertLocal(down, data)
		r2Settle(f, data)
		f.stable()
	}})
	for _, kind := range []string{"cancel", "response-lost"} {
		cases = append(cases, r2Case{"A10-client-" + kind, 3, func(f *r2FaultFixture) { r2CallerFailure(f, kind) }})
	}
	return cases
}
func withLabel(s r2Snapshot, label string) r2Snapshot { s.Label = label; return s }
func r2Control(f *r2FaultFixture) string {
	key := f.key("00-control.bin")
	f.putLocal(key, []byte("control-success"))
	return key
}
func r2FailedKey(f *r2FaultFixture, r s3sync.RunResult, key string) {
	f.t.Helper()
	if len(r.Failed) != 1 || r.Failed[0].Key != key || r.Failed[0].Reason == "" {
		f.t.Fatal("missing exact failure key/reason")
	}
}
func r2Settle(f *r2FaultFixture, copyData []byte) {
	f.t.Helper()
	for i := 0; i < 4; i++ {
		r := f.run()
		if len(r.Failed) > 0 {
			f.t.Fatal("recovery still failed")
		}
		f.drain()
		for _, conflict := range r.Conflicts {
			f.assertLocal(conflict.ConflictCopyKey, copyData)
		}
		if r.Uploaded+r.Downloaded+r.DeletedLocal+r.DeletedRemote+len(r.Conflicts) == 0 {
			return
		}
	}
	f.t.Fatal("did not settle within four rounds")
}

type r2RoundTripFunc func(*http.Request) (*http.Response, error)

func (f r2RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func r2CallerFailure(f *r2FaultFixture, kind string) {
	key, data := f.key("zz-caller.bin"), []byte("caller-outcome")
	f.putLocal(key, data)
	f.scope()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if kind == "response-lost" {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		defer tr.CloseIdleConnections()
		f.client.Transport = r2RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			response, err := tr.RoundTrip(req)
			if err != nil {
				return nil, err
			}
			_, err = io.Copy(io.Discard, response.Body)
			response.Body.Close()
			if err != nil {
				return nil, err
			}
			return nil, syscall.ECONNRESET
		})
		_, _, err := f.request(ctx, "POST", f.path()+"/run", nil, "")
		if err == nil {
			f.t.Fatal("caller unexpectedly received success")
		}
		f.client.Transport = nil
	} else {
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		defer unblock()
		rule := &r2FaultRule{Operation: "PutObject", Key: key, Mode: "hook", MaxHits: 1, After: func(int) error {
			close(entered)
			select {
			case <-release:
				return nil
			case <-time.After(30 * time.Second):
				return fmt.Errorf("gate timed out")
			}
		}}
		f.fault(rule)
		done := make(chan error, 1)
		go func() { _, _, err := f.request(ctx, "POST", f.path()+"/run", nil, ""); done <- err }()
		select {
		case <-entered:
		case <-time.After(30 * time.Second):
			f.t.Fatal("request did not reach response gate")
		}
		cancel()
		select {
		case err := <-done:
			if err == nil {
				f.t.Fatal("cancel did not fail caller")
			}
		case <-time.After(10 * time.Second):
			f.t.Fatal("caller did not cancel")
		}
		unblock()
		f.requireHits(rule, 1)
		deadline := time.Now().Add(10 * time.Second)
		for f.active.Load() != 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if f.active.Load() != 0 {
			f.t.Fatal("handler did not exit")
		}
	}
	f.record(map[string]any{"phase": "caller-outcome", "kind": kind, "receivedFinalResult": false})
	f.snapshot("after-caller-error")
	f.fault(nil)
	f.assertRemote(key, data)
	r2Settle(f, data)
	f.assertLocal(key, data)
	f.stable()
}
