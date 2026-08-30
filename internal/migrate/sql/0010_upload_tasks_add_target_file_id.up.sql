ALTER TABLE `upload_tasks`
  ADD COLUMN `target_file_id` BIGINT UNSIGNED NULL COMMENT '对应 files.id,应用层维护;NULL 表示这一行是本列新增前插入的历史行,启动 Reconcile 会清理掉,不会尝试处理' AFTER `path`;
