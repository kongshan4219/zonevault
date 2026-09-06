ALTER TABLE `upload_tasks`
  ADD COLUMN `id_uuid` BINARY(16) NULL COMMENT '过渡列:新主键,本迁移末尾重命名为 id' AFTER `id`,
  ADD COLUMN `user_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 user_id,本迁移末尾重命名为 user_id' AFTER `user_id`;

-- BEGIN BACKFILL(仅生产环境需要重放,理由见 0022)
UPDATE `upload_tasks` SET `id_uuid` = UUID_TO_BIN(UUID());
UPDATE `upload_tasks` t
  JOIN `users` u ON u.`id_old` = t.`user_id`
  SET t.`user_id_uuid` = u.`id`;
-- END BACKFILL

ALTER TABLE `upload_tasks`
  DROP PRIMARY KEY,
  DROP INDEX `idx_upload_tasks_user_id`,
  DROP COLUMN `id`,
  DROP COLUMN `user_id`,
  CHANGE COLUMN `id_uuid` `id` BINARY(16) NOT NULL,
  CHANGE COLUMN `user_id_uuid` `user_id` BINARY(16) NOT NULL,
  ADD PRIMARY KEY (`id`),
  ADD KEY `idx_upload_tasks_user_id` (`user_id`);
