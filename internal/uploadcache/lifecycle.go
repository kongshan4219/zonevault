package uploadcache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/database"
	"zonevault/internal/faultprobe"
)

// Upload 独占请求的预留和暂存文件。请求必须 defer Close；成功入队在同一
// 所有权锁内转交文件并核销预留。句柄不供多个 goroutine 同时使用。
type Upload struct {
	cache    *Service
	release  func(uint64)
	path     string
	size     uint64
	closed   bool
	reserved uint64
}

// BeginUpload 建立请求所有权；流式接收不持有缓存所有权锁。
func (s *Service) BeginUpload(size uint64) (*Upload, bool) {
	release, ok := s.Reserve(size)
	if !ok {
		return nil, false
	}
	return &Upload{cache: s, release: release, reserved: size}, true
}

// Stage 流式接收一次文件，错误时的残留由缓存服务接管，不让路径失去所有者。
func (u *Upload) Stage(r io.Reader, limit uint64) (sha, md5 string, size uint64, err error) {
	if u.closed || u.path != "" {
		return "", "", 0, errors.New("uploadcache: upload already staged or closed")
	}
	if limit > u.reserved {
		limit = u.reserved
	}
	u.path, sha, md5, u.size, err = u.cache.StageFile(r, limit)
	return sha, md5, u.size, err
}

// Close 回滚尚未转交的文件；删除失败时转为已计费的待清理文件。重复调用无效。
func (u *Upload) Close() {
	if u.closed {
		return
	}
	u.cache.filesMu.Lock()
	defer u.cache.filesMu.Unlock()
	u.closeLocked()
}
func (u *Upload) closeLocked() {
	if u.closed {
		return
	}
	if u.path != "" {
		u.cache.discardOwnedLocked(u.path, u.size, "", uuid.Nil)
	}
	u.release(0)
	u.closed = true
	if faultprobe.Enabled {
		faultprobe.Hit("cache.closed", map[string]any{"remaining": u.cache.Remaining()})
	}
}

// Commit 将文件提交、入队和计费交接放在同一临界区，worker 无法在去重命中
// 与新引用入队之间删除源文件。失败时原请求仍负责回滚或转交待清理所有权。
func (u *Upload) Commit(ctx context.Context, task Task) error {
	return u.CommitWithReceipt(ctx, task, nil)
}

// CommitWithReceipt 在缓存所有权锁内原子入队并写入回执，然后交接物理文件和计费。
// receipt 只能使用传入事务执行 SQL，不能调用缓存、文件树、worker 或网络服务。
func (u *Upload) CommitWithReceipt(ctx context.Context, task Task, receipt func(*database.Tx, uuid.UUID) error) (result error) {
	s := u.cache
	s.filesMu.Lock()
	defer func() {
		s.filesMu.Unlock()
		if result != nil {
			s.retryRollback()
		}
	}()
	if u.closed || u.path == "" {
		return errors.New("uploadcache: no staged upload")
	}
	task.SizeBytes = u.size
	dest := s.Path(task.SHA256, task.UserID)
	existed := s.Exists(task.SHA256, task.UserID)
	if !existed {
		if err := os.Rename(u.path, dest); err != nil {
			u.closeLocked()
			return fmt.Errorf("uploadcache: commit staged file: %w", err)
		}
		u.path = dest
		if faultprobe.Enabled {
			faultprobe.Hit("cache.renamed", map[string]any{"bytes": u.size, "remaining": s.Remaining()})
		}
	}
	if err := s.InsertTaskWithReceipt(ctx, task, receipt); err != nil {
		if !existed {
			// SQL 失败/取消可能使提交结果未知。先将新文件转交缓存服务并计费，
			// 重试清理用独立查询检查所有队列引用，绝不凭请求错误删除潜在已提交引用。
			s.retainCleanupLocked(dest, u.size, task.SHA256, task.UserID)
			u.path = ""
		}
		u.closeLocked()
		return err
	}
	if faultprobe.Enabled {
		faultprobe.Hit("queue.committed", map[string]any{"bytes": u.size, "remaining": s.Remaining()})
	}
	if existed {
		// 待清理内容被新任务重新引用：转交现有计费，不能再由清理器删除。
		delete(s.cleanupFiles, dest)
		u.closeLocked()
	} else {
		u.path = ""
		u.release(u.size)
		u.closed = true
	}
	return nil
}

// CommitPart 将暂存交给已存在的分段会话。替换与配额交接共用所有权锁，
// 删除旧段的计费发生在原子替换之后；后续元数据失败由会话保留物理所有权。
func (u *Upload) CommitPart(id uuid.UUID, number int) error {
	s := u.cache
	s.filesMu.Lock()
	defer s.filesMu.Unlock()
	if u.closed || u.path == "" || number < 1 || number > 10000 {
		return errors.New("uploadcache: invalid multipart publication")
	}
	dest := filepath.Join(s.Dir, "multipart", id.String(), strconv.Itoa(number))
	if err := os.MkdirAll(filepath.Dir(dest), 0750); err != nil {
		return err
	}
	var oldSize uint64
	if info, err := os.Stat(dest); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("uploadcache: part is not a regular file")
		}
		oldSize = uint64(info.Size())
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(u.path, dest); err != nil {
		return err
	}
	u.path = ""
	u.release(u.size)
	u.closed = true
	s.Release(oldSize)
	return nil
}

// ErrCacheMiss 表示免传提交时源文件已经不在缓存中。
var ErrCacheMiss = errors.New("uploadcache: cache miss")

// EnqueueCached 在所有权锁内重新读取真实大小并入队，免传检查不是持久引用。
func (s *Service) EnqueueCached(ctx context.Context, task Task) (uint64, error) {
	s.filesMu.Lock()
	defer s.filesMu.Unlock()
	size, ok := s.StagedSize(task.SHA256, task.UserID)
	if !ok {
		return 0, ErrCacheMiss
	}
	task.SizeBytes = size
	if err := s.InsertTask(ctx, task); err != nil {
		return 0, err
	}
	delete(s.cleanupFiles, s.Path(task.SHA256, task.UserID))
	return size, nil
}

type cleanupFile struct {
	size uint64
	sha  string
	user uuid.UUID
}

// retainCleanupLocked 把未计费的残留转交缓存服务。目录本身是重启后的恢复入口：
// 启动对账先处理无任务文件，任何删除错误都会阻止开始监听。
func (s *Service) retainCleanupLocked(path string, size uint64, sha string, user uuid.UUID) {
	if s.cleanupFiles == nil {
		s.cleanupFiles = make(map[string]cleanupFile)
	}
	if _, exists := s.cleanupFiles[path]; exists {
		return
	}
	s.cleanupFiles[path] = cleanupFile{size: size, sha: sha, user: user}
	s.mu.Lock()
	s.usedBytes += size
	s.mu.Unlock()
}
func (s *Service) discardOwnedLocked(path string, size uint64, sha string, user uuid.UUID) {
	if err := faultprobe.Remove("cache.discard-remove", path); err != nil && !os.IsNotExist(err) {
		s.retainCleanupLocked(path, size, sha, user)
	}
}

// RetryCleanup 重试服务接管的残留和已处理任务。只释放成功删除的物理字节，
// 查询失败保持所有者与计费。worker 每轮（包括空队列）调用，避免常驻进程永久遗留。
func (s *Service) RetryCleanup(ctx context.Context) error {
	s.filesMu.Lock()
	defer s.filesMu.Unlock()
	var result error
	for path, f := range s.cleanupFiles {
		if f.sha != "" {
			shared, err := s.hasTaskReferences(ctx, f.sha, f.user, uuid.Nil)
			if err != nil {
				result = errors.Join(result, err)
				continue
			}
			if shared {
				delete(s.cleanupFiles, path)
				continue
			}
		}
		if err := faultprobe.Remove("cache.retry-remove", path); err != nil && !os.IsNotExist(err) {
			result = errors.Join(result, err)
			continue
		}
		s.Release(f.size)
		delete(s.cleanupFiles, path)
	}
	for id, task := range s.cleanupTasks {
		if err := s.finishTaskLocked(ctx, id, task); err != nil {
			result = errors.Join(result, err)
		}
	}
	return result
}

func (s *Service) hasTaskReferences(ctx context.Context, sha string, user, exclude uuid.UUID) (bool, error) {
	cfg, err := s.resolveDB()
	if err != nil {
		return false, err
	}
	var count int
	err = cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM `%s` WHERE sha256 = ? AND user_id = ? AND id != ?", cfg.tasksTable), sha, user[:], exclude[:]).Scan(&count)
	return count > 0, err
}

// FinishTask 将已完成任务转为仅清理重试。删除缓存失败、引用查询失败或删除
// 队列行失败都保留队列所有者；同进程后续只重试清理，不重复写入或发送失败通知。
func (s *Service) FinishTask(ctx context.Context, id uuid.UUID, task Task) error {
	s.filesMu.Lock()
	defer s.filesMu.Unlock()
	if s.cleanupTasks == nil {
		s.cleanupTasks = make(map[uuid.UUID]Task)
	}
	s.cleanupTasks[id] = task
	return s.finishTaskLocked(ctx, id, task)
}
func (s *Service) finishTaskLocked(ctx context.Context, id uuid.UUID, task Task) error {
	cfg, err := s.resolveDB()
	if err != nil {
		return err
	}
	var exists int
	if err := cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM `%s` WHERE id = ?", cfg.tasksTable), id[:]).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		delete(s.cleanupTasks, id)
		return nil
	}
	// INSERT 返回错误但实际已提交时，worker 可能先于回滚检查到达。
	// 将待清理登记的已有计费交给队列，避免两个清理所有者重复释放同一文件。
	delete(s.cleanupFiles, s.Path(task.SHA256, task.UserID))
	shared, err := s.hasTaskReferences(ctx, task.SHA256, task.UserID, id)
	if err != nil {
		return err
	}
	if !shared {
		removed, err := s.RemoveFileIfExists(task.SHA256, task.UserID)
		if err != nil {
			return err
		}
		if removed {
			s.Release(task.SizeBytes)
		}
		if faultprobe.Enabled {
			faultprobe.Hit("cache.removed", map[string]any{"removed": removed, "remaining": s.Remaining()})
		}
	}
	if _, err = cfg.db.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s` WHERE id = ?", cfg.tasksTable), id[:]); err != nil {
		return err
	}
	delete(s.cleanupTasks, id)
	if faultprobe.Enabled {
		faultprobe.Hit("queue.removed", map[string]any{"remaining": s.Remaining()})
	}
	return nil
}

// retryRollback 在请求返回前尽力清理回滚残留，使用独立于已取消请求的有界上下文。
func (s *Service) retryRollback() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.RetryCleanup(ctx)
}
