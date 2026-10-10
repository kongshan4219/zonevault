package zonewrite

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"zonevault/internal/devices"
	"zonevault/internal/migrate"
)

// legacyDetachedContent 真实回放旧表、旧版删除、0018升级，再登记同一合成硬件。
func legacyDetachedContent(t *testing.T, trash bool) (*fixture, uuid.UUID) {
	t.Helper()
	fx := newFixture(t)
	content := seedCommittedContent(t, fx, "legacy-live", [][3]uint64{{0, 0, 4096}})
	file := seedLiveFileFor(t, fx, testOwnerID, "legacy.bin", content)
	if trash {
		if err := fx.files.Delete(testCtx(t), testOwnerID, file); err != nil {
			t.Fatal(err)
		}
	}
	old, err := fx.svc.Devices.GetDevice(testCtx(t), fx.deviceRowID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.db.ExecContext(testCtx(t), "ALTER TABLE `"+fx.prefix+"devices` DROP COLUMN registered"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.db.ExecContext(testCtx(t), "DELETE FROM `"+fx.prefix+"devices` WHERE id=?", old.ID[:]); err != nil {
		t.Fatal(err)
	}
	source, merr := migrate.EmbeddedSource()
	if merr != nil {
		t.Fatal(merr)
	}
	applied := false
	for _, m := range source {
		if m.Name == "devices_registration" {
			if _, err := fx.db.ExecContext(testCtx(t), strings.ReplaceAll(m.SQL, "`devices`", "`"+fx.prefix+"devices`")); err != nil {
				t.Fatal(err)
			}
			applied = true
		}
	}
	if !applied {
		t.Fatal("real 0018 migration missing")
	}
	again, err := fx.svc.Devices.RegisterDevice(testCtx(t), devices.RegisterParams{DeviceID: old.DeviceID, DevicePath: old.DevicePath})
	if err != nil {
		t.Fatal(err)
	}
	if again.ID == old.ID {
		t.Fatal("fixture did not lose old identity")
	}
	fx.deviceRowID = again.ID
	return fx, content
}

func TestLegacyDetachedIdentityStopsAllGCBeforeMutation(t *testing.T) {
	for _, trash := range []bool{false, true} {
		for _, kind := range []string{"candidates", "deep", "shallow"} {
			t.Run(map[bool]string{false: "live", true: "trash"}[trash]+"/"+kind, func(t *testing.T) {
				fx, content := legacyDetachedContent(t, trash)
				// 已知新身份的死账本与旧存活段重叠；浅GC同样不可安全Reset。
				dead := seedCommittedContent(t, fx, "new-dead", [][3]uint64{{0, 0, 4096}})
				before, err := os.ReadFile(filepath.Join(fx.mountPoint, "seq", "0"))
				if err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "candidates":
					_, _, err = fx.svc.DeepGCCandidates(testCtx(t), 50)
				case "deep":
					_, err = fx.svc.RunDeepGC(testCtx(t), 50, 4, nil)
				case "shallow":
					_, err = fx.svc.RunShallowGC(testCtx(t), nil)
				}
				if !errors.Is(err, ErrGCUnsafeIdentity) {
					t.Errorf("GC accepted unprovable live device identity: %v", err)
				}
				after, rerr := os.ReadFile(filepath.Join(fx.mountPoint, "seq", "0"))
				if rerr != nil || string(before) != string(after) {
					t.Errorf("live bytes changed: before=%d after=%d err=%v", len(before), len(after), rerr)
				}
				assertZoneContentsCount(t, fx, dead, 1)
				assertZoneContentsCount(t, fx, content, 1)
				if _, live := fx.files.ContentIDsInUse()[content]; !live {
					t.Fatal("fixture lost live reference")
				}
			})
		}
	}
}

// 复审提供的最小安全断言：无新身份账本遮挡，旧存活内容被误判为纯孤儿。
func TestIndependentLegacyDeletedIdentityMustNotReset(t *testing.T) {
	fx, content := legacyDetachedContent(t, false)
	result, err := fx.svc.RunDeepGC(testCtx(t), 50, 4, nil)
	if !errors.Is(err, ErrGCUnsafeIdentity) {
		t.Fatalf("unsafe identity accepted: %+v %v", result, err)
	}
	if size := zoneFileSize(t, fx.mountPoint, 0); size != 4096 {
		t.Fatalf("live source erased: %d", size)
	}
	assertZoneContentsCount(t, fx, content, 1)
	if _, found, available, err := fx.svc.ResolveContent(testCtx(t), content); err != nil || !found || available {
		t.Fatalf("must preserve unmapped ledger without guessing: found=%v available=%v err=%v", found, available, err)
	}
}

func TestGCIntegrityMissingContentLedgerBlocksReset(t *testing.T) {
	fx := newFixture(t)
	seedLiveFileFor(t, fx, testOwnerID, "lost-ledger.bin", uuid.New())
	dead := seedCommittedContent(t, fx, "dead", [][3]uint64{{0, 0, 4096}})
	if _, err := fx.svc.RunDeepGC(testCtx(t), 50, 4, nil); !errors.Is(err, ErrGCUnsafeIdentity) {
		t.Fatalf("missing live ledger: %v", err)
	}
	assertZoneContentsCount(t, fx, dead, 1)
	if size := zoneFileSize(t, fx.mountPoint, 0); size != 4096 {
		t.Fatalf("reset before validating reference: %d", size)
	}
}

func TestGCIntegrityChecksEveryOwnerAndKeepsKnownInactiveIdentity(t *testing.T) {
	fx := newFixture(t)
	oldContent := seedCommittedContent(t, fx, "inactive-live", [][3]uint64{{0, 0, 4096}})
	seedLiveFileFor(t, fx, testOwnerID2, "other-owner.bin", oldContent)
	oldID := fx.deviceRowID
	if err := fx.svc.Devices.UnregisterDevice(testCtx(t), oldID); err != nil {
		t.Fatal(err)
	}
	// 另一块合成设备身份可登记；取消登记但保留的旧身份不能被误判为缺失。
	scanner, wwid, path, mount := newRegisterableDevice(t, 4)
	fresh := insertDevice(t, fx.db, fx.prefix, wwid, path, fx.now)
	fx.svc.Devices.Storage = scanner
	fx.deviceRowID = fresh
	writeZoneBytes(t, mount, 0, 0, 4096)
	result, err := fx.svc.RunDeepGC(testCtx(t), 50, 4, nil)
	if err != nil || result.Failed || result.Reclaimed != 1 {
		t.Fatalf("known inactive identity blocked real orphan: %+v %v", result, err)
	}
	if size := zoneFileSize(t, fx.mountPoint, 0); size != 4096 {
		t.Fatalf("inactive live device touched: %d", size)
	}
	// 该旧身份若丢失，即使存活引用属于另一用户，也必须阻止当前设备GC。
	if _, err := fx.db.ExecContext(testCtx(t), "DELETE FROM `"+fx.prefix+"devices` WHERE id=?", oldID[:]); err != nil {
		t.Fatal(err)
	}
	writeZoneBytes(t, mount, 0, 0, 4096)
	if _, err := fx.svc.RunDeepGC(testCtx(t), 50, 4, nil); !errors.Is(err, ErrGCUnsafeIdentity) {
		t.Fatalf("other owner identity not checked: %v", err)
	}
	if size := zoneFileSize(t, mount, 0); size != 4096 {
		t.Fatalf("unknown ownership reset: %d", size)
	}
}

func TestGCIntegritySQLFailureDoesNotMutate(t *testing.T) {
	for _, table := range []string{"devices", "zone_contents"} {
		t.Run(table, func(t *testing.T) {
			fx := newFixture(t)
			dead := seedCommittedContent(t, fx, "dead", [][3]uint64{{0, 0, 4096}})
			original := fx.prefix + table
			hidden := original + "_unavailable"
			if _, err := fx.db.ExecContext(testCtx(t), "ALTER TABLE `"+original+"` RENAME TO `"+hidden+"`"); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := fx.db.ExecContext(testCtx(t), "ALTER TABLE `"+hidden+"` RENAME TO `"+original+"`"); err != nil {
					t.Error(err)
				}
			}()
			for _, kind := range []string{"candidates", "deep", "shallow"} {
				var err error
				switch kind {
				case "candidates":
					_, _, err = fx.svc.DeepGCCandidates(testCtx(t), 50)
				case "deep":
					_, err = fx.svc.RunDeepGC(testCtx(t), 50, 4, nil)
				case "shallow":
					_, err = fx.svc.RunShallowGC(testCtx(t), nil)
				}
				if !errors.Is(err, ErrGCIntegrityCheckFailed) {
					t.Errorf("%s query failure not closed: %v", kind, err)
				}
				if size := zoneFileSize(t, fx.mountPoint, 0); size != 4096 {
					t.Errorf("%s modified source on SQL failure: %d", kind, size)
				}
			}
			contentsTable := fx.prefix + "zone_contents"
			if table == "zone_contents" {
				contentsTable = hidden
			}
			var n int
			if err := fx.db.QueryRowContext(testCtx(t), "SELECT count(*) FROM `"+contentsTable+"` WHERE id=?", dead[:]).Scan(&n); err != nil || n != 1 {
				t.Fatalf("ledger changed during SQL failure: %d %v", n, err)
			}
		})
	}
}
