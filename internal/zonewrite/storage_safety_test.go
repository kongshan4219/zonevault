package zonewrite

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"zonevault/internal/devices"
)

func TestSegmentReaderEarlyEOFReturnsUnexpectedEOF(t *testing.T) {
	mount := newSyntheticMount(t, 1)
	r := NewSegmentReader(mount, []Segment{{Zone: 0, Length: 4}}, 4)
	defer r.Close()
	done := make(chan error, 1)
	go func() { _, err := io.ReadAll(r); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("short read = %v", err)
		}
	case <-time.After(200 * time.Millisecond):
		// 负对照恢复本测试文件，确保旧实现的忙循环也能退出，不遗留协程。
		if err := os.WriteFile(filepath.Join(mount, "seq", "0"), []byte("safe"), 0600); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("reader did not stop after fixture repair")
		}
		t.Fatal("physical EOF did not return")
	}
}

func TestDeepGCPartialSourceExcluded(t *testing.T) {
	for _, noTarget := range []bool{false, true} {
		name := "external-target"
		if noTarget {
			name = "no-target"
		}
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t)
			setZoneSizeBytes(t, fx, 16384)
			content := seedCommittedContent(t, fx, "partial-live", [][3]uint64{{0, 0, 4096}, {3, 0, 4096}})
			seedLiveFileFor(t, fx, testOwnerID, "live.bin", content)
			for zone, fill := range map[string]byte{"0": 0x11, "3": 0x22} {
				if err := os.WriteFile(filepath.Join(fx.mountPoint, "seq", zone), bytes.Repeat([]byte{fill}, 4096), 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeZoneBytes(t, fx.mountPoint, 0, 4096, 4096)
			if noTarget {
				for _, z := range []uint64{1, 2, 3} {
					offset := uint64(0)
					if z == 3 {
						offset = 4096
					}
					other := seedCommittedContent(t, fx, "full-"+string(rune('0'+z)), [][3]uint64{{z, offset, 16384 - offset}})
					seedLiveFileFor(t, fx, testOwnerID, "full-"+string(rune('0'+z)), other)
				}
			}
			before, _, _, err := fx.svc.ResolveContent(testCtx(t), content)
			if err != nil {
				t.Fatal(err)
			}
			var want bytes.Buffer
			if err := WriteContent(&want, before); err != nil {
				t.Fatal(err)
			}
			result, err := fx.svc.RunDeepGC(testCtx(t), 50, 1, nil)
			if err != nil {
				t.Fatal(err)
			}
			after, _, _, err := fx.svc.ResolveContent(testCtx(t), content)
			if err != nil {
				t.Fatal(err)
			}
			if noTarget {
				if !result.Failed || result.Reclaimed != 0 || after.Segments[0] != before.Segments[0] || zoneFileSize(t, fx.mountPoint, 0) != 8192 {
					t.Errorf("no target must preserve source: %+v %+v", result, after)
				}
				candidates, available, err := fx.svc.DeepGCCandidates(testCtx(t), 50)
				if err != nil || !available || candidates.CandidateZones != 1 {
					t.Fatalf("source orphan disappeared: %+v %v", candidates, err)
				}
			} else if result.Failed || result.Reclaimed != 1 || after.Segments[0].Zone == 0 || zoneFileSize(t, fx.mountPoint, 0) != 0 {
				t.Errorf("source migration: result=%+v location=%+v size=%d", result, after, zoneFileSize(t, fx.mountPoint, 0))
			}
			var got bytes.Buffer
			if err := WriteContent(&got, after); err != nil || !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Fatalf("content changed: %v", err)
			}
		})
	}
}

func TestReregisterPreservesLiveAndTrashIdentity(t *testing.T) {
	for _, trash := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "trash"}[trash], func(t *testing.T) {
			fx := newFixture(t)
			content := seedCommittedContent(t, fx, "registered", [][3]uint64{{0, 0, 4096}})
			file := seedLiveFileFor(t, fx, testOwnerID, "kept.bin", content)
			writeZoneBytes(t, fx.mountPoint, 1, 0, 4096) // 真正无账本的孤儿仍应回收。
			if trash {
				if err := fx.files.Delete(testCtx(t), testOwnerID, file); err != nil {
					t.Fatal(err)
				}
			}
			old, derr := fx.svc.Devices.GetDevice(testCtx(t), fx.deviceRowID)
			if derr != nil {
				t.Fatal(derr)
			}
			if derr := fx.svc.Devices.UnregisterDevice(testCtx(t), old.ID); derr != nil {
				t.Fatal(derr)
			}
			if _, _, available, err := fx.svc.ResolveContent(testCtx(t), content); err != nil || available {
				t.Fatalf("unregistered availability=%v err=%v", available, err)
			}
			again, derr := fx.svc.Devices.RegisterDevice(testCtx(t), devices.RegisterParams{DeviceID: old.DeviceID, DevicePath: old.DevicePath})
			if derr != nil {
				t.Fatal(derr)
			}
			if again.ID != old.ID {
				t.Errorf("same hardware changed identity: %s -> %s", old.ID, again.ID)
			}
			result, err := fx.svc.RunDeepGC(testCtx(t), 50, 4, nil)
			if err != nil {
				t.Fatal(err)
			}
			loc, found, available, err := fx.svc.ResolveContent(testCtx(t), content)
			if err != nil || !found || !available || zoneFileSize(t, fx.mountPoint, 0) != 4096 {
				t.Fatalf("live bytes lost: result=%+v found=%v available=%v err=%v", result, found, available, err)
			}
			if result.Failed || result.Reclaimed != 1 || zoneFileSize(t, fx.mountPoint, 1) != 0 {
				t.Fatalf("true orphan not reclaimed: %+v", result)
			}
			var b bytes.Buffer
			if err := WriteContent(&b, loc); err != nil || b.Len() != 4096 {
				t.Fatalf("read after reregister: %v", err)
			}
		})
	}
}

func TestSegmentReaderContextCancellationClosesSection(t *testing.T) {
	mount := newSyntheticMount(t, 1)
	segs := writeTestContent(t, mount, []byte("abcdef"), 4096)
	ctx, cancel := context.WithCancel(context.Background())
	r := NewSegmentReaderContext(ctx, mount, segs, 6)
	defer r.Close()
	p := make([]byte, 2)
	if n, err := r.Read(p); n != 2 || err != nil {
		t.Fatalf("first read: %d %v", n, err)
	}
	cancel()
	if _, err := r.Read(p); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
	if r.cur != nil {
		t.Fatal("canceled read retained section")
	}
	if _, err := r.Seek(0, io.SeekStart); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled seek: %v", err)
	}
	canceled := NewSegmentReaderContext(ctx, "does-not-exist", []Segment{{Length: 4}}, 4)
	defer canceled.Close()
	if _, err := canceled.Read(p); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled before open: %v", err)
	}
}

func TestSegmentReaderShortNonemptySection(t *testing.T) {
	mount := newSyntheticMount(t, 1)
	if err := os.WriteFile(filepath.Join(mount, "seq", "0"), []byte("ab"), 0600); err != nil {
		t.Fatal(err)
	}
	r := NewSegmentReaderContext(context.Background(), mount, []Segment{{Length: 4}}, 4)
	defer r.Close()
	p := make([]byte, 4)
	n, err := r.Read(p)
	if n != 2 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("partial first read: %d %v", n, err)
	}
	n, err = r.Read(p)
	if n != 0 || !errors.Is(err, io.ErrUnexpectedEOF) || r.cur != nil {
		t.Fatalf("short tail: %d %v", n, err)
	}
	r.Close()
	if _, err := r.Read(p); err == nil {
		t.Fatal("closed reader reopened section")
	}
}
