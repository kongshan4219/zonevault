package httpapi

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
)

func r2PublicationCases() []r2Case {
	cases := []r2Case{}
	for _, shared := range []bool{false, true} {
		cases = append(cases, r2Case{fmt.Sprintf("B1-enqueue-shared-%v", shared), 3, func(f *r2FaultFixture) {
			key, data := f.key("zz-receipt.bin"), r2Sample('r', 4096)
			f.putRemote(key, data)
			control := r2Control(f)
			if shared {
				f.upload("", "shared-holder", data)
			}
			before := f.snapshot("before-fault")
			drop := f.trigger("reject_receipt", "AFTER INSERT ON `"+f.tables+"s3_sync_publications` BEGIN SELECT RAISE(FAIL,'injected receipt insertion failure'); END")
			r := f.run()
			f.counts(r, 1, 0, 0, 0, 0, 1)
			r2FailedKey(f, r, key)
			after := f.snapshot("after-enqueue-failure")
			if !reflect.DeepEqual(before.Queue, after.Queue) || !reflect.DeepEqual(before.Cache, after.Cache) || before.Remaining != after.Remaining || len(after.Receipts) != 0 {
				f.t.Fatal("enqueue rollback lost ownership")
			}
			f.unchanged(before, key)
			f.assertRemote(control, []byte("control-success"))
			f.assertRemote(key, data)
			drop()
			f.drain()
			f.counts(f.run(), 0, 1, 0, 0, 0, 0)
			f.drain()
			f.assertLocal(key, data)
			f.stable()
		}})
	}
	for _, overwrite := range []bool{false, true} {
		cases = append(cases, r2Case{fmt.Sprintf("B2-pending-overwrite-%v", overwrite), 3, func(f *r2FaultFixture) {
			key, old, data := f.key("zz-pending.bin"), []byte("old-valid"), r2Sample('p', 11<<20)
			if overwrite {
				f.seedBaseline(key, old)
			}
			f.putRemote(key, data)
			before := f.snapshot("before-download")
			f.counts(f.run(), 0, 1, 0, 0, 0, 0)
			pending := f.snapshot("pending")
			if len(pending.Queue) != 1 || len(pending.Receipts) != 1 || pending.Receipts[0].State != 0 || pending.Remaining != f.s.UploadCache.MaxBytes-uint64(len(data)) {
				f.t.Fatal("bad pending ownership")
			}
			f.counts(f.preview(), 0, 0, 0, 0, 0, 0)
			f.counts(f.run(), 0, 0, 0, 0, 0, 0)
			after := f.snapshot("still-pending")
			if !reflect.DeepEqual(pending.Queue, after.Queue) || !reflect.DeepEqual(pending.Cache, after.Cache) {
				f.t.Fatal("pending key duplicated")
			}
			f.unchanged(before, key)
			if overwrite {
				f.assertLocal(key, old)
			} else if _, ok := f.node(key); ok {
				f.t.Fatal("pending already visible")
			}
			f.assertRemote(key, data)
			f.drain()
			f.assertLocal(key, data)
			f.stable()
		}})
		cases = append(cases, r2Case{fmt.Sprintf("B3-publish-overwrite-%v", overwrite), 3, func(f *r2FaultFixture) {
			key, old, data := f.key("zz-publish.bin"), []byte("old-valid"), r2Sample('q', 4096)
			if overwrite {
				f.seedBaseline(key, old)
			}
			f.putRemote(key, data)
			before := f.snapshot("before-download")
			f.counts(f.run(), 0, 1, 0, 0, 0, 0)
			drop := f.trigger("reject_published", "BEFORE UPDATE OF state ON `"+f.tables+"s3_sync_publications` WHEN NEW.state=1 BEGIN SELECT RAISE(ABORT,'injected publication failure'); END")
			f.drain()
			after := f.snapshot("publication-failed")
			if len(after.Queue) != 0 || len(after.Cache) != 0 || len(after.Receipts) != 1 || after.Receipts[0].State != 0 || after.Messages != 1 {
				f.t.Fatal("false publication or failed cleanup")
			}
			f.unchanged(before, key)
			if overwrite {
				f.assertLocal(key, old)
			} else if _, ok := f.node(key); ok {
				f.t.Fatal("failed file visible")
			}
			f.assertRemote(key, data)
			drop()
			f.counts(f.run(), 0, 1, 0, 0, 0, 0)
			f.drain()
			f.assertLocal(key, data)
			f.stable()
		}})
	}
	for _, mode := range []string{"unlink", "task-delete"} {
		cases = append(cases, r2Case{"B4-cleanup-" + mode, 3, func(f *r2FaultFixture) {
			key, data, edit := f.key("zz-cleanup.bin"), r2Sample('c', 4096), []byte("newer-user-edit")
			source := f.prepareEdit(edit)
			f.putRemote(key, data)
			f.counts(f.run(), 0, 1, 0, 0, 0, 0)
			release, ok := f.s.UploadCache.Reserve(17)
			if !ok {
				f.t.Fatal("extra reservation")
			}
			defer release(0)
			restore := func() {}
			if mode == "unlink" {
				if err := os.Chmod(f.s.UploadCache.Dir, 0500); err != nil {
					f.t.Fatal(err)
				}
				restore = func() {
					if err := os.Chmod(f.s.UploadCache.Dir, 0700); err != nil {
						f.t.Error(err)
					}
				}
				f.t.Cleanup(restore)
			} else {
				restore = f.trigger("retain_task", "BEFORE DELETE ON `"+f.tables+"upload_tasks` BEGIN SELECT RAISE(ABORT,'injected task cleanup failure'); END")
			}
			processed, err := f.s.ZoneWrite.ConsumeOne(context.Background())
			if !processed || err == nil {
				f.t.Fatalf("cleanup fault processed=%v error=%v", processed, err)
			}
			after := f.snapshot("cleanup-failed")
			if len(after.Queue) != 1 || len(after.Receipts) != 1 || after.Receipts[0].State != 1 || after.Messages != 0 {
				f.t.Fatal("published ownership missing")
			}
			want := f.s.UploadCache.MaxBytes - 17
			if mode == "unlink" {
				want -= uint64(len(data))
				if len(after.Cache) != 1 {
					f.t.Fatal("unlink did not retain file")
				}
			} else if len(after.Cache) != 0 {
				f.t.Fatal("task-delete failed before physical cleanup")
			}
			if after.Remaining != want {
				f.t.Fatal("cleanup charge mismatch")
			}
			f.assertLocal(key, data)
			f.moveEdit(source, key)
			restore()
			f.drain()
			f.assertLocal(key, edit)
			if f.s.UploadCache.Remaining() != f.s.UploadCache.MaxBytes-17 {
				f.t.Fatal("cleanup stole other reservation")
			}
			release(0)
			f.counts(f.run(), 1, 0, 0, 0, 0, 0)
			f.assertRemote(key, edit)
			f.stable()
		}})
	}
	for _, kind := range []string{"new-create", "overwrite-edit", "overwrite-delete"} {
		cases = append(cases, r2Case{"B5-" + kind, 3, func(f *r2FaultFixture) {
			key, old, data, edit := f.key("zz-cas.bin"), []byte("old-version"), r2Sample('s', 4096), []byte("user-keeps-this")
			source := f.prepareEdit(edit)
			if kind != "new-create" {
				f.seedBaseline(key, old)
			}
			f.putRemote(key, data)
			f.counts(f.run(), 0, 1, 0, 0, 0, 0)
			if kind == "overwrite-delete" {
				f.deleteLocal(key)
			} else {
				f.moveEdit(source, key)
			}
			f.drain()
			after := f.snapshot("rejected-stale-publication")
			if len(after.Queue) != 0 || len(after.Cache) != 0 || after.Messages != 1 {
				f.t.Fatal("stale task not rejected and cleaned")
			}
			if kind == "overwrite-delete" {
				if _, ok := f.node(key); ok {
					f.t.Fatal("deleted local resurrected")
				}
				f.counts(f.run(), 0, 0, 0, 1, 0, 0)
				f.absent(key)
			} else {
				f.assertLocal(key, edit)
				f.assertRemote(key, data)
				r := f.run()
				f.counts(r, 0, 0, 0, 0, 1, 0)
				f.drain()
				f.assertLocal(r.Conflicts[0].ConflictCopyKey, data)
				r2Settle(f, data)
				f.assertLocal(key, edit)
				f.assertRemote(key, data)
			}
			f.stable()
		}})
	}
	cases = append(cases, r2Case{"B6-quota", 1, func(f *r2FaultFixture) {
		key, data := f.key("zz-quota.bin"), r2Sample('x', 4096)
		f.putRemote(key, data)
		control := r2Control(f)
		f.s.UploadCache.MaxBytes = 8192
		release, ok := f.s.UploadCache.Reserve(6000)
		if !ok {
			f.t.Fatal("reserve")
		}
		defer release(0)
		before := f.snapshot("before-quota")
		r := f.run()
		f.counts(r, 1, 0, 0, 0, 0, 1)
		r2FailedKey(f, r, key)
		if !strings.Contains(r.Failed[0].Reason, "放不进上传缓存") {
			f.t.Fatal("missing quota reason")
		}
		after := f.snapshot("quota-rejected")
		if len(after.Queue) != 0 || len(after.Cache) != 0 || after.Remaining != 2192 {
			f.t.Fatal("quota request leaked")
		}
		f.unchanged(before, key)
		f.assertRemote(control, []byte("control-success"))
		release(0)
		f.counts(f.run(), 0, 1, 0, 0, 0, 0)
		f.drain()
		f.assertLocal(key, data)
		f.stable()
	}}, r2Case{"B6-shared", 3, func(f *r2FaultFixture) {
		data := r2Sample('z', 4096)
		first, second := f.key("same-a.bin"), f.key("same-b.bin")
		f.putRemote(first, data)
		f.putRemote(second, data)
		f.counts(f.run(), 0, 2, 0, 0, 0, 0)
		snap := f.snapshot("shared-queued")
		if len(snap.Queue) != 2 || len(snap.Cache) != 1 || snap.Remaining != f.s.UploadCache.MaxBytes-uint64(len(data)) {
			f.t.Fatal("shared physical charge")
		}
		if processed, err := f.s.ZoneWrite.ConsumeOne(context.Background()); !processed || err != nil {
			f.t.Fatal("consume first", err)
		}
		snap = f.snapshot("shared-one-left")
		if len(snap.Queue) != 1 || len(snap.Cache) != 1 || snap.Remaining != f.s.UploadCache.MaxBytes-uint64(len(data)) {
			f.t.Fatal("premature shared cleanup")
		}
		f.drain()
		f.assertLocal(first, data)
		f.assertLocal(second, data)
		f.stable()
	}})
	return cases
}
