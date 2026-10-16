package s3sync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"
	"zonevault/internal/database"
	"zonevault/internal/files"
	"zonevault/internal/uploadcache"
)

func (cfg *resolved) publicationsTable() string {
	return strings.TrimSuffix(cfg.baselineTable, defaultBaselineTable) + "s3_sync_publications"
}

// InstallPublisher 必须在后台 worker 启动前装配；重启后也能识别持久回执。
func (s *Service) InstallPublisher() { s.ZoneWrite.PublishTask = s.publishTask }

func (s *Service) publishTask(ctx context.Context, taskID, ownerID uuid.UUID, parentID *uuid.UUID, name string, size int64, contentID uuid.UUID) (bool, *files.Error) {
	cfg, err := s.resolve()
	if err != nil {
		return true, &files.Error{Code: files.CodeInternal, Err: err}
	}
	var expectedID, expectedContent []byte
	var state int
	err = cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT expected_id, expected_content_id, state FROM `%s` WHERE task_id = ?", cfg.publicationsTable()), taskID[:]).Scan(&expectedID, &expectedContent, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return true, &files.Error{Code: files.CodeInternal, Err: err}
	}
	if state == 1 {
		return true, nil
	} // 发布后清队列失败或崩溃，重放不得覆盖用户后续编辑。
	if state == 2 {
		return true, &files.Error{Code: files.CodeInternal, Err: errors.New("同步范围已改变，取消旧下载")}
	}
	var eid, ecid *uuid.UUID
	if len(expectedID) > 0 {
		v, e := uuid.FromBytes(expectedID)
		if e != nil {
			return true, &files.Error{Code: files.CodeInternal, Err: e}
		}
		eid = &v
	}
	if len(expectedContent) > 0 {
		v, e := uuid.FromBytes(expectedContent)
		if e != nil {
			return true, &files.Error{Code: files.CodeInternal, Err: e}
		}
		ecid = &v
	}
	_, ferr := s.Files.PublishConditional(ctx, ownerID, parentID, name, size, contentID, eid, ecid, func(tx *database.Tx) error {
		res, err := tx.ExecContext(ctx, fmt.Sprintf("UPDATE `%s` SET state = 1 WHERE task_id = ? AND state = 0 AND EXISTS (SELECT 1 FROM `%s` t WHERE t.id = target_id)", cfg.publicationsTable(), cfg.targetsTable), taskID[:])
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("同步发布回执已失效")
		}
		return nil
	})
	return true, ferr
}

// enqueueDownload 将版本前置条件、下载标识和任务绑定，不提前承诺本地发布。
func (s *Service) enqueueDownload(ctx context.Context, dc decideCtx, key, md5, etag string, task uploadcache.Task, expected *localObject, upload *uploadcache.Upload) error {
	var eid, ecid any
	if expected != nil {
		eid = expected.nodeID[:]
		ecid = expected.contentID[:]
	}
	return upload.CommitWithReceipt(ctx, task, func(tx *database.Tx, id uuid.UUID) error {
		_, err := tx.ExecContext(ctx, fmt.Sprintf("INSERT INTO `%s` (task_id,target_id,object_key,local_md5,remote_etag,expected_id,expected_content_id,state) VALUES (?,?,?,?,?,?,?,0) ON CONFLICT (target_id,object_key) DO UPDATE SET task_id=excluded.task_id,local_md5=excluded.local_md5,remote_etag=excluded.remote_etag,expected_id=excluded.expected_id,expected_content_id=excluded.expected_content_id,state=0", dc.cfg.publicationsTable()), id[:], dc.targetID[:], key, md5, etag, eid, ecid)
		return err
	})
}

// refreshLocalState 在同一个文件树锁区间读取当前节点、队列与持久回执。
// 网络请求之外取得该快照；worker 发布与用户文件改动不能插入三者之间。
func (s *Service) refreshLocalState(ctx context.Context, cfg *resolved, sc *syncContext, ownerID, targetID uuid.UUID) *Error {
	err := s.Files.InspectTree(ownerID, sc.bucketRootID, func(nodes map[string]files.Node) error {
		// 远端请求期间新增的本地路径也加入本轮键集合。
		keys := make(map[string]bool, len(sc.sortedKeys)+len(nodes))
		for _, key := range sc.sortedKeys {
			keys[key] = true
		}
		for key, node := range nodes {
			if node.Type == files.TypeFile {
				keys[key] = true
			}
		}
		sc.sortedKeys = sc.sortedKeys[:0]
		sc.localByKey = make(map[string]localObject)
		for key := range keys {
			sc.sortedKeys = append(sc.sortedKeys, key)
			node, exists := nodes[key]
			if exists && node.Type == files.TypeFile && node.ContentID != nil {
				md5, _, err := s.ZoneWrite.MD5ForContent(ctx, *node.ContentID)
				if err != nil {
					return err
				}
				sc.localByKey[key] = localObject{key: key, nodeID: node.ID, contentID: *node.ContentID, sizeBytes: node.SizeBytes, modifiedAt: node.ModifiedAt, md5: md5}
			}
			queued, err := s.UploadCache.PathQueued(ctx, ownerID, strings.TrimSuffix(sc.bucketRootPath, "/")+"/"+key)
			if err != nil {
				return err
			}
			sc.pendingKeys[key] = queued
			var taskID uuid.UUID
			var md5, etag string
			var state int
			err = cfg.db.QueryRowContext(ctx, fmt.Sprintf("SELECT task_id,local_md5,remote_etag,state FROM `%s` WHERE target_id = ? AND object_key = ?", cfg.publicationsTable()), targetID[:], key).Scan(&taskID, &md5, &etag, &state)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			// 冲突副本任务的路径与原 key 不同，仍须在队列清理前保护原 key。
			queued, err = s.UploadCache.TaskQueued(ctx, taskID)
			if err != nil {
				return err
			}
			sc.pendingKeys[key] = sc.pendingKeys[key] || queued
			if state == 1 {
				sc.baseline[key] = baselineRow{localMD5: strPtr(md5), remoteETag: strPtr(etag)}
				sc.publications[key] = taskID
			}
		}
		return nil
	})
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	sort.Strings(sc.sortedKeys)
	return nil
}

// promotePublications 在开始新动作前原子地把已确认发布的版本转成基线。
// 后续下载替换回执时也不会遗失上一份已发布版本的证据。
func (s *Service) promotePublications(ctx context.Context, cfg *resolved, sc *syncContext, targetID uuid.UUID) error {
	if len(sc.publications) == 0 {
		return nil
	}
	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, taskID := range sc.publications {
		if sc.pendingKeys[key] {
			continue
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf("INSERT INTO `%s` (id,target_id,object_key,local_md5,remote_etag,updated_at) SELECT task_id,target_id,object_key,local_md5,remote_etag,? FROM `%s` WHERE task_id = ? AND target_id = ? AND state = 1 ON CONFLICT(target_id,object_key) DO UPDATE SET local_md5=excluded.local_md5,remote_etag=excluded.remote_etag,updated_at=excluded.updated_at", cfg.baselineTable, cfg.publicationsTable()), cfg.now(), taskID[:], targetID[:])
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s` WHERE task_id = ? AND state = 1", cfg.publicationsTable()), taskID[:]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// prunePublications 在启动清理时移除已结束的失败/撤销回执；在途任务保留撤销标记。
func (s *Service) prunePublications(ctx context.Context, cfg *resolved) error {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf("SELECT task_id FROM `%s` p WHERE state != 1 OR NOT EXISTS (SELECT 1 FROM `%s` t WHERE t.id = p.target_id)", cfg.publicationsTable(), cfg.targetsTable))
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		queued, err := s.UploadCache.TaskQueued(ctx, id)
		if err != nil {
			return err
		}
		if queued {
			continue
		}
		if _, err := cfg.db.ExecContext(ctx, fmt.Sprintf("DELETE FROM `%s` WHERE task_id = ? AND (state != 1 OR NOT EXISTS (SELECT 1 FROM `%s` t WHERE t.id = target_id))", cfg.publicationsTable(), cfg.targetsTable), id[:]); err != nil {
			return err
		}
	}
	return nil
}
