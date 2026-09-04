CREATE TABLE IF NOT EXISTS `failure_messages` (
  `id`         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `user_id`    BIGINT UNSIGNED NOT NULL COMMENT '触发失败的上传任务所有者,对应 users.id,应用层维护,无外键约束',
  `path`       VARCHAR(1024) NOT NULL COMMENT '失败时任务的目标路径(zonewrite.Task.Path)',
  `created_at` DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '失败发生时间',
  `read_at`    DATETIME(3) NULL COMMENT 'NULL 表示未读,展开消息面板时批量置为当前时间',
  PRIMARY KEY (`id`),
  KEY `idx_failure_messages_user_created_at` (`user_id`, `created_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='写入失败消息通知(docs/slices/24-write-failure-notifications.md):zonewrite 静默丢弃写入/落地失败时给触发失败的用户插入一行,只覆盖谁的/哪个路径/什么时候/读没读,不存原始错误文本';
