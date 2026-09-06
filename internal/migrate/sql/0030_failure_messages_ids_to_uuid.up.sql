ALTER TABLE `failure_messages`
  ADD COLUMN `id_uuid` BINARY(16) NULL COMMENT '过渡列:新主键,本迁移末尾重命名为 id' AFTER `id`,
  ADD COLUMN `user_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 user_id,本迁移末尾重命名为 user_id' AFTER `user_id`;

-- BEGIN BACKFILL(仅生产环境需要重放,理由见 0022)
UPDATE `failure_messages` SET `id_uuid` = UUID_TO_BIN(UUID());
UPDATE `failure_messages` f
  JOIN `users` u ON u.`id_old` = f.`user_id`
  SET f.`user_id_uuid` = u.`id`;
-- END BACKFILL

ALTER TABLE `failure_messages`
  DROP PRIMARY KEY,
  DROP INDEX `idx_failure_messages_user_created_at`,
  DROP COLUMN `id`,
  DROP COLUMN `user_id`,
  CHANGE COLUMN `id_uuid` `id` BINARY(16) NOT NULL,
  CHANGE COLUMN `user_id_uuid` `user_id` BINARY(16) NOT NULL COMMENT '触发失败的上传任务所有者,对应 users.id,应用层维护,无外键约束',
  ADD PRIMARY KEY (`id`),
  ADD KEY `idx_failure_messages_user_created_at` (`user_id`, `created_at`);
