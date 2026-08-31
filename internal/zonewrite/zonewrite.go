// zonewrite 包实现 docs/slices/10-zone-write.md 描述的"zone 写入"消费
// 流水线:异步消费 upload_tasks(切片 09 建的队列),按 sha256+size 跨用户
// 去重,未命中则用 alloc.go 的顺序分配算法真的把字节写进 zonefs,写完/命中
// 都把对应的 internal/files 节点标成 committed。任意时刻最多一次真实 zone
// 写入(决策 7 的全局锁),写入前先落一行 pending 的 zone_contents(决策 4
// 的崩溃/失败回滚意图记录),失败或崩溃后重启都走同一套 truncate 回滚。
package zonewrite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"zonevault/internal/files"
	"zonevault/internal/storage"
	"zonevault/internal/uploadcache"
)

// identifierPattern 和其它包同名变量是同一个思路:防住拼接进 SQL 文本的
// 表名,只有测试 fixture 会覆盖默认值。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// Service 持有消费流水线要用到的全部依赖。DB/UploadCache/Files 必须显式
// 设置;各 *Table 字段未设置时取默认值,和 devices.Service/uploadcache.Service
// 同一个注入风格,测试用 zvtest_ 前缀表。
type Service struct {
	DB *sql.DB

	DevicesTable             string // 默认 "devices"
	FilesTable               string // 默认 "files"(仅用于 Reconcile 判断孤儿任务,日常读写走 Files)
	UploadTasksTable         string // 默认 "upload_tasks"
	ZoneContentsTable        string // 默认 "zone_contents"
	ZoneContentSegmentsTable string // 默认 "zone_content_segments"

	// Storage 默认是 &storage.Scanner{}(真实的 /sys/class/block 与
	// /proc/mounts)。测试会注入指向 t.TempDir() 合成目录树的 Scanner。
	Storage *storage.Scanner

	UploadCache *uploadcache.Service
	Files       *files.Service

	// Now 默认是 time.Now。
	Now func() time.Time

	// mu 是决策 7 的全局写锁:ConsumeOne 整个方法(查重判断 + 可能的真实
	// 写入 + 收尾)都在这把锁里,任意时刻最多一次真实 zone 写入在进行。
	mu sync.Mutex
}

type resolved struct {
	db                       *sql.DB
	devicesTable             string
	filesTable               string
	uploadTasksTable         string
	zoneContentsTable        string
	zoneContentSegmentsTable string
	storage                  *storage.Scanner
	now                      func() time.Time
}

func defaultOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func (s *Service) resolve() (*resolved, error) {
	if s.DB == nil {
		return nil, errors.New("zonewrite: no database handle")
	}
	if s.UploadCache == nil || s.Files == nil {
		return nil, errors.New("zonewrite: UploadCache and Files must be set")
	}
	devicesTable := defaultOr(s.DevicesTable, "devices")
	filesTable := defaultOr(s.FilesTable, "files")
	uploadTasksTable := defaultOr(s.UploadTasksTable, "upload_tasks")
	zoneContentsTable := defaultOr(s.ZoneContentsTable, "zone_contents")
	zoneContentSegmentsTable := defaultOr(s.ZoneContentSegmentsTable, "zone_content_segments")
	for _, name := range []string{devicesTable, filesTable, uploadTasksTable, zoneContentsTable, zoneContentSegmentsTable} {
		if !identifierPattern.MatchString(name) {
			return nil, fmt.Errorf("zonewrite: invalid table name %q", name)
		}
	}
	sc := s.Storage
	if sc == nil {
		sc = &storage.Scanner{}
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	return &resolved{
		db: s.DB, devicesTable: devicesTable, filesTable: filesTable,
		uploadTasksTable: uploadTasksTable, zoneContentsTable: zoneContentsTable,
		zoneContentSegmentsTable: zoneContentSegmentsTable, storage: sc, now: now,
	}, nil
}

// Reconcile 是启动时对账,zonevaultd 在开始监听前调用一次(docs/slices/
// 10-zone-write.md §3.5 顺序:uploadcache.Reconcile 先跑,清理缓存目录和
// upload_tasks 的孤儿;这个方法接着跑,只碰
// zone_contents/zone_content_segments/upload_tasks,不改 files 表):
//  1. 清理遗留的 pending zone_contents 行——truncate 对应 zone 回段记录的
//     offset,删这一行(含它的段),这是决策 4 的崩溃回滚。
//  2. 清理 target_file_id 为 NULL 的历史行(本列新增前插入的,§3.4)。
//  3. 清理 target_file_id 指向的 files 行已经不存在的行——用户在 worker
//     处理前就删除了这个 pending 文件,直接丢弃任务,没有 zone 内容需要
//     回滚(还没开始写)。
func (s *Service) Reconcile(ctx context.Context) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	if err := cfg.rollbackPendingContents(ctx); err != nil {
		return fmt.Errorf("zonewrite: reconcile pending contents: %w", err)
	}
	if err := cfg.dropLegacyTasks(ctx); err != nil {
		return fmt.Errorf("zonewrite: reconcile legacy tasks: %w", err)
	}
	if err := cfg.dropOrphanedTasks(ctx); err != nil {
		return fmt.Errorf("zonewrite: reconcile orphaned tasks: %w", err)
	}
	return nil
}

// ContentStats 统计 zone_contents 表里已确认写入成功(status = 'committed')
// 的内容账本行数与真实占用字节数,供后台看板(docs/slices/
// 11-admin-dashboard.md)的"物理字节"聚合展示。只读一份跨用户去重后的账本,
// 不看 pending 行(那些是写入中途或崩溃残留,见 Reconcile 的注释)。
func (s *Service) ContentStats(ctx context.Context) (count int, bytes uint64, err error) {
	cfg, err := s.resolve()
	if err != nil {
		return 0, 0, err
	}
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM `%s` WHERE status = 'committed'",
		cfg.zoneContentsTable))
	if err := row.Scan(&count, &bytes); err != nil {
		return 0, 0, fmt.Errorf("zonewrite: content stats: %w", err)
	}
	return count, bytes, nil
}

func (cfg *resolved) rollbackPendingContents(ctx context.Context) error {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id, device_id FROM `%s` WHERE status = 'pending'", cfg.zoneContentsTable))
	if err != nil {
		return err
	}
	type pendingContent struct{ id, deviceID uint64 }
	var list []pendingContent
	for rows.Next() {
		var p pendingContent
		if err := rows.Scan(&p.id, &p.deviceID); err != nil {
			rows.Close()
			return err
		}
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, p := range list {
		segments, err := cfg.segmentsOf(ctx, p.id)
		if err != nil {
			return err
		}
		mountPoint, ok, err := cfg.mountPointFor(ctx, p.deviceID)
		if err != nil {
			return err
		}
		if ok {
			if terr := truncateSegments(mountPoint, segments); terr != nil {
				log.Printf("zonewrite: reconcile: truncate 遗留内容行 %d 失败: %v", p.id, terr)
			}
		} else {
			log.Printf("zonewrite: reconcile: 设备 %d 当前定位不到或状态不是 ok,遗留 zone_contents 行 %d 的物理空间无法 truncate 回滚,只清理数据库记录", p.deviceID, p.id)
		}
		if err := cfg.deleteContent(ctx, p.id); err != nil {
			return err
		}
		log.Printf("zonewrite: reconcile: 回滚了遗留的 pending 内容行 %d", p.id)
	}
	return nil
}

func (cfg *resolved) dropLegacyTasks(ctx context.Context) error {
	res, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE target_file_id IS NULL", cfg.uploadTasksTable))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("zonewrite: reconcile: 清理了 %d 行 target_file_id 为空的历史 upload_tasks", n)
	}
	return nil
}

func (cfg *resolved) dropOrphanedTasks(ctx context.Context) error {
	res, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE t FROM `%s` t LEFT JOIN `%s` f ON f.id = t.target_file_id WHERE f.id IS NULL",
		cfg.uploadTasksTable, cfg.filesTable))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("zonewrite: reconcile: 清理了 %d 行指向不存在 files 记录的 upload_tasks", n)
	}
	return nil
}

// mountPointFor 返回某个已登记设备(按 devices.id)当前的挂载点。ok=false
// 表示这个设备定位不到或状态不是 ok(取消登记、卸载、布局/权限异常都算),
// 不是错误——调用方据此决定是拒绝写入还是映射成"内容当前不可访问"。
func (cfg *resolved) mountPointFor(_ context.Context, deviceRowID uint64) (mountPoint string, ok bool, err error) {
	var deviceID, devicePath string
	row := cfg.db.QueryRow(fmt.Sprintf(
		"SELECT device_id, device_path FROM `%s` WHERE id = ?", cfg.devicesTable), deviceRowID)
	if err := row.Scan(&deviceID, &devicePath); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("lookup device %d: %w", deviceRowID, err)
	}
	result := cfg.storage.CheckDeviceStatus(deviceID, devicePath)
	if result.Status != storage.StatusOK || result.MountPoint == nil {
		return "", false, nil
	}
	return *result.MountPoint, true, nil
}

// activeDevice 是决策 2/§3.7 的"唯一可写设备"实时判定:系统里必须只有一个
// status=ok 的已登记设备,查询时现场判定,不落库、不加配置项。DevicePath 是
// CheckDeviceStatus 现场探测出的当前路径(切片 14 用于展示,写入/GC 不需要它)。
type activeDevice struct {
	ID            uint64
	ZoneSizeBytes uint64
	DevicePath    string
}

func (cfg *resolved) findSingleActiveDevice(_ context.Context) (chosen activeDevice, mountPoint string, ok bool, err error) {
	rows, err := cfg.db.Query(fmt.Sprintf(
		"SELECT id, device_id, device_path, zone_size_bytes FROM `%s`", cfg.devicesTable))
	if err != nil {
		return activeDevice{}, "", false, fmt.Errorf("list devices: %w", err)
	}
	type row struct {
		id, zoneSizeBytes    uint64
		deviceID, devicePath string
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.deviceID, &r.devicePath, &r.zoneSizeBytes); err != nil {
			rows.Close()
			return activeDevice{}, "", false, fmt.Errorf("scan device row: %w", err)
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return activeDevice{}, "", false, fmt.Errorf("iterate device rows: %w", err)
	}
	rows.Close()

	count := 0
	for _, r := range all {
		result := cfg.storage.CheckDeviceStatus(r.deviceID, r.devicePath)
		if result.Status == storage.StatusOK && result.MountPoint != nil {
			count++
			chosen = activeDevice{ID: r.id, ZoneSizeBytes: r.zoneSizeBytes, DevicePath: result.DevicePath}
			mountPoint = *result.MountPoint
		}
	}
	if count != 1 {
		return activeDevice{}, "", false, nil
	}
	return chosen, mountPoint, true, nil
}

// uploadTask 是 upload_tasks 里等待消费的一行,只取消费流程需要的列。
type uploadTask struct {
	ID           uint64
	UserID       uint64
	SHA256       string
	SizeBytes    uint64
	TargetFileID uint64
}

func (cfg *resolved) nextTask(ctx context.Context) (uploadTask, bool, error) {
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT id, user_id, sha256, size_bytes, target_file_id FROM `%s`"+
			" WHERE target_file_id IS NOT NULL ORDER BY id ASC LIMIT 1", cfg.uploadTasksTable))
	var t uploadTask
	var targetFileID sql.NullInt64
	if err := row.Scan(&t.ID, &t.UserID, &t.SHA256, &t.SizeBytes, &targetFileID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return uploadTask{}, false, nil
		}
		return uploadTask{}, false, fmt.Errorf("next task: %w", err)
	}
	t.TargetFileID = uint64(targetFileID.Int64)
	return t, true, nil
}

func (cfg *resolved) deleteTask(ctx context.Context, taskID uint64) error {
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s` WHERE id = ?", cfg.uploadTasksTable), taskID); err != nil {
		return fmt.Errorf("delete task: %w", err)
	}
	return nil
}

func (cfg *resolved) findCommittedContent(ctx context.Context, sha256Hex string, sizeBytes uint64) (contentID uint64, found bool, err error) {
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT id FROM `%s` WHERE sha256 = ? AND size_bytes = ? AND status = 'committed'", cfg.zoneContentsTable),
		sha256Hex, sizeBytes)
	if err := row.Scan(&contentID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("find committed content: %w", err)
	}
	return contentID, true, nil
}

func (cfg *resolved) insertPendingContent(ctx context.Context, sha256Hex string, sizeBytes, deviceRowID uint64, segments []Segment) (uint64, error) {
	res, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (sha256, size_bytes, device_id, status, created_at) VALUES (?, ?, ?, 'pending', ?)",
		cfg.zoneContentsTable), sha256Hex, sizeBytes, deviceRowID, cfg.now())
	if err != nil {
		return 0, fmt.Errorf("insert pending content: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("insert pending content last id: %w", err)
	}
	contentID := uint64(id)
	if err := cfg.insertSegments(ctx, contentID, segments); err != nil {
		return 0, err
	}
	return contentID, nil
}

func (cfg *resolved) insertSegments(ctx context.Context, contentID uint64, segments []Segment) error {
	for i, seg := range segments {
		if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
			"INSERT INTO `%s` (content_id, segment_order, zone, `offset`, length) VALUES (?, ?, ?, ?, ?)",
			cfg.zoneContentSegmentsTable), contentID, i, seg.Zone, seg.Offset, seg.Length); err != nil {
			return fmt.Errorf("insert content segment: %w", err)
		}
	}
	return nil
}

func (cfg *resolved) commitContent(ctx context.Context, contentID uint64) error {
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET status = 'committed' WHERE id = ?", cfg.zoneContentsTable), contentID); err != nil {
		return fmt.Errorf("commit content: %w", err)
	}
	return nil
}

func (cfg *resolved) deleteContent(ctx context.Context, contentID uint64) error {
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE content_id = ?", cfg.zoneContentSegmentsTable), contentID); err != nil {
		return fmt.Errorf("delete content segments: %w", err)
	}
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE id = ?", cfg.zoneContentsTable), contentID); err != nil {
		return fmt.Errorf("delete content: %w", err)
	}
	return nil
}

func (cfg *resolved) segmentsOf(ctx context.Context, contentID uint64) ([]Segment, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT zone, `offset`, length FROM `%s` WHERE content_id = ? ORDER BY segment_order ASC",
		cfg.zoneContentSegmentsTable), contentID)
	if err != nil {
		return nil, fmt.Errorf("list segments: %w", err)
	}
	defer rows.Close()
	var segs []Segment
	for rows.Next() {
		var s Segment
		if err := rows.Scan(&s.Zone, &s.Offset, &s.Length); err != nil {
			return nil, fmt.Errorf("scan segment: %w", err)
		}
		segs = append(segs, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate segments: %w", err)
	}
	return segs, nil
}

func (cfg *resolved) writeAndVerify(mountPoint string, segments []Segment, expectedSHA256 string, uc *uploadcache.Service, userID uint64) error {
	f, err := uc.OpenCached(expectedSHA256, userID)
	if err != nil {
		return fmt.Errorf("open cached source: %w", err)
	}
	defer f.Close()

	got, err := writeSegments(mountPoint, segments, seqWriteAlignment(), f)
	if err != nil {
		return err
	}
	if got != expectedSHA256 {
		return fmt.Errorf("sha256 mismatch after write: expected %s, got %s", expectedSHA256, got)
	}
	return nil
}

// ConsumeOne 处理 upload_tasks 里最老的一行(docs/slices/10-zone-write.md
// §3.5)。processed=false 且 err=nil 表示队列当前是空的,或者这一行暂时
// 处理不了(没有唯一可写设备/空间不足),调用方应该退避等待,不当错误处理。
func (s *Service) ConsumeOne(ctx context.Context) (processed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg, err := s.resolve()
	if err != nil {
		return false, err
	}

	task, found, err := cfg.nextTask(ctx)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}

	contentID, hit, err := cfg.findCommittedContent(ctx, task.SHA256, task.SizeBytes)
	if err != nil {
		return false, err
	}

	if !hit {
		device, mountPoint, ok, err := cfg.findSingleActiveDevice(ctx)
		if err != nil {
			return false, err
		}
		if !ok {
			log.Printf("zonewrite: 跳过任务 %d:需要恰好一个 status=ok 的已登记设备才能写入,当前不满足这个条件", task.ID)
			return false, nil
		}

		segments, aerr := AllocateSegments(mountPoint, task.SizeBytes, device.ZoneSizeBytes)
		if aerr != nil {
			log.Printf("zonewrite: 跳过任务 %d:分配 zone 空间失败: %v", task.ID, aerr)
			return false, nil
		}

		newContentID, err := cfg.insertPendingContent(ctx, task.SHA256, task.SizeBytes, device.ID, segments)
		if err != nil {
			return false, err
		}

		if werr := cfg.writeAndVerify(mountPoint, segments, task.SHA256, s.UploadCache, task.UserID); werr != nil {
			if terr := truncateSegments(mountPoint, segments); terr != nil {
				log.Printf("zonewrite: 任务 %d 回滚 truncate 失败: %v(真实磁盘占用可能和分配器认知不一致)", task.ID, terr)
			}
			if derr := cfg.deleteContent(ctx, newContentID); derr != nil {
				log.Printf("zonewrite: 清理任务 %d 的失败内容行 %d 失败: %v", task.ID, newContentID, derr)
			}
			log.Printf("zonewrite: 任务 %d 写入失败,静默丢弃: %v", task.ID, werr)
			cfg.finishTask(ctx, s, task, nil)
			return true, nil
		}

		if err := cfg.commitContent(ctx, newContentID); err != nil {
			return false, err
		}
		contentID = newContentID
	}

	cfg.finishTask(ctx, s, task, &contentID)
	return true, nil
}

// finishTask 是一行 upload_tasks 无论走哪条路径(去重命中/真实写入成功/
// 真实写入失败)都要做的收尾:回写 files 行状态、释放缓存配额并删缓存文件、
// 删任务行。contentID 为 nil 表示失败路径,files 行走 Discard 而不是
// MarkCommitted。
func (cfg *resolved) finishTask(ctx context.Context, s *Service, task uploadTask, contentID *uint64) {
	if contentID != nil {
		if ferr := s.Files.MarkCommitted(ctx, task.TargetFileID, *contentID); ferr != nil && ferr.Code != files.CodeNotFound {
			log.Printf("zonewrite: 任务 %d 标记 files 行 %d 为 committed 失败: %v", task.ID, task.TargetFileID, ferr)
		}
		// files.CodeNotFound 是良性场景:用户在处理过程中删除了这个 pending
		// 文件。zone_contents 已经提交,只是没有可见记录指向它——符合本轮
		// "不做 GC"的既定范围,不额外清理。
	} else {
		if ferr := s.Files.Discard(ctx, task.TargetFileID); ferr != nil {
			log.Printf("zonewrite: 任务 %d 丢弃 files 行 %d 失败: %v", task.ID, task.TargetFileID, ferr)
		}
	}

	removed, rerr := s.UploadCache.RemoveFileIfExists(task.SHA256, task.UserID)
	if rerr != nil {
		log.Printf("zonewrite: 任务 %d 删除缓存文件失败: %v", task.ID, rerr)
	} else if removed {
		// 只有真的删除了物理文件才释放配额:同一个 (sha256, userID) 可能
		// 有多行 upload_tasks 共享同一份缓存文件(用户把同一份内容传到了
		// 多个目标路径),谁先处理到就由谁完成这次删除+释放,后来者发现
		// 文件已经不在了,不重复释放。
		s.UploadCache.Release(task.SizeBytes)
	}

	if err := cfg.deleteTask(ctx, task.ID); err != nil {
		log.Printf("zonewrite: 任务 %d 删除队列行失败: %v", task.ID, err)
	}
}

// Run 持续消费 upload_tasks,直到 ctx 被取消。队列空了或这一轮暂时处理不了
// 就等 idleDelay 再检查一次(§3.5:不引入定时轮询之外的触发机制)。调用方
// (cmd/zonevaultd)在一个独立 goroutine 里启动,进程退出时自然停止。
func (s *Service) Run(ctx context.Context, idleDelay time.Duration) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		processed, err := s.ConsumeOne(ctx)
		if err != nil {
			log.Printf("zonewrite: consume: %v", err)
			processed = false
		}
		if processed {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(idleDelay):
		}
	}
}

// ContentLocation 是 ResolveContent 的结果,供 GET /api/v1/files/{id}/content
// 下载使用(docs/slices/10-zone-write.md §4.2)。先解析出 TotalLength 再
// 写响应头(含 Content-Length),避免像真正开始拷字节那样已经写出 200 状态
// 行之后才发现设备不可用——ResolveContent 本身不做任何文件 I/O,只查数据库。
type ContentLocation struct {
	MountPoint  string
	Segments    []Segment
	TotalLength uint64
}

// ResolveContent 查出 contentID 对应的内容当前在哪、分几段,不做任何文件
// I/O。found=false 表示 contentID 本身不存在;ok=false(found=true)表示
// 这份内容所在设备当前定位不到或状态不是 ok——调用方应该把这两种情况分别
// 映射成 404/503,不是 500。
func (s *Service) ResolveContent(ctx context.Context, contentID uint64) (loc ContentLocation, found, ok bool, err error) {
	cfg, err := s.resolve()
	if err != nil {
		return ContentLocation{}, false, false, err
	}

	var deviceRowID uint64
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT device_id FROM `%s` WHERE id = ?", cfg.zoneContentsTable), contentID)
	if err := row.Scan(&deviceRowID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ContentLocation{}, false, false, nil
		}
		return ContentLocation{}, false, false, fmt.Errorf("lookup content %d: %w", contentID, err)
	}

	mountPoint, mok, err := cfg.mountPointFor(ctx, deviceRowID)
	if err != nil {
		return ContentLocation{}, true, false, err
	}
	if !mok {
		return ContentLocation{}, true, false, nil
	}

	segments, err := cfg.segmentsOf(ctx, contentID)
	if err != nil {
		return ContentLocation{}, true, false, err
	}
	var total uint64
	for _, seg := range segments {
		total += seg.Length
	}
	return ContentLocation{MountPoint: mountPoint, Segments: segments, TotalLength: total}, true, true, nil
}

// WriteContent 把 loc 描述的内容真实字节按段顺序写进 w——调用方先用
// ResolveContent 确认可用、写好响应头(Content-Length 等)之后再调用这个
// 方法,一旦开始写就不能回退状态码了。
func WriteContent(w io.Writer, loc ContentLocation) error {
	for _, seg := range loc.Segments {
		if err := copySegment(w, loc.MountPoint, seg); err != nil {
			return err
		}
	}
	return nil
}

func copySegment(w io.Writer, mountPoint string, seg Segment) error {
	path := filepath.Join(mountPoint, "seq", strconv.FormatUint(seg.Zone, 10))
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open zone %d: %w", seg.Zone, err)
	}
	defer f.Close()
	if _, err := f.Seek(int64(seg.Offset), io.SeekStart); err != nil {
		return fmt.Errorf("seek zone %d: %w", seg.Zone, err)
	}
	if _, err := io.CopyN(w, f, int64(seg.Length)); err != nil {
		return fmt.Errorf("read zone %d: %w", seg.Zone, err)
	}
	return nil
}
