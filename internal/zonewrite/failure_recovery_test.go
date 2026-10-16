package zonewrite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"zonevault/internal/uploadcache"
)

// failureUpload 使用生产所有权入口，避免裸 fixture 入队掩盖预算交接错误。
func failureUpload(t *testing.T, fx *fixture, name string, body []byte) string {
	t.Helper()
	u, ok := fx.uc.BeginUpload(uint64(len(body)))
	if !ok {
		t.Fatal("cache admission failed")
	}
	defer u.Close()
	sha, _, _, err := u.Stage(bytes.NewReader(body), uint64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if err := u.Commit(testCtx(t), uploadcache.Task{UserID: testOwnerID, SHA256: sha, Path: "/" + name}); err != nil {
		t.Fatal(err)
	}
	return sha
}

func failureConsume(t *testing.T, fx *fixture) {
	t.Helper()
	if processed, err := fx.svc.ConsumeOne(testCtx(t)); err != nil || !processed {
		t.Fatalf("consume: processed=%v err=%v", processed, err)
	}
}

// failureRead 检查完整读取的长度和 SHA-256，SQL 中的哈希不是读回证据。
func failureRead(t *testing.T, fx *fixture, id uuid.UUID, want []byte) {
	t.Helper()
	loc, found, available, err := fx.svc.ResolveContent(testCtx(t), id)
	if err != nil || !found || !available {
		t.Fatalf("resolve: found=%v available=%v err=%v", found, available, err)
	}
	var got bytes.Buffer
	if err := WriteContent(&got, loc); err != nil {
		t.Fatalf("read %s: %v (got %d, want %d bytes)", id, err, got.Len(), len(want))
	}
	if got.Len() != len(want) || sha256.Sum256(got.Bytes()) != sha256.Sum256(want) {
		t.Fatalf("content mismatch: bytes=%d/%d SHA256=%x/%x", got.Len(), len(want), sha256.Sum256(got.Bytes()), sha256.Sum256(want))
	}
	t.Logf("content verified: bytes=%d sha256=%x", got.Len(), sha256.Sum256(got.Bytes()))
}

func failureTrigger(t *testing.T, fx *fixture, suffix, clause string) func() {
	t.Helper()
	name := fx.prefix + "fault_" + suffix
	if _, err := fx.db.ExecContext(testCtx(t), "CREATE TRIGGER "+name+" "+clause+" BEGIN SELECT RAISE(FAIL, 'M07 injected SQL failure'); END"); err != nil {
		t.Fatal(err)
	}
	drop := func() {
		if _, err := fx.db.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS "+name); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(drop)
	return drop
}

func failureEmptyQueue(t *testing.T, fx *fixture) {
	t.Helper()
	count, size, err := fx.uc.QueueStats(testCtx(t))
	if err != nil || count != 0 || size != 0 || fx.uc.Remaining() != fx.uc.MaxBytes {
		t.Fatalf("queue/cache: count=%d size=%d remaining=%d/%d err=%v", count, size, fx.uc.Remaining(), fx.uc.MaxBytes, err)
	}
	var pending int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM "+fx.prefix+"zone_contents WHERE status='pending'").Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending=%d err=%v", pending, err)
	}
}

func TestFailureCommitRetryRecovers(t *testing.T) {
	for _, body := range [][]byte{nil, bytes.Repeat([]byte{0x41}, 4097)} {
		t.Run(fmt.Sprint(len(body)), func(t *testing.T) {
			fx := newFixture(t)
			failureUpload(t, fx, "retry.bin", body)
			drop := failureTrigger(t, fx, "commit", "BEFORE UPDATE OF status ON "+fx.prefix+"zone_contents WHEN NEW.status='committed'")
			if processed, err := fx.svc.ConsumeOne(testCtx(t)); err == nil || processed || !strings.Contains(err.Error(), "M07 injected") {
				t.Fatalf("expected commit failure: processed=%v err=%v", processed, err)
			}
			drop()
			// 保留生产队列及唯一索引，故障解除后直接执行下一轮，不手工删除 pending。
			failureConsume(t, fx)
			n := mustGetByName(t, fx, testOwnerID, "retry.bin")
			failureRead(t, fx, *n.ContentID, body)
			failureEmptyQueue(t, fx)
		})
	}
}

func TestFailureCleanupThenRestartPreservesPublishedContent(t *testing.T) {
	for _, trash := range []bool{false, true} {
		t.Run(fmt.Sprintf("later-trash-%v", trash), func(t *testing.T) {
			fx := newFixture(t)
			setZoneSizeBytes(t, fx, 8192)
			baseline := bytes.Repeat([]byte{0x11}, 4097)
			failureUpload(t, fx, "baseline.bin", baseline)
			failureConsume(t, fx)
			old := mustGetByName(t, fx, testOwnerID, "baseline.bin")
			if err := fx.files.Delete(testCtx(t), testOwnerID, old.ID); err != nil {
				t.Fatal(err)
			}
			bad := bytes.Repeat([]byte{0x22}, 4097)
			sha := failureUpload(t, fx, "broken.bin", bad)
			// 在独立缓存内模拟已入队源的损坏，使真实写路径走哈希失败及回滚。
			if err := os.WriteFile(fx.uc.Path(sha, testOwnerID), bytes.Repeat([]byte{0x33}, len(bad)), 0600); err != nil {
				t.Fatal(err)
			}
			drop := failureTrigger(t, fx, "delete", "BEFORE DELETE ON "+fx.prefix+"zone_content_segments")
			failureConsume(t, fx)
			drop()
			good := bytes.Repeat([]byte{0x44}, 4097)
			failureUpload(t, fx, "later.bin", good)
			failureConsume(t, fx)
			later := mustGetByName(t, fx, testOwnerID, "later.bin")
			if trash {
				if err := fx.files.Delete(testCtx(t), testOwnerID, later.ID); err != nil {
					t.Fatal(err)
				}
			}
			failureRead(t, fx, *later.ContentID, good)
			if err := fx.uc.Reconcile(testCtx(t)); err != nil {
				t.Fatal(err)
			}
			if err := fx.svc.Reconcile(testCtx(t)); err != nil {
				t.Fatal(err)
			}
			if err := fx.files.LoadAll(testCtx(t)); err != nil {
				t.Fatal(err)
			}
			failureRead(t, fx, *old.ContentID, baseline)
			failureRead(t, fx, *later.ContentID, good)
			failureEmptyQueue(t, fx)
		})
	}
}

// 历史版本可到达的旧 pending 与新 committed 共区状态单独保留，避免运行期
// 恢复修复掩盖启动 Reset 保护的回归；生产可达路径由上面的原始复现负责。
func TestFailureLegacyPendingDoesNotResetLiveZone(t *testing.T) {
	for _, trash := range []bool{false, true} {
		t.Run(fmt.Sprintf("trash-%v", trash), func(t *testing.T) {
			fx := newFixture(t)
			body := bytes.Repeat([]byte{0x61}, 4097)
			failureUpload(t, fx, "live.bin", body)
			failureConsume(t, fx)
			n := mustGetByName(t, fx, testOwnerID, "live.bin")
			if trash {
				if err := fx.files.Delete(testCtx(t), testOwnerID, n.ID); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := fx.svc.resolve()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cfg.insertPendingContent(testCtx(t), strings.Repeat("b", 64), 4097, fx.deviceRowID, []Segment{{Zone: 0, Length: 4097}}); err != nil {
				t.Fatal(err)
			}
			if err := fx.svc.Reconcile(testCtx(t)); err != nil {
				t.Fatal(err)
			}
			failureRead(t, fx, *n.ContentID, body)
			failureEmptyQueue(t, fx)
		})
	}
}

func TestFailurePartialIntentRetriesWithoutResettingExistingData(t *testing.T) {
	for _, clause := range []string{"content", "first-segment", "second-segment"} {
		t.Run(clause, func(t *testing.T) {
			fx := newFixture(t)
			setZoneSizeBytes(t, fx, 8192)
			baseline := bytes.Repeat([]byte{0x19}, 1)
			failureUpload(t, fx, "live.bin", baseline)
			failureConsume(t, fx)
			n := mustGetByName(t, fx, testOwnerID, "live.bin")
			body := bytes.Repeat([]byte{0x39}, 8193)
			failureUpload(t, fx, "retry.bin", body)
			when := "BEFORE INSERT ON " + fx.prefix + "zone_contents"
			if clause != "content" {
				order := 0
				if clause == "second-segment" {
					order = 1
				}
				when = fmt.Sprintf("BEFORE INSERT ON %szone_content_segments WHEN NEW.segment_order=%d", fx.prefix, order)
			}
			drop := failureTrigger(t, fx, "insert", when)
			if processed, err := fx.svc.ConsumeOne(testCtx(t)); err == nil || processed {
				t.Fatalf("processed=%v err=%v", processed, err)
			}
			failureRead(t, fx, *n.ContentID, baseline)
			drop()
			failureConsume(t, fx)
			failureRead(t, fx, *n.ContentID, baseline)
			later := mustGetByName(t, fx, testOwnerID, "retry.bin")
			failureRead(t, fx, *later.ContentID, body)
			failureEmptyQueue(t, fx)
		})
	}
}

func TestFailureRollbackCheckErrorPreservesBytesAndIntent(t *testing.T) {
	fx := newFixture(t)
	body := bytes.Repeat([]byte{0x71}, 4097)
	failureUpload(t, fx, "retry.bin", body)
	drop := failureTrigger(t, fx, "commit", "BEFORE UPDATE OF status ON "+fx.prefix+"zone_contents")
	if _, err := fx.svc.ConsumeOne(testCtx(t)); err == nil {
		t.Fatal("expected commit failure")
	}
	drop()
	cfg, err := fx.svc.resolve()
	if err != nil {
		t.Fatal(err)
	}
	var id uuid.UUID
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT id FROM "+fx.prefix+"zone_contents WHERE status='pending'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	segs, err := cfg.segmentsOf(testCtx(t), id)
	if err != nil {
		t.Fatal(err)
	}
	// 保持实际账本完整，只让核对查询指向不存在的表，模拟查询失败。
	cfg.zoneContentSegmentsTable = "missing_failure_segments"
	if err := cfg.rollbackSegments(testCtx(t), id, fx.mountPoint, segs); err == nil {
		t.Fatal("expected reference check failure")
	}
	got, err := os.ReadFile(fx.mountPoint + "/seq/0")
	if err != nil || len(got) != 8192 || !bytes.Equal(got[:len(body)], body) {
		t.Fatalf("bytes changed: len=%d err=%v", len(got), err)
	}
	failureConsume(t, fx)
	failureEmptyQueue(t, fx)
}

func TestFailureTruncatedCacheIsRejectedAfterReconcile(t *testing.T) {
	fx := newFixture(t)
	body := bytes.Repeat([]byte{0x41}, 4097)
	failureUpload(t, fx, "baseline.bin", body)
	failureConsume(t, fx)
	base := mustGetByName(t, fx, testOwnerID, "baseline.bin")
	sha := failureUpload(t, fx, "truncated.bin", bytes.Repeat([]byte{0x42}, 8193))
	if err := os.Truncate(fx.uc.Path(sha, testOwnerID), 17); err != nil {
		t.Fatal(err)
	}
	if err := fx.uc.Reconcile(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	// 现行启动对账按声明大小计费，不检查缓存完整性；消费时必须拒绝短源。
	if fx.uc.Remaining() != fx.uc.MaxBytes-8193 {
		t.Fatal("declared cache accounting changed")
	}
	t.Log("M10: actual cache=17 bytes, declared/charged=8193 bytes; Reconcile is not a content verifier")
	failureConsume(t, fx)
	failureRead(t, fx, *base.ContentID, body)
	var n int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT count(*) FROM "+fx.prefix+"files WHERE name='truncated.bin'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("truncated publication: %d %v", n, err)
	}
	failureEmptyQueue(t, fx)
}

func TestFailureFullZonesRetainQueueAndCache(t *testing.T) {
	fx := newFixture(t)
	setZoneSizeBytes(t, fx, 8192)
	body := bytes.Repeat([]byte{0x59}, 32768)
	failureUpload(t, fx, "full.bin", body)
	failureConsume(t, fx)
	base := mustGetByName(t, fx, testOwnerID, "full.bin")
	sha := failureUpload(t, fx, "waiting.bin", []byte("wait"))
	if processed, err := fx.svc.ConsumeOne(testCtx(t)); err != nil || processed {
		t.Fatalf("processed=%v err=%v", processed, err)
	}
	n, size, err := fx.uc.QueueStats(testCtx(t))
	if err != nil || n != 1 || size != 4 || fx.uc.Remaining() != fx.uc.MaxBytes-4 {
		t.Fatalf("queue=%d bytes=%d err=%v", n, size, err)
	}
	if b, err := os.ReadFile(fx.uc.Path(sha, testOwnerID)); err != nil || string(b) != "wait" {
		t.Fatal("queue cache lost", err)
	}
	failureRead(t, fx, *base.ContentID, body)
	if err := fx.files.Delete(testCtx(t), testOwnerID, base.ID); err != nil {
		t.Fatal(err)
	}
	if err := fx.files.EmptyTrash(testCtx(t), testOwnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.svc.RunShallowGC(testCtx(t), nil); err != nil {
		t.Fatal(err)
	}
	failureConsume(t, fx)
	later := mustGetByName(t, fx, testOwnerID, "waiting.bin")
	failureRead(t, fx, *later.ContentID, []byte("wait"))
	failureEmptyQueue(t, fx)
}

func TestFailureGCPositionSQLPreservesActiveAndTrash(t *testing.T) {
	fx := newFixture(t)
	setZoneSizeBytes(t, fx, 32768)
	active, trash := bytes.Repeat([]byte{0x65}, 4097), bytes.Repeat([]byte{0x66}, 5003)
	failureUpload(t, fx, "active.bin", active)
	failureConsume(t, fx)
	a := mustGetByName(t, fx, testOwnerID, "active.bin")
	failureUpload(t, fx, "trash.bin", trash)
	failureConsume(t, fx)
	b := mustGetByName(t, fx, testOwnerID, "trash.bin")
	if err := fx.files.Delete(testCtx(t), testOwnerID, b.ID); err != nil {
		t.Fatal(err)
	}
	markZoneFull(t, fx, 0, 32768)
	drop := failureTrigger(t, fx, "switch", "BEFORE UPDATE OF zone ON "+fx.prefix+"zone_content_segments")
	result, err := fx.svc.RunDeepGC(testCtx(t), 99, 1, nil)
	if err != nil || !result.Failed || result.Reclaimed != 0 {
		t.Fatalf("GC=%+v err=%v", result, err)
	}
	if zoneFileSize(t, fx.mountPoint, 0) != 32768 {
		t.Fatal("source reset despite failed location commit")
	}
	failureRead(t, fx, *a.ContentID, active)
	failureRead(t, fx, *b.ContentID, trash)
	drop()
	if err := fx.svc.Reconcile(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	result, err = fx.svc.RunDeepGC(testCtx(t), 99, 4, nil)
	if err != nil || result.Failed {
		t.Fatalf("GC retry=%+v err=%v", result, err)
	}
	failureRead(t, fx, *a.ContentID, active)
	failureRead(t, fx, *b.ContentID, trash)
}
