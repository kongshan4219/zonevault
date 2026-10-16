package httpapi

import (
	"crypto/sha256"
	"fmt"
)

func r2ConflictCases() []r2Case {
	cases := []r2Case{}
	for _, baseline := range []bool{false, true} {
		cases = append(cases, r2Case{fmt.Sprintf("C1-both-edit-baseline-%v", baseline), 1, func(f *r2FaultFixture) {
			key, local, remote := f.key("both.txt"), []byte("local-version"), []byte("remote-version")
			if baseline {
				f.seedBaseline(key, []byte("original"))
			}
			f.putLocal(key, local)
			f.putRemote(key, remote)
			preview := f.preview()
			f.counts(preview, 0, 0, 0, 0, 1, 0)
			r := f.run()
			f.counts(r, 0, 0, 0, 0, 1, 0)
			f.drain()
			copyKey := r.Conflicts[0].ConflictCopyKey
			f.assertLocal(key, local)
			f.assertRemote(key, remote)
			f.assertLocal(copyKey, remote)
			f.counts(f.run(), 1, 0, 0, 0, 0, 0)
			f.assertRemote(copyKey, remote)
			f.stable()
		}})
	}
	cases = append(cases, r2Case{"C2-same-edit", 1, func(f *r2FaultFixture) {
		key, data := f.key("same.txt"), []byte("same-new-content")
		f.seedBaseline(key, []byte("v1"))
		f.putLocal(key, data)
		f.putRemote(key, data)
		f.counts(f.preview(), 0, 0, 0, 0, 0, 0)
		f.counts(f.run(), 0, 0, 0, 0, 0, 0)
		f.assertLocal(key, data)
		f.assertRemote(key, data)
		f.stable()
	}})
	for _, mode := range []string{"body", "timeout", "enqueue"} {
		cases = append(cases, r2Case{"C3-copy-" + mode, 1, func(f *r2FaultFixture) {
			key, local, remote := f.key("zz-conflict.txt"), []byte("local-version"), r2Sample('y', 4096)
			f.seedBaseline(key, []byte("old"))
			f.putLocal(key, local)
			f.putRemote(key, remote)
			control := r2Control(f)
			before := f.snapshot("before-conflict-fault")
			drop := func() {}
			var rule *r2FaultRule
			if mode == "enqueue" {
				drop = f.trigger("reject_conflict_queue", "BEFORE INSERT ON `"+f.tables+"upload_tasks` BEGIN SELECT RAISE(ABORT,'injected conflict enqueue failure'); END")
			} else {
				rule = &r2FaultRule{Operation: "GetObject", Key: key, Mode: mode, Limit: 1024}
				f.fault(rule)
			}
			r := f.run()
			f.counts(r, 1, 0, 0, 0, 0, 1)
			r2FailedKey(f, r, key)
			if rule != nil {
				f.requireHits(rule, 1)
			}
			f.unchanged(before, key)
			f.assertLocal(key, local)
			f.assertRemote(key, remote)
			f.assertRemote(control, []byte("control-success"))
			drop()
			f.fault(nil)
			r = f.run()
			f.counts(r, 0, 0, 0, 0, 1, 0)
			f.drain()
			f.assertLocal(r.Conflicts[0].ConflictCopyKey, remote)
			r2Settle(f, remote)
			f.stable()
		}})
	}
	cases = append(cases, r2Case{"C4-copy-publication", 3, func(f *r2FaultFixture) {
		key, local, remote := f.key("zz-conflict.txt"), []byte("local-kept"), []byte("remote-kept")
		f.seedBaseline(key, []byte("old"))
		f.putLocal(key, local)
		f.putRemote(key, remote)
		before := f.snapshot("before-conflict")
		r := f.run()
		f.counts(r, 0, 0, 0, 0, 1, 0)
		f.unchanged(before, key)
		f.counts(f.preview(), 0, 0, 0, 0, 0, 0)
		f.counts(f.run(), 0, 0, 0, 0, 0, 0)
		drop := f.trigger("reject_conflict_publish", "BEFORE INSERT ON `"+f.tables+"files` WHEN NEW.name LIKE '%.conflict-remote-%' BEGIN SELECT RAISE(ABORT,'injected conflict publication failure'); END")
		f.drain()
		f.unchanged(before, key)
		if _, ok := f.node(r.Conflicts[0].ConflictCopyKey); ok {
			f.t.Fatal("copy published despite failure")
		}
		f.assertLocal(key, local)
		f.assertRemote(key, remote)
		drop()
		r = f.run()
		f.counts(r, 0, 0, 0, 0, 1, 0)
		f.drain()
		f.assertLocal(r.Conflicts[0].ConflictCopyKey, remote)
		r2Settle(f, remote)
		f.stable()
	}})
	for _, remoteDelete := range []bool{false, true} {
		cases = append(cases, r2Case{fmt.Sprintf("C5-delete-wins-remote-%v", remoteDelete), 1, func(f *r2FaultFixture) {
			key, data := f.key("delete-conflict.txt"), []byte("modified-before-delete")
			f.seedBaseline(key, []byte("old"))
			if remoteDelete {
				f.putLocal(key, data)
				f.assertLocal(key, data)
				f.deleteRemote(key)
			} else {
				f.putRemote(key, data)
				f.assertRemote(key, data)
				f.deleteLocal(key)
			}
			dl, dr := 0, 1
			if remoteDelete {
				dl, dr = 1, 0
			}
			f.counts(f.preview(), 0, 0, dl, dr, 0, 0)
			f.counts(f.run(), 0, 0, dl, dr, 0, 0)
			f.absent(key)
			if _, ok := f.snapshot("after-delete-wins").Baseline[key]; ok {
				f.t.Fatal("deleted key kept baseline")
			}
			f.stable()
		}})
	}
	for _, upload := range []bool{false, true} {
		for _, deleted := range []bool{false, true} {
			for _, edit := range []bool{false, true} {
				cases = append(cases, r2Case{fmt.Sprintf("C6-retry-upload-%v-delete-%v-edit-%v", upload, deleted, edit), 3, func(f *r2FaultFixture) {
					key := f.key("zz-retry.txt")
					v1, v2, v3, user := []byte("old-version"), []byte("second-version"), []byte("latest-remote"), []byte("latest-local")
					f.seedBaseline(key, v1)
					op, mode := "GetObject", "body"
					if upload {
						f.putLocal(key, v2)
						op, mode = "PutObject", "lost"
					} else {
						f.putRemote(key, v2)
					}
					rule := &r2FaultRule{Operation: op, Key: key, Mode: mode, Limit: 3}
					f.fault(rule)
					r := f.run()
					f.counts(r, 0, 0, 0, 0, 0, 1)
					f.requireHits(rule, 1)
					if deleted {
						f.deleteRemote(key)
					} else {
						f.putRemote(key, v3)
					}
					if edit {
						f.putLocal(key, user)
					}
					f.fault(nil)
					planned := f.preview()
					r = f.run()
					if deleted {
						f.counts(planned, 0, 0, 1, 0, 0, 0)
						f.counts(r, 0, 0, 1, 0, 0, 0)
						f.absent(key)
					} else if upload || edit {
						f.counts(planned, 0, 0, 0, 0, 1, 0)
						f.counts(r, 0, 0, 0, 0, 1, 0)
						f.drain()
						f.assertLocal(r.Conflicts[0].ConflictCopyKey, v3)
						want := v2
						if edit {
							want = user
						}
						f.assertLocal(key, want)
						f.assertRemote(key, v3)
						r2Settle(f, v3)
					} else {
						f.counts(planned, 0, 1, 0, 0, 0, 0)
						f.counts(r, 0, 1, 0, 0, 0, 0)
						f.drain()
						f.assertLocal(key, v3)
						f.assertRemote(key, v3)
					}
					f.stable()
				}})
			}
		}
	}
	for _, large := range []bool{false, true} {
		for _, differentSize := range []bool{false, true} {
			for _, retry := range []bool{false, true} {
				cases = append(cases, r2Case{fmt.Sprintf("C7-version-multipart-%v-size-%v-retry-%v", large, differentSize, retry), 3, func(f *r2FaultFixture) {
					key, size := f.key("version.bin"), 4096
					if large {
						size = 11 << 20
					}
					old := r2Sample('1', size)
					if differentSize {
						size += 37
					}
					latest := r2Sample('2', size)
					f.putRemote(key, old)
					mode := "hook"
					if retry {
						mode = "before"
					}
					rule := &r2FaultRule{Operation: "GetObject", Key: key, Mode: mode, MaxHits: 1, Before: func(int) error { return f.cli.putBytes(key, latest) }}
					f.fault(rule)
					f.counts(f.run(), 0, 1, 0, 0, 0, 0)
					f.requireHits(rule, 1)
					actual := f.head(key)
					var listedETag, getETag string
					var getBytes int64
					for _, event := range f.net.evidence() {
						for _, object := range event.Listed {
							if object.Key == key {
								listedETag = object.ETag
							}
						}
						if event.Operation == "GetObject" && event.Key == key && event.Status == 200 {
							getETag, getBytes = event.ETag, event.ResponseBytes
						}
					}
					if listedETag == "" || listedETag == getETag || getETag != actual || getBytes != int64(len(latest)) {
						f.t.Fatal("missing distinct LIST/GET version and complete transfer evidence")
					}
					snap := f.snapshot("download-version-receipt")
					if len(snap.Receipts) != 1 || snap.Receipts[0].ETag != actual {
						f.t.Fatal("receipt did not match actual GET version")
					}
					f.fault(nil)
					f.drain()
					f.assertLocal(key, latest)
					f.assertRemote(key, latest)
					f.stable()
				}})
			}
		}
	}
	for _, deleted := range []bool{false, true} {
		cases = append(cases, r2Case{fmt.Sprintf("C8-sdk-retry-delete-%v", deleted), 3, func(f *r2FaultFixture) {
			key, local, other := f.key("zz-concurrent.txt"), []byte("local-scheduled"), []byte("intervening-remote")
			f.seedBaseline(key, []byte("old"))
			op := "PutObject"
			if deleted {
				f.deleteLocal(key)
				op = "DeleteObject"
			} else {
				f.putLocal(key, local)
			}
			rule := &r2FaultRule{Operation: op, Key: key, Mode: "lost", MaxHits: 1, After: func(int) error {
				if err := f.cli.putBytes(key, other); err != nil {
					return err
				}
				if err := f.cli.verifyBytes(key, other); err != nil {
					return err
				}
				f.record(map[string]any{"phase": "between-sdk-attempts", "verifiedRemoteBytes": len(other), "verifiedSHA256": fmt.Sprintf("%x", sha256.Sum256(other))})
				return nil
			}}
			f.fault(rule)
			r := f.run()
			f.requireHits(rule, 1)
			f.fault(nil)
			if deleted {
				f.counts(r, 0, 0, 0, 1, 0, 0)
				f.absent(key)
			} else {
				f.counts(r, 1, 0, 0, 0, 0, 0)
				f.assertLocal(key, local)
				f.assertRemote(key, local)
			}
			f.record(map[string]any{"boundary": "unconditional SDK retry does not protect an intervening remote version", "operation": op, "notClaimed": "remote concurrent-version protection"})
			f.stable()
		}})
	}
	return cases
}
