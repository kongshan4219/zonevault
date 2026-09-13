package zonewrite

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"zonevault/internal/files"
	"zonevault/internal/idgen"
	"zonevault/internal/uploadcache"
)

func TestConsumeOneReturnsFalseOnEmptyQueue(t *testing.T) {
	fx := newFixture(t)
	processed, err := fx.svc.ConsumeOne(testCtx(t))
	if err != nil {
		t.Fatalf("ConsumeOne: %v", err)
	}
	if processed {
		t.Fatalf("processed = true, want false on an empty queue")
	}
}

func TestConsumeOneWritesNewContentAndCommitsFile(t *testing.T) {
	fx := newFixture(t)
	content := "第一次真正写进 zone 的内容"
	uploadOne(t, fx, "笔记.txt", content)

	processed, err := fx.svc.ConsumeOne(testCtx(t))
	if err != nil {
		t.Fatalf("ConsumeOne: %v", err)
	}
	if !processed {
		t.Fatalf("processed = false, want true")
	}

	node := mustGetByName(t, fx, testOwnerID, "笔记.txt")
	if node.ContentID == nil {
		t.Fatalf("node = %+v, want a ContentID", node)
	}

	loc, found, ok, err := fx.svc.ResolveContent(testCtx(t), *node.ContentID)
	if err != nil || !found || !ok {
		t.Fatalf("ResolveContent: found=%v ok=%v err=%v", found, ok, err)
	}
	var buf bytes.Buffer
	if err := WriteContent(&buf, loc); err != nil {
		t.Fatalf("WriteContent: %v", err)
	}
	if buf.String() != content {
		t.Fatalf("written content = %q, want %q", buf.String(), content)
	}

	// upload_tasks 行和缓存文件都应该被消费掉。
	var taskCount int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+fx.prefix+"upload_tasks`").Scan(&taskCount); err != nil {
		t.Fatalf("count upload_tasks: %v", err)
	}
	if taskCount != 0 {
		t.Errorf("upload_tasks rows = %d, want 0 after consuming", taskCount)
	}
	if _, err := os.Stat(fx.uc.Path(sha256Sum(content), testOwnerID)); !os.IsNotExist(err) {
		t.Errorf("cache file still exists after consuming: err = %v", err)
	}
}

// TestConsumeOneCommitsZeroByteContentWithoutTouchingDevice 覆盖 2026-09-13
// 真机定位到的 bug:0 字节文件(比如 .nojekyll/.hugo_build.lock 这类静态
// 站点生成器的标准空占位文件)上传后,旧逻辑必现写入失败——分配器把 0 字节
// 硬凑成 1 字节,又从本来就是 0 字节的缓存文件里读这 1 字节,必然 EOF。
// 修复后 0 字节内容应该完全不碰真实 zone,直接提交成功。
func TestConsumeOneCommitsZeroByteContentWithoutTouchingDevice(t *testing.T) {
	fx := newFixture(t)
	sum := sha256Sum("")
	if err := os.WriteFile(fx.uc.Path(sum, testOwnerID), nil, 0o644); err != nil {
		t.Fatalf("seed empty cache file: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{UserID: testOwnerID, SHA256: sum, Path: "/.nojekyll", SizeBytes: 0}); err != nil {
		t.Fatalf("InsertTask: %v", err)
	}

	processed, err := fx.svc.ConsumeOne(testCtx(t))
	if err != nil {
		t.Fatalf("ConsumeOne: %v", err)
	}
	if !processed {
		t.Fatalf("processed = false, want true")
	}

	node := mustGetByName(t, fx, testOwnerID, ".nojekyll")
	if node.ContentID == nil {
		t.Fatalf("node = %+v, want a ContentID", node)
	}

	loc, found, ok, err := fx.svc.ResolveContent(testCtx(t), *node.ContentID)
	if err != nil || !found || !ok {
		t.Fatalf("ResolveContent: found=%v ok=%v err=%v", found, ok, err)
	}
	if loc.TotalLength != 0 {
		t.Fatalf("TotalLength = %d, want 0", loc.TotalLength)
	}
	var buf bytes.Buffer
	if err := WriteContent(&buf, loc); err != nil {
		t.Fatalf("WriteContent: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("downloaded %d bytes, want 0", buf.Len())
	}

	// 不该真的分配/写过任何 zone:全部合成 zone 文件大小仍是 0。
	for i := 0; i < 4; i++ {
		info, statErr := os.Stat(filepath.Join(fx.mountPoint, "seq", strconv.Itoa(i)))
		if statErr != nil {
			t.Fatalf("stat zone %d: %v", i, statErr)
		}
		if info.Size() != 0 {
			t.Errorf("zone %d size = %d, want 0 (empty-content upload must not touch real zones)", i, info.Size())
		}
	}
}

// TestConsumeOneDedupsZeroByteContentAcrossFiles 确认 0 字节内容依然走既有
// 的去重路径:两个不同路径的空文件应该共享同一行 zone_contents。
func TestConsumeOneDedupsZeroByteContentAcrossFiles(t *testing.T) {
	fx := newFixture(t)
	sum := sha256Sum("")
	if err := os.WriteFile(fx.uc.Path(sum, testOwnerID), nil, 0o644); err != nil {
		t.Fatalf("seed empty cache file: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{UserID: testOwnerID, SHA256: sum, Path: "/a.lock", SizeBytes: 0}); err != nil {
		t.Fatalf("InsertTask a: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{UserID: testOwnerID, SHA256: sum, Path: "/b.lock", SizeBytes: 0}); err != nil {
		t.Fatalf("InsertTask b: %v", err)
	}

	for i := 0; i < 2; i++ {
		processed, err := fx.svc.ConsumeOne(testCtx(t))
		if err != nil || !processed {
			t.Fatalf("ConsumeOne #%d: processed=%v err=%v", i, processed, err)
		}
	}

	a := mustGetByName(t, fx, testOwnerID, "a.lock")
	b := mustGetByName(t, fx, testOwnerID, "b.lock")
	if a.ContentID == nil || b.ContentID == nil || *a.ContentID != *b.ContentID {
		t.Fatalf("a.ContentID=%v b.ContentID=%v, want the same content id (dedup)", a.ContentID, b.ContentID)
	}
	var contentRows int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+fx.prefix+"zone_contents`").Scan(&contentRows); err != nil {
		t.Fatalf("count zone_contents: %v", err)
	}
	if contentRows != 1 {
		t.Errorf("zone_contents rows = %d, want 1", contentRows)
	}
}

// TestConsumeOneKeepsSharedCacheFileUntilLastSiblingProcessed 覆盖 2026-09-13
// 真机定位到的第二个 bug:多个 upload_tasks 行共享同一份 (sha256, user_id)
// 缓存文件时,旧逻辑不管一行处理成功还是失败,处理完就删共享缓存——第一行
// 写入失败后,后面共享同一份内容的任务再处理到时开不到源文件("no such
// file or directory")。用一个比 SizeBytes 短的缓存文件制造确定性的写入
// 失败(和真实的"读源内容 EOF"是同一种失败,不需要真实设备也能复现)。
func TestConsumeOneKeepsSharedCacheFileUntilLastSiblingProcessed(t *testing.T) {
	fx := newFixture(t)
	content := "这段内容会在写入时人为造成读取失败"
	sum := sha256Sum(content)
	short := []byte(content)[:len(content)-5]
	cachePath := fx.uc.Path(sum, testOwnerID)
	if err := os.WriteFile(cachePath, short, 0o644); err != nil {
		t.Fatalf("seed truncated cache file: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{UserID: testOwnerID, SHA256: sum, Path: "/a.txt", SizeBytes: uint64(len(content))}); err != nil {
		t.Fatalf("InsertTask a: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{UserID: testOwnerID, SHA256: sum, Path: "/b.txt", SizeBytes: uint64(len(content))}); err != nil {
		t.Fatalf("InsertTask b: %v", err)
	}

	// 第一行:写入必然失败(缓存文件比声明的 size 短),但因为第二行还在
	// 排队共享同一份缓存,cleanupTask 不应该删掉这份缓存文件。
	processed, err := fx.svc.ConsumeOne(testCtx(t))
	if err != nil {
		t.Fatalf("ConsumeOne #1: %v", err)
	}
	if !processed {
		t.Fatalf("processed #1 = false, want true (failed task should still be drained, not stuck)")
	}
	if _, statErr := os.Stat(cachePath); statErr != nil {
		t.Fatalf("cache file removed after first failure while a sibling task still queued: %v", statErr)
	}

	// 第二行:同样的缓存文件、同样会失败,但这次是最后一个引用者,处理完
	// 之后缓存文件应该被真的删掉——确认修复没有反过来变成"永远不删"。
	processed, err = fx.svc.ConsumeOne(testCtx(t))
	if err != nil {
		t.Fatalf("ConsumeOne #2: %v", err)
	}
	if !processed {
		t.Fatalf("processed #2 = false, want true")
	}
	if _, statErr := os.Stat(cachePath); !os.IsNotExist(statErr) {
		t.Fatalf("cache file still present after the last sibling task was processed: err = %v", statErr)
	}
}

func TestConsumeOneDedupsAcrossUsers(t *testing.T) {
	fx := newFixture(t)
	content := "两个用户都传了同一份内容"
	sum := sha256Sum(content)

	if err := os.WriteFile(fx.uc.Path(sum, testOwnerID), []byte(content), 0o644); err != nil {
		t.Fatalf("seed cache for owner 1: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{UserID: testOwnerID, SHA256: sum, Path: "/a.txt", SizeBytes: uint64(len(content))}); err != nil {
		t.Fatalf("InsertTask owner 1: %v", err)
	}

	if err := os.WriteFile(fx.uc.Path(sum, testOwnerID2), []byte(content), 0o644); err != nil {
		t.Fatalf("seed cache for owner 2: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{UserID: testOwnerID2, SHA256: sum, Path: "/b.txt", SizeBytes: uint64(len(content))}); err != nil {
		t.Fatalf("InsertTask owner 2: %v", err)
	}

	for i := 0; i < 2; i++ {
		processed, err := fx.svc.ConsumeOne(testCtx(t))
		if err != nil || !processed {
			t.Fatalf("ConsumeOne #%d: processed=%v err=%v", i, processed, err)
		}
	}

	first := mustGetByName(t, fx, testOwnerID, "a.txt")
	second := mustGetByName(t, fx, testOwnerID2, "b.txt")
	if first.ContentID == nil || second.ContentID == nil || *first.ContentID != *second.ContentID {
		t.Fatalf("first.ContentID=%v second.ContentID=%v, want the same content id (cross-user dedup)", first.ContentID, second.ContentID)
	}

	var contentRows int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+fx.prefix+"zone_contents`").Scan(&contentRows); err != nil {
		t.Fatalf("count zone_contents: %v", err)
	}
	if contentRows != 1 {
		t.Errorf("zone_contents rows = %d, want 1", contentRows)
	}
}

func TestConsumeOneSkipsWhenZeroActiveDevices(t *testing.T) {
	fx := newFixture(t)
	// 删掉 newFixture 预先登记的那台设备,模拟"没有任何已登记设备"。
	if _, err := fx.db.ExecContext(testCtx(t), "DELETE FROM `"+fx.prefix+"devices`"); err != nil {
		t.Fatalf("delete devices: %v", err)
	}
	uploadOne(t, fx, "没有设备可写.txt", "内容")

	processed, err := fx.svc.ConsumeOne(testCtx(t))
	if err != nil {
		t.Fatalf("ConsumeOne: %v", err)
	}
	if processed {
		t.Fatalf("processed = true, want false (no eligible device)")
	}
	var taskCount int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+fx.prefix+"upload_tasks`").Scan(&taskCount); err != nil {
		t.Fatalf("count upload_tasks: %v", err)
	}
	if taskCount != 1 {
		t.Errorf("upload_tasks rows = %d, want 1 (task stays queued, not dropped)", taskCount)
	}
}

// addSecondOkDevice 在 fx 的合成 sysfs/mounts 树里追加第二台 host-managed
// 设备(sdb),登记进它的 devices 表,让同一个 Storage 探测能看到两台都是
// status=ok——用来覆盖"唯一可写设备"判定里"多于 1 个"的分支。
func addSecondOkDevice(t *testing.T, fx *fixture) {
	t.Helper()
	writeFakeDevice(t, fx.deviceScanner.SysBlockRoot, fakeDevice{
		name: "sdb", zoned: "host-managed", size: "27344764928",
		model: "TEST-HMSMR-2", vendor: "ATA", serial: "TESTSERIAL2",
		deviceWWID:   "naa.testdevice-second",
		nrZones:      "4",
		chunkSectors: "524288", maxOpenZones: "128", logicalBlock: "4096",
	})
	mount2 := diskTempDir(t)
	seqDir := filepath.Join(mount2, "seq")
	if err := os.MkdirAll(seqDir, 0o755); err != nil {
		t.Fatalf("mkdir seq: %v", err)
	}
	for i := 0; i < 4; i++ {
		if err := os.WriteFile(filepath.Join(seqDir, strconv.Itoa(i)), nil, 0o644); err != nil {
			t.Fatalf("write seq/%d: %v", i, err)
		}
	}
	existing, err := os.ReadFile(fx.deviceScanner.ProcMountsPath)
	if err != nil {
		t.Fatalf("read mounts: %v", err)
	}
	appended := string(existing) + "/dev/sdb " + mount2 + " zonefs rw 0 0\n"
	if err := os.WriteFile(fx.deviceScanner.ProcMountsPath, []byte(appended), 0o644); err != nil {
		t.Fatalf("append mounts: %v", err)
	}
	insertDevice(t, fx.db, fx.prefix, "naa.testdevice-second", "/dev/sdb", fx.now)
}

func TestConsumeOneSkipsWhenMultipleActiveDevices(t *testing.T) {
	fx := newFixture(t)
	addSecondOkDevice(t, fx)
	uploadOne(t, fx, "有两台可写设备.txt", "内容")

	processed, err := fx.svc.ConsumeOne(testCtx(t))
	if err != nil {
		t.Fatalf("ConsumeOne: %v", err)
	}
	if processed {
		t.Fatalf("processed = true, want false (ambiguous: two eligible devices)")
	}
}

// TestReconcileRollsBackPendingContent 模拟崩溃场景:一行 zone_contents 停在
// pending(写到一半服务器就没了),对应 zone 文件里已经有超出记录 offset 的
// 残留字节。Reconcile 应该把这些字节 truncate 掉并删除这一行。
func TestReconcileRollsBackPendingContent(t *testing.T) {
	fx := newFixture(t)
	ctx := testCtx(t)

	contentID := idgen.New()
	if _, err := fx.db.ExecContext(ctx, "INSERT INTO `"+fx.prefix+"zone_contents` (id, sha256, size_bytes, device_id, status, created_at) VALUES (?, ?, ?, ?, 'pending', ?)",
		contentID[:], sha256Sum("崩溃前正在写的内容"), 100, fx.deviceRowID[:], fx.now); err != nil {
		t.Fatalf("insert pending content: %v", err)
	}
	segID := idgen.New()
	if _, err := fx.db.ExecContext(ctx, "INSERT INTO `"+fx.prefix+"zone_content_segments` (id, content_id, segment_order, zone, `offset`, length) VALUES (?, ?, 0, 0, 0, 100)", segID[:], contentID[:]); err != nil {
		t.Fatalf("insert segment: %v", err)
	}
	// 模拟"写到一半"：zone 0 真实文件已经有 4096 字节(超过记录的 offset=0)。
	zonePath := filepath.Join(fx.mountPoint, "seq", "0")
	if err := os.WriteFile(zonePath, make([]byte, 4096), 0o644); err != nil {
		t.Fatalf("simulate partial write: %v", err)
	}

	if err := fx.svc.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	info, err := os.Stat(zonePath)
	if err != nil {
		t.Fatalf("stat zone 0: %v", err)
	}
	if info.Size() != 0 {
		t.Errorf("zone 0 size after Reconcile = %d, want 0 (truncated back to the recorded offset)", info.Size())
	}
	var remaining int
	if err := fx.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM `"+fx.prefix+"zone_contents` WHERE id = ?", contentID[:]).Scan(&remaining); err != nil {
		t.Fatalf("count zone_contents: %v", err)
	}
	if remaining != 0 {
		t.Errorf("pending content row still present after Reconcile")
	}
}

func TestResolveContentReportsUnavailableWhenDeviceMissing(t *testing.T) {
	fx := newFixture(t)
	uploadOne(t, fx, "先写成功.txt", "内容")
	if processed, err := fx.svc.ConsumeOne(testCtx(t)); err != nil || !processed {
		t.Fatalf("ConsumeOne: processed=%v err=%v", processed, err)
	}
	node := mustGetByName(t, fx, testOwnerID, "先写成功.txt")

	// 取消登记这台设备,模拟"内容已经提交,但后来设备被取消登记/卸载"。
	if _, err := fx.db.ExecContext(testCtx(t), "DELETE FROM `"+fx.prefix+"devices` WHERE id = ?", fx.deviceRowID[:]); err != nil {
		t.Fatalf("delete device: %v", err)
	}

	_, found, ok, err := fx.svc.ResolveContent(testCtx(t), *node.ContentID)
	if err != nil {
		t.Fatalf("ResolveContent: %v", err)
	}
	if !found {
		t.Fatalf("found = false, want true (the content row itself still exists)")
	}
	if ok {
		t.Fatalf("ok = true, want false (device no longer registered)")
	}
}

// TestConsumeOneDropsTaskWhenTargetFolderMissing 覆盖 docs/slices/
// 16-defer-file-commit.md §3.3 新增的"内容写完但落地失败"分支:目标目录在
// 入队之后、worker 处理之前被删除(上传时的前置校验挡不住这种排队期间的
// 竞态)。内容是本次真实新写入的,落地失败必须按崩溃回滚的同一套逻辑清理,
// 不留孤儿 zone_contents 行。
func TestConsumeOneDropsTaskWhenTargetFolderMissing(t *testing.T) {
	fx := newFixture(t)
	content := "目标目录已经不存在"
	sum := sha256Sum(content)
	if err := os.WriteFile(fx.uc.Path(sum, testOwnerID), []byte(content), 0o644); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{
		UserID: testOwnerID, SHA256: sum, Path: "/不存在的文件夹/笔记.txt", SizeBytes: uint64(len(content)),
	}); err != nil {
		t.Fatalf("InsertTask: %v", err)
	}

	processed, err := fx.svc.ConsumeOne(testCtx(t))
	if err != nil {
		t.Fatalf("ConsumeOne: %v", err)
	}
	if !processed {
		t.Fatalf("processed = false, want true (task should be dropped, not retried)")
	}

	var contentRows int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+fx.prefix+"zone_contents`").Scan(&contentRows); err != nil {
		t.Fatalf("count zone_contents: %v", err)
	}
	if contentRows != 0 {
		t.Errorf("zone_contents rows = %d, want 0 (failed landing should roll back the fresh write)", contentRows)
	}

	_, items, _, ferr := fx.files.ListChildren(testCtx(t), testOwnerID, nil, files.ListChildrenParams{})
	if ferr != nil {
		t.Fatalf("ListChildren: %v", ferr)
	}
	if len(items) != 0 {
		t.Errorf("items = %+v, want no visible node created", items)
	}

	var taskCount int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+fx.prefix+"upload_tasks`").Scan(&taskCount); err != nil {
		t.Fatalf("count upload_tasks: %v", err)
	}
	if taskCount != 0 {
		t.Errorf("upload_tasks rows = %d, want 0 (dropped, not retried)", taskCount)
	}
}

// TestConsumeOneDropsTaskWhenNameCollidesAtLandingTime 覆盖同一个分支的另一
// 个触发条件:排队期间目标路径出现了同名节点(比如另一次上传抢先落地)。
func TestConsumeOneDropsTaskWhenNameCollidesAtLandingTime(t *testing.T) {
	fx := newFixture(t)
	if _, ferr := fx.files.CreateFile(testCtx(t), testOwnerID, nil, "笔记.txt", 1, uuid.New()); ferr != nil {
		t.Fatalf("seed colliding node: %v", ferr)
	}

	content := "排队期间被抢先占用了文件名"
	sum := sha256Sum(content)
	if err := os.WriteFile(fx.uc.Path(sum, testOwnerID), []byte(content), 0o644); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{
		UserID: testOwnerID, SHA256: sum, Path: "/笔记.txt", SizeBytes: uint64(len(content)),
	}); err != nil {
		t.Fatalf("InsertTask: %v", err)
	}

	processed, err := fx.svc.ConsumeOne(testCtx(t))
	if err != nil {
		t.Fatalf("ConsumeOne: %v", err)
	}
	if !processed {
		t.Fatalf("processed = false, want true")
	}

	var contentRows int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+fx.prefix+"zone_contents`").Scan(&contentRows); err != nil {
		t.Fatalf("count zone_contents: %v", err)
	}
	if contentRows != 0 {
		t.Errorf("zone_contents rows = %d, want 0 (the freshly written content should be rolled back)", contentRows)
	}
}

// TestConsumeOneKeepsDedupedContentWhenLandingFails 覆盖去重命中场景下的
// 同一个失败分支:内容不是本次新写的,落地失败不能删掉 zone_contents——
// 可能还有别的文件行引用着它。
func TestConsumeOneKeepsDedupedContentWhenLandingFails(t *testing.T) {
	fx := newFixture(t)
	content := "已经有一份存活引用的内容"
	sum := sha256Sum(content)

	if err := os.WriteFile(fx.uc.Path(sum, testOwnerID), []byte(content), 0o644); err != nil {
		t.Fatalf("seed cache for first upload: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{UserID: testOwnerID, SHA256: sum, Path: "/first.txt", SizeBytes: uint64(len(content))}); err != nil {
		t.Fatalf("InsertTask first: %v", err)
	}
	if processed, err := fx.svc.ConsumeOne(testCtx(t)); err != nil || !processed {
		t.Fatalf("ConsumeOne first: processed=%v err=%v", processed, err)
	}
	first := mustGetByName(t, fx, testOwnerID, "first.txt")

	// 再排一个会去重命中、但落地时撞同名的任务(目标虚拟路径和上一步相同)。
	if err := os.WriteFile(fx.uc.Path(sum, testOwnerID), []byte(content), 0o644); err != nil {
		t.Fatalf("seed cache for second upload: %v", err)
	}
	if err := fx.uc.InsertTask(testCtx(t), uploadcache.Task{UserID: testOwnerID, SHA256: sum, Path: "/first.txt", SizeBytes: uint64(len(content))}); err != nil {
		t.Fatalf("InsertTask second: %v", err)
	}
	if processed, err := fx.svc.ConsumeOne(testCtx(t)); err != nil || !processed {
		t.Fatalf("ConsumeOne second: processed=%v err=%v", processed, err)
	}

	var contentRows int
	if err := fx.db.QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+fx.prefix+"zone_contents` WHERE id = ?", (*first.ContentID)[:]).Scan(&contentRows); err != nil {
		t.Fatalf("count zone_contents: %v", err)
	}
	if contentRows != 1 {
		t.Errorf("zone_contents rows for content %s = %d, want 1 (still referenced by the first file, must not be deleted)", *first.ContentID, contentRows)
	}
}
