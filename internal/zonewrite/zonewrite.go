// zonewrite 包实现 docs/slices/10-zone-write.md 描述的"zone 写入"消费
// 流水线:异步消费 upload_tasks(切片 09 建的队列),按 sha256+size 跨用户
// 去重,未命中则用 alloc.go 的顺序分配算法真的把字节写进 zonefs。docs/slices/
// 16-defer-file-commit.md 推翻了"先插 pending 节点、写完再标 committed"的
// 设计:内容真正确定(去重命中或写入成功)之后才第一次调用
// internal/files.CreateFile 创建可见节点,contentID 创建时就已知,不存在
// 中间态。任意时刻最多一次真实 zone 写入(决策 7 的全局锁),写入前先落一行
// pending 的 zone_contents(决策 4 的崩溃/失败回滚意图记录),失败或崩溃后
// 重启都走同一套 truncate 回滚。
package zonewrite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"sync"
	"sync/atomic"
	"time"
	"zonevault/internal/perftrace"

	"github.com/google/uuid"

	"zonevault/internal/database"
	"zonevault/internal/devices"
	"zonevault/internal/faultprobe"
	"zonevault/internal/files"
	"zonevault/internal/idgen"
	"zonevault/internal/messages"
	"zonevault/internal/storage"
	"zonevault/internal/uploadcache"
)

// identifierPattern 和其它包同名变量是同一个思路:防住拼接进 SQL 文本的
// 表名,只有测试 fixture 会覆盖默认值。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// Service 持有消费流水线要用到的全部依赖。DB/UploadCache/Files/Devices 必须
// 显式设置;各 *Table 字段未设置时取默认值,和 devices.Service/uploadcache.Service
// 同一个注入风格,测试用 zvtest_ 前缀表。
//
// 本包只登记自己的两张账本表(zone_contents/zone_content_segments)和它消费的
// 队列表。"哪个设备可写、挂在哪"问 Devices,"这份内容还有没有活文件引用"问
// Files——这两件事各自的表长什么样是那两个包的秘密,不在这里复制一份。
type Service struct {
	// PublishTask 在启动时装配；返回 handled=true 表示已按任务回执发布或拒绝。
	// 普通任务返回 false，仍走既有发布路径。
	PublishTask func(context.Context, uuid.UUID, uuid.UUID, *uuid.UUID, string, int64, uuid.UUID) (bool, *files.Error)

	DB *database.DB

	UploadTasksTable         string // 默认 "upload_tasks"
	ZoneContentsTable        string // 默认 "zone_contents"
	ZoneContentSegmentsTable string // 默认 "zone_content_segments"

	UploadCache *uploadcache.Service
	Files       *files.Service
	Devices     *devices.Service

	// Messages 可选(docs/slices/24-write-failure-notifications.md):非
	// nil 时,两处静默丢弃点各插入一条失败消息;为 nil 时行为和引入这个字段
	// 之前完全一样,只留服务器日志,不需要为此改动已有测试 fixture。
	Messages *messages.Service

	// Now 默认是 time.Now。
	Now func() time.Time

	// mu 是决策 7 的全局写锁:ConsumeOne 整个方法(查重判断 + 可能的真实
	// 写入 + 收尾)都在这把锁里,任意时刻最多一次真实 zone 写入在进行。
	mu sync.Mutex
	// pendingRecovery 由 mu 保护，仅记录本进程写入中可能遗留的意图。
	// 启动始终完整对账；正常空闲/消费不反复扫描没有 status 索引的内容表。
	pendingRecovery bool
	// contentReads 保护内容定位与读取；GC 先获取独占保护再获取 mu，
	// 避免等待慢速读取期间把正常上传消费也堵在 mu 后面。
	contentReads contentReadGuard

	// gcRunning 是 docs/slices/45-gc-execution-progress.md 补充确认的"禁止
	// 重复发起 GC"标记,故意和上面的 mu 分开:必须在 RunShallowGC/RunDeepGC
	// 抢 mu 之前就能快速判断"是否已经有一个 GC 在跑"并立刻拒绝,不能排在 mu
	// 后面——排在后面的话第二个请求会一直卡在 Lock() 上等,等到的时候已经没
	// 有意义(前一个早跑完了),达不到"立刻告诉管理员已经有一个在跑,不要重复
	// 点"的目的。只统计 RunShallowGC/RunDeepGC 两个真正的 GC 入口,不含
	// ConsumeOne——正常的上传消费在 GC 运行期间照常在 mu 上排队等,这是已经
	// 确认过的现有行为,不受这个标记影响。
	gcRunning atomic.Bool
}

// ErrGCAlreadyRunning 对应 docs/slices/45-gc-execution-progress.md 新增的
// 409 GC_ALREADY_RUNNING:浅 GC/深 GC 共用同一个 gcRunning 标记,不区分是哪
// 一种在跑——调用方(httpapi)据此立刻返回错误,不会等锁挂起。
var ErrGCAlreadyRunning = errors.New("zonewrite: 已经有一个 GC 在执行中")

// GCInProgress 供 ZoneUsage 汇报 docs/slices/45-gc-execution-progress.md 新增
// 的 gcInProgress 字段——纯内存原子读,不需要也不经过 mu,GC 跑着的时候也能
// 立刻返回。
func (s *Service) GCInProgress() bool {
	return s.gcRunning.Load()
}

// beginGC/endGC 是 RunShallowGC/RunDeepGC 共用的"占用/释放"一对操作。
// beginGC 抢不到时返回 false,调用方直接返回 ErrGCAlreadyRunning,不进入
// mu.Lock()。
func (s *Service) beginGC() bool {
	return s.gcRunning.CompareAndSwap(false, true)
}

func (s *Service) endGC() {
	s.gcRunning.Store(false)
}

type resolved struct {
	db                       *database.DB
	uploadTasksTable         string
	zoneContentsTable        string
	zoneContentSegmentsTable string
	devices                  *devices.Service
	files                    *files.Service
	messages                 *messages.Service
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
	if s.UploadCache == nil || s.Files == nil || s.Devices == nil {
		return nil, errors.New("zonewrite: UploadCache, Files and Devices must be set")
	}
	uploadTasksTable := defaultOr(s.UploadTasksTable, "upload_tasks")
	zoneContentsTable := defaultOr(s.ZoneContentsTable, "zone_contents")
	zoneContentSegmentsTable := defaultOr(s.ZoneContentSegmentsTable, "zone_content_segments")
	for _, name := range []string{uploadTasksTable, zoneContentsTable, zoneContentSegmentsTable} {
		if !identifierPattern.MatchString(name) {
			return nil, fmt.Errorf("zonewrite: invalid table name %q", name)
		}
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	return &resolved{
		db: s.DB, uploadTasksTable: uploadTasksTable, zoneContentsTable: zoneContentsTable,
		zoneContentSegmentsTable: zoneContentSegmentsTable,
		devices:                  s.Devices, files: s.Files, messages: s.Messages, now: now,
	}, nil
}

// Reconcile 是启动时对账,zonevaultd 在开始监听前调用一次(docs/slices/
// 10-zone-write.md §3.5 顺序:uploadcache.Reconcile 先跑,清理缓存目录和
// upload_tasks 的孤儿;这个方法接着跑,只碰
// zone_contents/zone_content_segments,不改 files/upload_tasks 表)。
// docs/slices/16-defer-file-commit.md §3.4:节点在 worker 完成前根本不存在
// 于 files 表,原来"清理 target_file_id 为空/指向孤儿 files 行"的两步随
// 那个字段一起删除,只剩崩溃回滚这一步——truncate 遗留 pending
// zone_contents 行对应 zone 回段记录的 offset,删这一行(含它的段),这是
// 决策 4 的崩溃回滚;对应的 upload_tasks 行原样留在队列里,下一轮
// ConsumeOne 会重新处理它(内容之前没写完,这次重新走一遍分配/写入)。
func (s *Service) Reconcile(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	s.pendingRecovery = true
	if err := cfg.rollbackPendingContents(ctx); err != nil {
		return fmt.Errorf("zonewrite: reconcile pending contents: %w", err)
	}
	s.pendingRecovery = false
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
	type pendingContent struct{ id, deviceID uuid.UUID }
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
			if terr := cfg.rollbackSegments(ctx, p.id, mountPoint, segments); terr != nil {
				// 账本检查失败时不能继续删意图，否则下一轮无法重试安全核对。
				return terr
			}
		} else {
			log.Printf("zonewrite: reconcile: 设备 %s 当前定位不到或状态不是 ok,遗留 zone_contents 行 %s 的物理空间无法 truncate 回滚,只清理数据库记录", p.deviceID, p.id)
		}
		if err := cfg.deleteContent(ctx, p.id); err != nil {
			return err
		}
		log.Printf("zonewrite: reconcile: 回滚了遗留的 pending 内容行 %s", p.id)
	}
	return nil
}

// rollbackSegments 只有在同设备、同 zone 没有其它内容账本时才允许整区 Reset。
// 旧 pending 可能在清理 SQL 失败后留下，而其零偏移位置已被后来成功的写入复用。
// 不能只凭 Offset == 0 判定安全，也不能依赖启动时尚未 LoadAll 的文件树。
// 检查失败保留意图供重试；物理 Reset 失败仍沿用既有孤儿占用、手动 GC 语义。
func (cfg *resolved) rollbackSegments(ctx context.Context, contentID uuid.UUID, mountPoint string, segments []Segment) error {
	var deviceID uuid.UUID
	if err := cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT device_id FROM `%s` WHERE id = ?", cfg.zoneContentsTable), contentID[:]).Scan(&deviceID); err != nil {
		return fmt.Errorf("rollback content identity: %w", err)
	}
	for _, seg := range segments {
		if seg.Offset == 0 {
			var occupied bool
			if err := cfg.db.QueryRowContext(ctx, fmt.Sprintf(`SELECT EXISTS (
				SELECT 1 FROM %s s LEFT JOIN %s c ON c.id = s.content_id
				WHERE s.zone = ? AND s.content_id <> ? AND (c.device_id = ? OR c.id IS NULL)
			)`, cfg.zoneContentSegmentsTable, cfg.zoneContentsTable), seg.Zone, contentID[:], deviceID[:]).Scan(&occupied); err != nil {
				return fmt.Errorf("rollback zone references: %w", err)
			}
			if occupied {
				log.Printf("zonewrite: 回滚内容 %s 时 zone %d 仍有其它账本引用,保留物理字节", contentID, seg.Zone)
				continue
			}
			if faultprobe.Enabled {
				faultprobe.Hit("rollback.zone-references", map[string]any{"zone": seg.Zone, "otherReferences": occupied, "content": contentID})
			}
		}
		if terr := truncateSegments(mountPoint, []Segment{seg}); terr != nil {
			log.Printf("zonewrite: 回滚内容 %s 的物理字节失败: %v", contentID, terr)
		}
	}
	return nil
}

// mountPointFor 返回某个已登记设备(按 devices.id)当前的挂载点。ok=false
// 表示这个设备定位不到或状态不是 ok(取消登记、卸载、布局/权限异常都算),
// 不是错误——调用方据此决定是拒绝写入还是映射成"内容当前不可访问"。
// 判定本身由 internal/devices 完成,本包只认识 devices.id。
func (cfg *resolved) mountPointFor(ctx context.Context, deviceRowID uuid.UUID) (mountPoint string, ok bool, err error) {
	mountPoint, ok, derr := cfg.devices.MountPointOf(ctx, deviceRowID)
	if derr != nil {
		return "", false, derr
	}
	return mountPoint, ok, nil
}

// findSingleActiveDevice 是决策 2/§3.7 的"唯一可写设备"实时判定,实现在
// internal/devices.ActiveWritable——那里才是 devices 表的主人。ok=false
// (零个或多个 status=ok 设备)不是错误,调用方退避等待。
func (cfg *resolved) findSingleActiveDevice(ctx context.Context) (chosen devices.WritableDevice, mountPoint string, ok bool, err error) {
	chosen, ok, derr := cfg.devices.ActiveWritable(ctx)
	if derr != nil {
		return devices.WritableDevice{}, "", false, derr
	}
	if !ok {
		return devices.WritableDevice{}, "", false, nil
	}
	return chosen, chosen.MountPoint, true, nil
}

// uploadTask 是 upload_tasks 里等待消费的一行,只取消费流程需要的列。
// docs/slices/16-defer-file-commit.md §3.2:Path 恢复成落地时的权威字段,
// 不再有 TargetFileID。
type uploadTask struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	SHA256    string
	Path      string
	Overwrite bool
	SizeBytes uint64
}

func (cfg *resolved) nextTask(ctx context.Context) (uploadTask, bool, error) {
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT id, user_id, sha256, path, overwrite, size_bytes FROM `%s` ORDER BY id ASC LIMIT 1", cfg.uploadTasksTable))
	var t uploadTask
	if err := row.Scan(&t.ID, &t.UserID, &t.SHA256, &t.Path, &t.Overwrite, &t.SizeBytes); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return uploadTask{}, false, nil
		}
		return uploadTask{}, false, fmt.Errorf("next task: %w", err)
	}
	return t, true, nil
}

// recordFailureMessage 是切片 24(docs/slices/24-write-failure-notifications.md)
// 的可见性补充,在两处静默丢弃点调用。Messages 未配置时(测试 fixture 或还
// 没接线)什么都不做,和引入这个字段之前的行为完全一样;配置了但插入本身
// 失败只记日志,不能让"记录消息失败"升级成新的阻断。
func (cfg *resolved) recordFailureMessage(ctx context.Context, task uploadTask) {
	if perftrace.Enabled {
		perftrace.Event("task_failed", task.ID.String(), task.Path, task.SizeBytes, "")
	}
	if cfg.messages == nil {
		return
	}
	if err := cfg.messages.RecordFailure(ctx, task.UserID, task.Path); err != nil {
		log.Printf("zonewrite: 任务 %s 记录失败消息失败: %v", task.ID, err)
	}
}

func (cfg *resolved) findCommittedContent(ctx context.Context, sha256Hex string, sizeBytes uint64) (contentID uuid.UUID, found bool, err error) {
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT id FROM `%s` WHERE sha256 = ? AND size_bytes = ? AND status = 'committed'", cfg.zoneContentsTable),
		sha256Hex, sizeBytes)
	if err := row.Scan(&contentID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return uuid.UUID{}, false, nil
		}
		return uuid.UUID{}, false, fmt.Errorf("find committed content: %w", err)
	}
	return contentID, true, nil
}

func (cfg *resolved) insertPendingContent(ctx context.Context, sha256Hex string, sizeBytes uint64, deviceRowID uuid.UUID, segments []Segment) (uuid.UUID, error) {
	contentID := idgen.New()
	_, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (id, sha256, size_bytes, device_id, status, created_at) VALUES (?, ?, ?, ?, 'pending', ?)",
		cfg.zoneContentsTable), contentID[:], sha256Hex, sizeBytes, deviceRowID[:], cfg.now())
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("insert pending content: %w", err)
	}
	if faultprobe.Enabled {
		faultprobe.Hit("content.pending", map[string]any{"id": contentID})
	}
	if err := cfg.insertSegments(ctx, contentID, segments); err != nil {
		return uuid.UUID{}, err
	}
	return contentID, nil
}

func (cfg *resolved) insertSegments(ctx context.Context, contentID uuid.UUID, segments []Segment) error {
	for i, seg := range segments {
		id := idgen.New()
		if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
			"INSERT INTO `%s` (id, content_id, segment_order, zone, `offset`, length) VALUES (?, ?, ?, ?, ?, ?)",
			cfg.zoneContentSegmentsTable), id[:], contentID[:], i, seg.Zone, seg.Offset, seg.Length); err != nil {
			return fmt.Errorf("insert content segment: %w", err)
		}
		if faultprobe.Enabled {
			faultprobe.Hit("segment.inserted", map[string]any{"id": contentID, "order": i, "zone": seg.Zone, "offset": seg.Offset, "length": seg.Length})
		}
	}
	return nil
}

// commitContent 原地把 zone_contents 行标成 committed,同时写入 md5
// (docs/slices/26-s3-object-read-write.md §1.5/§3.5,只给 S3 的 ETag 展示用)
// ——写入时机放在这里而不是 insertPendingContent,是因为 md5 要等
// writeAndVerify 真正读完源字节才能算出来,和 sha256 是同一个时序。
func (cfg *resolved) commitContent(ctx context.Context, contentID uuid.UUID, md5Hex string) error {
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET status = 'committed', md5 = ? WHERE id = ?", cfg.zoneContentsTable), md5Hex, contentID[:]); err != nil {
		if faultprobe.Enabled {
			faultprobe.RecordError("content.commit.failed", err, map[string]any{"id": contentID})
		}
		return fmt.Errorf("commit content: %w", err)
	}
	if faultprobe.Enabled {
		faultprobe.Hit("content.committed", map[string]any{"id": contentID})
	}
	return nil
}

func (cfg *resolved) deleteContent(ctx context.Context, contentID uuid.UUID) error {
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE content_id = ?", cfg.zoneContentSegmentsTable), contentID[:]); err != nil {
		return fmt.Errorf("delete content segments: %w", err)
	}
	if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE id = ?", cfg.zoneContentsTable), contentID[:]); err != nil {
		return fmt.Errorf("delete content: %w", err)
	}
	return nil
}

func (cfg *resolved) segmentsOf(ctx context.Context, contentID uuid.UUID) ([]Segment, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT zone, `offset`, length FROM `%s` WHERE content_id = ? ORDER BY segment_order ASC",
		cfg.zoneContentSegmentsTable), contentID[:])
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

func (cfg *resolved) writeAndVerify(mountPoint string, segments []Segment, expectedSHA256 string, uc *uploadcache.Service, userID uuid.UUID) (md5Hex string, err error) {
	f, err := uc.OpenCached(expectedSHA256, userID)
	if err != nil {
		return "", fmt.Errorf("open cached source: %w", err)
	}
	defer f.Close()

	got, gotMD5, err := writeSegments(mountPoint, segments, f)
	if err != nil {
		return "", err
	}
	if got != expectedSHA256 {
		return "", fmt.Errorf("sha256 mismatch after write: expected %s, got %s", expectedSHA256, got)
	}
	return gotMD5, nil
}

// ConsumeOne 处理 upload_tasks 里最老的一行(docs/slices/16-defer-file-commit.md
// §3.2/§3.3)。processed=false 且 err=nil 表示队列当前是空的,或者这一行暂时
// 处理不了(没有唯一可写设备/空间不足),调用方应该退避等待,不当错误处理。
func (s *Service) ConsumeOne(ctx context.Context) (processed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg, err := s.resolve()
	if err != nil {
		return false, err
	}

	// 空队列也重试缓存服务接管的请求残留；失败保留所有者并按 Run 的节奏退避。
	if err := s.UploadCache.RetryCleanup(ctx); err != nil {
		return false, err
	}
	// INSERT/committed UPDATE 或失败清理可能只完成一部分；先重试既有回滚，
	// 再分配新位置，避免瞬时 SQL 故障解除后仍被 pending 唯一键永久阻塞。
	if s.pendingRecovery {
		if err := cfg.rollbackPendingContents(ctx); err != nil {
			return false, fmt.Errorf("recover pending contents: %w", err)
		}
		s.pendingRecovery = false
	}
	task, found, err := cfg.nextTask(ctx)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	if perftrace.Enabled {
		perftrace.Event("task_consume", task.ID.String(), task.Path, task.SizeBytes, "")
	}

	contentID, hit, err := cfg.findCommittedContent(ctx, task.SHA256, task.SizeBytes)
	if err != nil {
		return false, err
	}

	var mountPoint string
	var segments []Segment
	freshlyWritten := false

	if !hit {
		var device devices.WritableDevice
		var ok bool
		device, mountPoint, ok, err = cfg.findSingleActiveDevice(ctx)
		if err != nil {
			return false, err
		}
		if !ok {
			log.Printf("zonewrite: 跳过任务 %s:需要恰好一个 status=ok 的已登记设备才能写入,当前不满足这个条件", task.ID)
			return false, nil
		}

		if task.SizeBytes == 0 {
			// 0 字节内容:sequential zone 没有"写 0 字节"这回事,但 0 字节
			// 文件本身不需要占用任何真实 zone 空间——不分配、不碰硬件,
			// 直接记一行 0 段的内容账本。task.SHA256 已经在上传阶段校验过
			// 是真实字节的哈希,对 0 字节输入必然等于这个值本身,不需要
			// 再读一遍缓存文件确认(2026-09-13 真机定位:旧逻辑强行按 1
			// 字节分配空间,再从本来就是 0 字节的缓存文件里读这 1 字节,
			// 必然 EOF,任何空文件上传都会 100% 走到写入失败分支)。
			s.pendingRecovery = true
			newContentID, ierr := cfg.insertPendingContent(ctx, task.SHA256, 0, device.ID, nil)
			if ierr != nil {
				return false, ierr
			}
			if cerr := cfg.commitContent(ctx, newContentID, emptyMD5Hex()); cerr != nil {
				return false, cerr
			}
			s.pendingRecovery = false
			contentID = newContentID
			freshlyWritten = true
		} else {
			var aerr error
			segments, aerr = AllocateSegments(mountPoint, task.SizeBytes, device.ZoneSizeBytes)
			if aerr != nil {
				log.Printf("zonewrite: 跳过任务 %s:分配 zone 空间失败: %v", task.ID, aerr)
				return false, nil
			}

			s.pendingRecovery = true
			newContentID, ierr := cfg.insertPendingContent(ctx, task.SHA256, task.SizeBytes, device.ID, segments)
			if ierr != nil {
				return false, ierr
			}

			md5Hex, werr := cfg.writeAndVerify(mountPoint, segments, task.SHA256, s.UploadCache, task.UserID)
			if werr != nil {
				if terr := cfg.rollbackSegments(ctx, newContentID, mountPoint, segments); terr != nil {
					log.Printf("zonewrite: 任务 %s 回滚账本核对失败: %v", task.ID, terr)
				} else if derr := cfg.deleteContent(ctx, newContentID); derr != nil {
					log.Printf("zonewrite: 清理任务 %s 的失败内容行 %s 失败: %v", task.ID, newContentID, derr)
				} else {
					s.pendingRecovery = false
				}
				log.Printf("zonewrite: 任务 %s 写入失败,静默丢弃: %v", task.ID, werr)
				cfg.recordFailureMessage(ctx, task)
				return true, cfg.cleanupTask(ctx, s, task)
			}

			if cerr := cfg.commitContent(ctx, newContentID, md5Hex); cerr != nil {
				return false, cerr
			}
			s.pendingRecovery = false
			contentID = newContentID
			freshlyWritten = true
		}
	}

	// docs/slices/16-defer-file-commit.md §3.3:内容已经确定,现在才第一次
	// 尝试把它落地成用户可见的 files 节点。ResolvePath/CreateFile 失败(目标
	// 目录被删除,或排队期间出现了同名节点)是上传之后才会出现的真实竞态,
	// 复用"写入失败静默丢弃"的同一套精神处理——已经真实写入的内容按崩溃
	// 回滚逻辑清理;命中去重的已有内容不动(可能还有其它引用)。
	// docs/slices/26-s3-object-read-write.md §3.3:task.Overwrite 为 true
	// (S3 PutObject 路径)时改用 Files.PutFile 原地覆盖,Web 端上传
	// (Overwrite 恒为 false)继续走 CreateFile 撞同名报错。
	if perftrace.Enabled {
		detail := "written"
		if hit {
			detail = "deduplicated"
		}
		perftrace.Event("content_committed", task.ID.String(), task.Path, task.SizeBytes, detail)
	}
	parentID, name, ferr := s.Files.ResolvePath(ctx, task.UserID, task.Path)
	if ferr == nil {
		handled := false
		if s.PublishTask != nil {
			handled, ferr = s.PublishTask(ctx, task.ID, task.UserID, parentID, name, int64(task.SizeBytes), contentID)
		}
		if !handled && ferr == nil {
			if task.Overwrite {
				_, ferr = s.Files.PutFile(ctx, task.UserID, parentID, name, int64(task.SizeBytes), contentID)
			} else {
				_, ferr = s.Files.CreateFile(ctx, task.UserID, parentID, name, int64(task.SizeBytes), contentID)
			}
		}
	}
	if ferr != nil {
		log.Printf("zonewrite: 任务 %s 无法按路径 %q 落地为可见文件,静默丢弃: %v", task.ID, task.Path, ferr)
		if freshlyWritten {
			if terr := cfg.rollbackSegments(ctx, contentID, mountPoint, segments); terr != nil {
				log.Printf("zonewrite: 任务 %s 回滚账本核对失败: %v", task.ID, terr)
			} else if derr := cfg.deleteContent(ctx, contentID); derr != nil {
				log.Printf("zonewrite: 清理任务 %s 的内容行 %s 失败: %v", task.ID, contentID, derr)
			}
		}
		cfg.recordFailureMessage(ctx, task)
		return true, cfg.cleanupTask(ctx, s, task)
	}

	if perftrace.Enabled {
		perftrace.Event("file_published", task.ID.String(), task.Path, task.SizeBytes, "")
	}
	if faultprobe.Enabled {
		faultprobe.Hit("file.published", map[string]any{"id": contentID, "path": task.Path})
	}
	return true, cfg.cleanupTask(ctx, s, task)
}

// cleanupTask 是一行 upload_tasks 无论走哪条路径(落地成功/内容写入失败/
// 落地失败)都要做的收尾:释放缓存配额并删缓存文件、删任务行。
// docs/slices/16-defer-file-commit.md:files 行的创建/是否创建已经在
// ConsumeOne 里处理完,这里不再需要区分 MarkCommitted/Discard。
func (cfg *resolved) cleanupTask(ctx context.Context, s *Service, task uploadTask) (err error) {
	if perftrace.Enabled {
		defer func() {
			detail := ""
			if err != nil {
				detail = "error"
			}
			perftrace.Event("task_cleanup", task.ID.String(), task.Path, task.SizeBytes, detail)
		}()
	}
	return s.UploadCache.FinishTask(ctx, task.ID, uploadcache.Task{
		UserID: task.UserID, SHA256: task.SHA256, Path: task.Path, SizeBytes: task.SizeBytes, Overwrite: task.Overwrite,
	})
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
	// MD5Hex 是这份内容的 MD5(小写十六进制,docs/slices/
	// 26-s3-object-read-write.md §1.5/§3.5),供 S3 端点和 Web 下载/分享链接
	// (docs/slices/52-web-download-etag.md)共同用作 ETag;历史内容(升级前
	// 写入)这一列是 NULL,取空字符串,调用方据此判断要不要带 ETag 头。
	MD5Hex string
}

// ResolveContent 查出 contentID 对应的内容当前在哪、分几段,不做任何文件
// I/O。found=false 表示 contentID 本身不存在;ok=false(found=true)表示
// 这份内容所在设备当前定位不到或状态不是 ok——调用方应该把这两种情况分别
// 映射成 404/503,不是 500。
func (s *Service) ResolveContent(ctx context.Context, contentID uuid.UUID) (loc ContentLocation, found, ok bool, err error) {
	cfg, err := s.resolve()
	if err != nil {
		return ContentLocation{}, false, false, err
	}

	var deviceRowID uuid.UUID
	var md5Hex sql.NullString
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT device_id, md5 FROM `%s` WHERE id = ?", cfg.zoneContentsTable), contentID[:])
	if err := row.Scan(&deviceRowID, &md5Hex); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ContentLocation{}, false, false, nil
		}
		return ContentLocation{}, false, false, fmt.Errorf("lookup content %s: %w", contentID, err)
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
	return ContentLocation{MountPoint: mountPoint, Segments: segments, TotalLength: total, MD5Hex: md5Hex.String}, true, true, nil
}

// MD5ForContent 只读 zone_contents.md5,不解析设备/挂载点/分段——
// ListObjectsV2(docs/slices/26-s3-object-read-write.md §1.5)只需要展示
// ETag,不需要判断内容当前是否可读,不能因为设备暂时不可用就让整个列表
// 请求失败,所以不复用 ResolveContent。found=false 表示 contentID 本身
// 不存在(理论上不会发生,files 行的 content_id 必然指向一行已提交的
// zone_contents);md5Hex 为空字符串表示历史行(升级前写入,md5 是
// NULL)。
func (s *Service) MD5ForContent(ctx context.Context, contentID uuid.UUID) (md5Hex string, found bool, err error) {
	cfg, err := s.resolve()
	if err != nil {
		return "", false, err
	}
	var v sql.NullString
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT md5 FROM `%s` WHERE id = ?", cfg.zoneContentsTable), contentID[:])
	if err := row.Scan(&v); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("lookup content %s md5: %w", contentID, err)
	}
	return v.String, true, nil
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
	return copySegmentContext(context.Background(), w, mountPoint, seg)
}

// WriteContentContext 顺序拷贝已定位的分段，检查取消并把物理短读直接作为错误。
// 调用方负责持有读取保护；不能用会在提前 EOF 时重新打开同一位置的读取循环。
func WriteContentContext(ctx context.Context, w io.Writer, loc ContentLocation) error {
	for _, seg := range loc.Segments {
		if err := copySegmentContext(ctx, w, loc.MountPoint, seg); err != nil {
			return err
		}
	}
	return ctx.Err()
}

type contentContextReader struct {
	ctx context.Context
	io.Reader
}

func (r contentContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func copySegmentContext(ctx context.Context, w io.Writer, mountPoint string, seg Segment) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	src, err := storage.NewZoneFS(mountPoint).OpenSection(seg.Zone, seg.Offset, seg.Length)
	if err != nil {
		return err
	}
	defer src.Close()
	if _, err := io.CopyN(w, contentContextReader{ctx: ctx, Reader: src}, int64(seg.Length)); err != nil {
		return fmt.Errorf("read zone %d: %w", seg.Zone, err)
	}
	return nil
}
