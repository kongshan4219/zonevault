// uploadcache 包实现 docs/slices/09-upload-cache.md 描述的上传缓存:上传的
// 字节先流式落进本地磁盘缓存目录、按 (sha256, user_id) 隔离物理文件名,
// 一条记录写进 upload_tasks 表扛过重启,是留给"zone 写入"切片消费的任务
// 队列。这一层完全不碰真实 zonefs/设备,也不认识 internal/files 的浏览树。
package uploadcache

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
	"zonevault/internal/perftrace"

	"github.com/google/uuid"

	"zonevault/internal/database"
	"zonevault/internal/faultprobe"
	"zonevault/internal/idgen"
)

// 下面这些是返回给 HTTP 层的错误码,对应 docs/slices/09-upload-cache.md §4
// 定义的稳定 ASCII 值。
const (
	CodeCacheBusy        = "CACHE_BUSY"
	CodeChecksumMismatch = "CHECKSUM_MISMATCH"
	CodeCacheMiss        = "CACHE_MISS"
)

const defaultTasksTable = "upload_tasks"

// identifierPattern 和 internal/devices/internal/auth 是同一个思路:防住
// 拼接进 SQL 文本的表名,只有测试 fixture 会覆盖默认值。
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// sha256HexPattern 校验十六进制小写、64 个字符的 sha256。
var sha256HexPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidSHA256 供 HTTP 层校验客户端声明的 sha256 格式(§4.1 INVALID_REQUEST)。
func ValidSHA256(s string) bool { return sha256HexPattern.MatchString(s) }

// ErrSizeExceeded 表示实际读到的字节数超过了 StageFile 的 limit 参数——
// 客户端声明的大小(用于准入预占)比实际发送的内容小,视为异常请求。
var ErrSizeExceeded = errors.New("uploadcache: uploaded content exceeds declared size")

// Task 是准备写入/已经写入 upload_tasks 的一行(§3.3)。docs/slices/
// 16-defer-file-commit.md §3.2:Path 从"仅供展示"恢复成消费时的权威字段——
// worker 按它切分出父目录链和文件名,真正落地时才创建 files 节点,不再需要
// 切片 10 引入的 TargetFileID 精确关联(那时节点在上传请求同步阶段就已经
// 存在;现在节点在 worker 完成前根本不存在)。
type Task struct {
	UserID    uuid.UUID
	SHA256    string
	Path      string // 目标虚拟路径,如 "/文档/收据/9月.pdf",worker 消费时用它定位落地位置
	SizeBytes uint64

	// Overwrite 为 true 时,落地使用 files.PutFile(覆盖写);false(Web 端上传
	// 恒为此值)时使用 files.CreateFile(撞同名报错)。只有 S3 PutObject 路径
	// (docs/slices/26-s3-object-read-write.md §3.2)传 true。
	Overwrite bool
}

// Service 持有上传缓存目录的准入计数器和 upload_tasks 表的读写。Dir/MaxBytes/
// DB 必须显式设置;TasksTable/Now 未设置时取默认值,和 devices.Service 同一个
// 注入风格,测试用 zvtest_ 前缀表和 t.TempDir()。
type Service struct {
	Dir      string
	MaxBytes uint64
	DB       *database.DB

	// TasksTable 默认是 "upload_tasks"。测试指向 zvtest_<pid>_<n>_ 前缀表。
	TasksTable string

	// Now 默认是 time.Now。
	Now func() time.Time

	filesMu      sync.Mutex
	cleanupFiles map[string]cleanupFile
	cleanupTasks map[uuid.UUID]Task

	mu        sync.Mutex
	usedBytes uint64
}

type resolved struct {
	db         *database.DB
	tasksTable string
	now        func() time.Time
}

func (s *Service) resolveDB() (*resolved, error) {
	if s.DB == nil {
		return nil, errors.New("uploadcache: no database handle")
	}
	table := s.TasksTable
	if table == "" {
		table = defaultTasksTable
	}
	if !identifierPattern.MatchString(table) {
		return nil, fmt.Errorf("uploadcache: invalid tasks table name %q", table)
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	return &resolved{db: s.DB, tasksTable: table, now: now}, nil
}

// Path 返回按内容 + 用户隔离的缓存文件路径(决策 6:同一用户重复上传相同
// 内容只留一份物理文件,不同用户各自独立)。
func (s *Service) Path(sha256Hex string, userID uuid.UUID) string {
	return filepath.Join(s.Dir, fmt.Sprintf("%s_%s", sha256Hex, userID))
}

// Exists 判断某个用户是否已经在缓存里有这份内容的物理文件,免传快速路径用。
func (s *Service) Exists(sha256Hex string, userID uuid.UUID) bool {
	info, err := os.Stat(s.Path(sha256Hex, userID))
	return err == nil && info.Mode().IsRegular()
}

// StagedSize 返回已缓存内容的真实字节数。免传提交路径不信任客户端声明的
// 大小,以物理文件的真实大小为准。
func (s *Service) StagedSize(sha256Hex string, userID uuid.UUID) (size uint64, ok bool) {
	info, err := os.Stat(s.Path(sha256Hex, userID))
	if err != nil || !info.Mode().IsRegular() {
		return 0, false
	}
	return uint64(info.Size()), true
}

// OpenCached 打开 Path(sha256Hex, userID) 指向的缓存文件供读取,供
// internal/zonewrite 消费 upload_tasks 时把字节真正写进 zone(docs/slices/
// 10-zone-write.md §3.5)。调用方负责 Close。
func (s *Service) OpenCached(sha256Hex string, userID uuid.UUID) (*os.File, error) {
	f, err := os.Open(s.Path(sha256Hex, userID))
	if err != nil {
		return nil, fmt.Errorf("uploadcache: open cached file: %w", err)
	}
	return f, nil
}

// RemoveFileIfExists 删除 Path(sha256Hex, userID) 指向的物理缓存文件。
// removed 是这次调用是否真的删除了一个文件——同一个 (sha256, userID) 可能
// 被多行 upload_tasks 共享,调用方据此只在真的删除时才调用 Release,避免
// 同一份缓存占用被重复释放。
func (s *Service) RemoveFileIfExists(sha256Hex string, userID uuid.UUID) (removed bool, err error) {
	err = os.Remove(s.Path(sha256Hex, userID))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("uploadcache: remove cached file: %w", err)
}

// Release 减少准入计数器 size 字节,供 internal/zonewrite 消费完一行任务后
// 释放配额——和 Reserve 返回的 release 闭包做的是同一件事,只是这次调用发生
// 在异步 worker 的 goroutine 里,不是当初预占的那次 HTTP 请求内,拿不到那个
// 闭包。size 超过当前占用时截断到当前占用,不会减出负数。
func (s *Service) Release(size uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if size > s.usedBytes {
		size = s.usedBytes
	}
	s.usedBytes -= size
}

// Reserve 按声明大小做准入检查(决策 3):当前占用 + size 超过 MaxBytes 就
// 拒绝(ok=false,系统繁忙)。成功时返回的 release 必须在最终确定真实占用
// 大小后调用且只调用一次——校验失败/内容重复丢弃临时文件等场景,真实占用
// (actualSize)可能小于预占的声明值,甚至是 0。
func (s *Service) Reserve(size uint64) (release func(actualSize uint64), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.usedBytes > s.MaxBytes || size > s.MaxBytes-s.usedBytes {
		return nil, false
	}
	s.usedBytes += size
	reserved := size
	var once sync.Once
	return func(actualSize uint64) {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.usedBytes -= reserved
			s.usedBytes += actualSize
		})
	}, true
}

// Remaining 返回当前还能预占的字节数(MaxBytes 减去已占用),只读,给调用方
// 组织"放不下"这类错误文案用(docs/slices/51-sync-large-object-pull.md §2)。
// 返回值是一个瞬时快照:拿到之后别的上传随时可能占走这部分配额,所以它只能
// 用来解释已经发生的失败,不能替代 Reserve 做准入判断。
func (s *Service) Remaining() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.usedBytes >= s.MaxBytes {
		return 0
	}
	return s.MaxBytes - s.usedBytes
}

// StageFile 把 r 的内容流式写进缓存目录里的一个临时文件,同时计算 sha256 和
// md5(md5 只给 docs/slices/26-s3-object-read-write.md §1.5/§3.5 的 S3 ETag
// 立即展示用,不参与去重/校验判断——Web 端调用方可以直接忽略这个返回值)。
// limit 是硬顶(按 Content-Length 预占的声明字节数):实际读到超过 limit 的
// 字节视为客户端撒谎,返回 ErrSizeExceeded 并清理临时文件。调用方随后决定
// 生产上传通过 Upload.Stage 调用，以便把完整暂存的所有权交给 Upload.Close。
func (s *Service) StageFile(r io.Reader, limit uint64) (tmpPath, sha256Hex, md5Hex string, size uint64, err error) {
	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return "", "", "", 0, fmt.Errorf("uploadcache: create cache dir: %w", err)
	}
	tmp, err := os.CreateTemp(s.Dir, "stage-*")
	if err != nil {
		return "", "", "", 0, fmt.Errorf("uploadcache: create temp file: %w", err)
	}
	tmpPath = tmp.Name()

	sh, mh := sha256.New(), md5.New()
	limited := io.LimitReader(r, int64(limit)+1)
	var dst io.Writer = tmp
	if faultprobe.Enabled {
		dst = faultprobe.StageWriter{File: tmp}
	}
	n, copyErr := io.Copy(io.MultiWriter(dst, sh, mh), limited)
	closeErr := tmp.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		if faultprobe.Enabled {
			faultprobe.RecordError("cache.stage.failed", copyErr, map[string]any{"bytes": n, "name": filepath.Base(tmpPath), "remaining": s.Remaining()})
		}
		s.filesMu.Lock()
		s.discardOwnedLocked(tmpPath, uint64(n), "", uuid.Nil)
		s.filesMu.Unlock()
		return "", "", "", 0, fmt.Errorf("uploadcache: write staged file: %w", copyErr)
	}
	if uint64(n) > limit {
		s.filesMu.Lock()
		s.discardOwnedLocked(tmpPath, uint64(n), "", uuid.Nil)
		s.filesMu.Unlock()
		return "", "", "", 0, ErrSizeExceeded
	}
	if faultprobe.Enabled {
		faultprobe.Hit("cache.staged", map[string]any{"bytes": n, "remaining": s.Remaining()})
	}
	return tmpPath, hex.EncodeToString(sh.Sum(nil)), hex.EncodeToString(mh.Sum(nil)), uint64(n), nil
}

// CommitStaged 把临时文件确定性地落到 Path(sha256Hex, userID):目标已存在
// (同用户内容重复,决策 6)就丢弃临时文件,物理上只留一份;不存在就 rename
// 过去。这是 fixture 使用的低层文件操作，不建立请求或队列引用。
// Deprecated: 生产提交必须使用 Upload.Commit。
func (s *Service) CommitStaged(tmpPath, sha256Hex string, userID uuid.UUID) (alreadyExisted bool, err error) {
	dest := s.Path(sha256Hex, userID)
	if s.Exists(sha256Hex, userID) {
		os.Remove(tmpPath)
		return true, nil
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return false, fmt.Errorf("uploadcache: commit staged file: %w", err)
	}
	return false, nil
}

// DiscardStaged 是 fixture 的低层文件清理，不核销预留。
// Deprecated: 生产请求必须使用 Upload.Close。
func (s *Service) DiscardStaged(tmpPath string) {
	os.Remove(tmpPath)
}

// InsertTask 是低层 SQL 写入，仅供所有权锁内的 Commit/EnqueueCached 和 fixture 使用，
// 不单独保证物理文件存活。插入一行 upload_tasks(§3.3),不做去重判断——同一份内容被同一个
// 用户重复上传时,每次都各插一行(决策 8)。调用方(httpapi 上传 handler)在
// 调用这个方法之前应该已经用 PathQueued 排除了"同一个虚拟路径已经有其它
// 任务在排队"的情况(docs/slices/16-defer-file-commit.md §3.2)。
func (s *Service) InsertTask(ctx context.Context, t Task) error {
	return s.InsertTaskWithReceipt(ctx, t, nil)
}

// InsertTaskWithReceipt 将任务和调用方的持久回执在同一事务内创建，不获取缓存所有权锁。
// 生产调用必须位于 CommitWithReceipt/EnqueueCached 的所有权锁内；receipt 仅使用传入事务执行 SQL。
func (s *Service) InsertTaskWithReceipt(ctx context.Context, t Task, receipt func(*database.Tx, uuid.UUID) error) (result error) {
	if faultprobe.Enabled {
		defer func() {
			if result != nil {
				faultprobe.RecordError("queue.insert.failed", result, map[string]any{"path": t.Path})
			}
		}()
	}
	cfg, err := s.resolveDB()
	if err != nil {
		return err
	}
	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	id := idgen.New()
	_, err = tx.ExecContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (id, user_id, sha256, path, overwrite, size_bytes, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)", cfg.tasksTable),
		id[:], t.UserID[:], t.SHA256, t.Path, t.Overwrite, t.SizeBytes, cfg.now())
	if err != nil {
		return fmt.Errorf("uploadcache: insert task: %w", err)
	}
	if receipt != nil {
		if err := receipt(tx, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if perftrace.Enabled {
		perftrace.Event("task_enqueued", id.String(), t.Path, t.SizeBytes, "")
	}
	return nil
}

// PathQueued 判断 userID 是否已经有一行 upload_tasks 排队指向同一个虚拟
// path——上传接口在插入新任务之前用它做前置查重(docs/slices/
// 16-defer-file-commit.md §3.2),防止两个并发上传各自通过 files 树的查重、
// 最终却在 worker 阶段才互相冲突(那时只能静默丢弃其中一个,用户体验更差)。
func (s *Service) PathQueued(ctx context.Context, userID uuid.UUID, path string) (bool, error) {
	cfg, err := s.resolveDB()
	if err != nil {
		return false, err
	}
	var n int
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT COUNT(*) FROM `%s` WHERE user_id = ? AND path = ?", cfg.tasksTable), userID[:], path)
	if err := row.Scan(&n); err != nil {
		return false, fmt.Errorf("uploadcache: path queued: %w", err)
	}
	return n > 0, nil
}

// QueueStats 统计 upload_tasks 表里还没被 zonewrite.Service 消费掉的任务数
// 和累计字节数,供后台看板(docs/slices/11-admin-dashboard.md)的"上传队列"
// 卡片展示——这张表本身就是待处理队列,行数即积压量。
func (s *Service) QueueStats(ctx context.Context) (count int, bytes uint64, err error) {
	cfg, err := s.resolveDB()
	if err != nil {
		return 0, 0, err
	}
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM `%s`", cfg.tasksTable))
	if err := row.Scan(&count, &bytes); err != nil {
		return 0, 0, fmt.Errorf("uploadcache: queue stats: %w", err)
	}
	return count, bytes, nil
}

// Reconcile 是启动时对账(决策 11/§5.2):按 upload_tasks 表和缓存目录做一次
// 核对,重建准入计数器的初始值。调用方(cmd/zonevaultd)在开始监听前执行
// 一次,之后不再重复运行。
func (s *Service) Reconcile(ctx context.Context) error {
	cfg, err := s.resolveDB()
	if err != nil {
		return err
	}

	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id, user_id, sha256, size_bytes FROM `%s`", cfg.tasksTable))
	if err != nil {
		return fmt.Errorf("uploadcache: query tasks: %w", err)
	}
	type taskRow struct {
		id     uuid.UUID
		userID uuid.UUID
		sha256 string
		size   uint64
	}
	var tasks []taskRow
	for rows.Next() {
		var t taskRow
		if err := rows.Scan(&t.id, &t.userID, &t.sha256, &t.size); err != nil {
			rows.Close()
			return fmt.Errorf("uploadcache: scan task row: %w", err)
		}
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("uploadcache: iterate task rows: %w", err)
	}
	rows.Close()

	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return fmt.Errorf("uploadcache: create cache dir: %w", err)
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return fmt.Errorf("uploadcache: read cache dir: %w", err)
	}
	present := make(map[string]bool, len(entries))
	for _, e := range entries {
		// 单实例锁文件(lock.go)不是缓存文件,当孤儿删掉会让互斥失效。
		if !e.IsDir() && e.Name() != LockFileName {
			present[e.Name()] = true
		}
	}

	var usedBytes uint64
	matched := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		name := fmt.Sprintf("%s_%s", t.sha256, t.userID)
		if present[name] {
			if !matched[name] {
				usedBytes += t.size
				matched[name] = true
			}
			continue
		}
		if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s` WHERE id = ?", cfg.tasksTable), t.id[:]); err != nil {
			return fmt.Errorf("uploadcache: delete orphaned task row %s: %w", t.id, err)
		}
		log.Printf("uploadcache: startup reconcile: removed task row %s (%s), backing file %q missing", t.id, t.sha256, name)
	}
	for name := range present {
		if matched[name] {
			continue
		}
		if faultprobe.Enabled {
			if err := faultprobe.Check("cache.orphan-remove", map[string]any{"name": name}); err != nil {
				return err
			}
		}
		if err := os.Remove(filepath.Join(s.Dir, name)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("uploadcache: remove orphaned cache file %q: %w", name, err)
		}
		log.Printf("uploadcache: startup reconcile: removed cache file %q with no matching task row", name)
	}

	s.mu.Lock()
	s.usedBytes = usedBytes
	s.mu.Unlock()
	return nil
}

// TaskQueued 判断持久任务是否仍在队列，用于关联回执的安全清理。
func (s *Service) TaskQueued(ctx context.Context, id uuid.UUID) (bool, error) {
	cfg, err := s.resolveDB()
	if err != nil {
		return false, err
	}
	var n int
	err = cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM `%s` WHERE id = ?", cfg.tasksTable), id[:]).Scan(&n)
	return n > 0, err
}
