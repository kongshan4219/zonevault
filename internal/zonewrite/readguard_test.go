package zonewrite

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func waitForGCReaderBarrier(t *testing.T, s *Service) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		s.contentReads.mu.Lock()
		waiting := s.contentReads.waiting > 0
		s.contentReads.mu.Unlock()
		if waiting {
			return
		}
		select {
		case <-deadline:
			t.Fatal("GC did not wait for content reader")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestContentReadGuardPrioritizesGCAndCancelsWait(t *testing.T) {
	s := &Service{}
	release, err := s.AcquireContentRead(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	gcAcquired := make(chan func(), 1)
	ctx, cancel := context.WithCancel(testCtx(t))
	defer cancel()
	go func() {
		unlock, err := s.contentReads.acquire(ctx, true)
		if err == nil {
			gcAcquired <- unlock
		}
	}()
	waitForGCReaderBarrier(t, s)
	later, stop := context.WithTimeout(testCtx(t), 30*time.Millisecond)
	defer stop()
	if unlock, err := s.AcquireContentRead(later); !errors.Is(err, context.DeadlineExceeded) {
		if unlock != nil {
			unlock()
		}
		t.Fatalf("later reader bypassed waiting GC: %v", err)
	}
	release()
	var unlockGC func()
	select {
	case unlockGC = <-gcAcquired:
	case <-time.After(3 * time.Second):
		t.Fatal("GC did not acquire after reader released")
	}
	defer unlockGC()
	canceled, abort := context.WithCancel(testCtx(t))
	abort()
	if _, err := s.AcquireContentRead(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read wait = %v", err)
	}
	unlockGC()
	next, err := s.AcquireContentRead(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	next()
}

func TestShallowGCWaitsForReaderWithoutBlockingUploads(t *testing.T) {
	fx := newFixture(t)
	dead := seedCommittedContent(t, fx, "dead", [][3]uint64{{0, 0, 4096}})
	uploadOne(t, fx, "new.txt", "GC 等待时仍可正常追加写入")
	release, err := fx.svc.AcquireContentRead(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(testCtx(t), 10*time.Second)
	defer cancel()
	go func() { _, err := fx.svc.RunShallowGC(ctx, nil); done <- err }()
	waitForGCReaderBarrier(t, fx.svc)
	if !fx.svc.GCInProgress() {
		t.Fatal("waiting GC must count as running")
	}
	if _, err := fx.svc.RunShallowGC(ctx, nil); !errors.Is(err, ErrGCAlreadyRunning) {
		t.Fatalf("second GC = %v", err)
	}
	if processed, err := fx.svc.ConsumeOne(ctx); err != nil || !processed {
		t.Fatalf("upload during waiting GC: processed=%v err=%v", processed, err)
	}
	assertZoneContentsCount(t, fx, dead, 1)
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertZoneContentsCount(t, fx, dead, 0)
}

func TestDeepGCMovesContentOnlyAfterProtectedRead(t *testing.T) {
	fx := newFixture(t)
	setZoneSizeBytes(t, fx, 16384)
	content := seedCommittedContent(t, fx, "live", [][3]uint64{{0, 0, 4096}})
	seedLiveFileFor(t, fx, testOwnerID, "live.bin", content)
	markZoneFull(t, fx, 0, 16384)
	release, err := fx.svc.AcquireContentRead(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	before, _, _, err := fx.svc.ResolveContent(testCtx(t), content)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(testCtx(t), 10*time.Second)
	defer cancel()
	go func() { _, err := fx.svc.RunDeepGC(ctx, 50, 1, nil); done <- err }()
	waitForGCReaderBarrier(t, fx.svc)
	var original bytes.Buffer
	if err := WriteContentContext(ctx, &original, before); err != nil {
		t.Fatal(err)
	}
	if size := zoneFileSize(t, fx.mountPoint, 0); size != 16384 {
		t.Fatalf("GC reset protected zone: size=%d", size)
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	afterRelease, err := fx.svc.AcquireContentRead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer afterRelease()
	after, found, available, err := fx.svc.ResolveContent(ctx, content)
	if err != nil || !found || !available || after.Segments[0].Zone == before.Segments[0].Zone {
		t.Fatalf("new location = %+v, %v", after, err)
	}
	var moved bytes.Buffer
	if err := WriteContentContext(ctx, &moved, after); err != nil || !bytes.Equal(moved.Bytes(), original.Bytes()) {
		t.Fatalf("migrated read = %d bytes, %v", moved.Len(), err)
	}
}

func TestCanceledGCWaitReleasesRunningFlagAndReaderBarrier(t *testing.T) {
	s := &Service{}
	release, _ := s.AcquireContentRead(testCtx(t))
	defer release()
	ctx, cancel := context.WithCancel(testCtx(t))
	done := make(chan error, 1)
	go func() { _, err := s.RunShallowGC(ctx, nil); done <- err }()
	waitForGCReaderBarrier(t, s)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || s.GCInProgress() {
		t.Fatalf("GC cancel = %v; running=%v", err, s.GCInProgress())
	}
	next, err := s.AcquireContentRead(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	next()
}
