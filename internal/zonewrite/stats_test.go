package zonewrite

import (
	"strings"
	"testing"

	"zonevault/internal/idgen"
)

func TestContentStatsOnEmptyFixture(t *testing.T) {
	fx := newFixture(t)
	count, bytes, err := fx.svc.ContentStats(testCtx(t))
	if err != nil {
		t.Fatalf("ContentStats: %v", err)
	}
	if count != 0 || bytes != 0 {
		t.Fatalf("ContentStats = (%d, %d), want (0, 0) on an empty fixture", count, bytes)
	}
}

func TestContentStatsCountsOnlyCommittedContent(t *testing.T) {
	fx := newFixture(t)
	ctx := testCtx(t)

	first := "第一份真实写入的内容"
	second := "第二份，长度不一样一些"
	uploadOne(t, fx, "a.txt", first)
	if _, err := fx.svc.ConsumeOne(ctx); err != nil {
		t.Fatalf("ConsumeOne first: %v", err)
	}
	uploadOne(t, fx, "b.txt", second)
	if _, err := fx.svc.ConsumeOne(ctx); err != nil {
		t.Fatalf("ConsumeOne second: %v", err)
	}

	// 额外插一行 pending 的 zone_contents(崩溃/写入中途残留的形状),
	// ContentStats 只统计 committed,这一行不应该被计入。
	pendingSHA256 := strings.Repeat("0", 64)
	pendingID := idgen.New()
	if _, err := fx.db.ExecContext(ctx,
		"INSERT INTO `"+fx.prefix+"zone_contents` (id, sha256, size_bytes, device_id, status, created_at)"+
			" VALUES (?, ?, ?, ?, 'pending', ?)",
		pendingID[:], pendingSHA256, 999, fx.deviceRowID[:], fx.now); err != nil {
		t.Fatalf("insert pending zone_contents row: %v", err)
	}

	count, bytes, err := fx.svc.ContentStats(ctx)
	if err != nil {
		t.Fatalf("ContentStats: %v", err)
	}
	wantBytes := uint64(len(first) + len(second))
	if count != 2 || bytes != wantBytes {
		t.Fatalf("ContentStats = (%d, %d), want (2, %d); pending row must not be counted", count, bytes, wantBytes)
	}
}
