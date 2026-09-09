ALTER TABLE `failure_messages`
  MODIFY COLUMN `path` VARCHAR(1024) NULL
  COMMENT '失败时任务的目标路径(zonewrite.Task.Path);kind=sync_failure 时为 NULL,改用 detail',
  ADD COLUMN `kind` VARCHAR(32) NOT NULL DEFAULT 'write_failure'
  COMMENT '消息类型(docs/slices/37-s3-scheduled-sync.md §4.3/§5.2):write_failure=既有的上传/落地静默失败,sync_failure=定时同步失败'
  AFTER `user_id`,
  ADD COLUMN `detail` VARCHAR(255) NULL
  COMMENT 'kind=sync_failure 时的目标描述(本地桶名 ↔ 外部桶名);kind=write_failure 时为 NULL'
  AFTER `path`;
