package files

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"zonevault/internal/database"
)

// deleteIDsBatchSize 限制每条 SQL 的绑定参数数，不随目录或回收站规模增长。
// 500 低于 SQLite 的参数上限；分批只拆语句，不拆调用方的事务。
const deleteIDsBatchSize = 500

// deleteRowsByID 只接受事务，防止分批写入变成部分提交。表名由 resolve 校验，
// 列名由包内调用方固定为 id 或 file_id，不接收请求中的标识符。
func deleteRowsByID(ctx context.Context, tx *database.Tx, table, column string, ids []uuid.UUID) error {
	for start := 0; start < len(ids); start += deleteIDsBatchSize {
		batch := ids[start:min(start+deleteIDsBatchSize, len(ids))]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id[:]
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		query := fmt.Sprintf("DELETE FROM `%s` WHERE `%s` IN (%s)", table, column, placeholders)
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

// purgeTrashRows 保持彻底删除和过期清理原有的全有或全无语义；所有语句提交后
// 才更新内存镜像。调用方已持锁，并已按用户、批次或保留期筛选 ids。
func (s *Service) purgeTrashRows(ctx context.Context, cfg *resolved, ids []uuid.UUID) error {
	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if err := deleteRowsByID(ctx, tx, cfg.trashTable, "id", ids); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	for _, id := range ids {
		delete(s.trash, id)
	}
	return nil
}
