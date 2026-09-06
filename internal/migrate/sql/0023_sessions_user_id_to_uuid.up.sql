ALTER TABLE `sessions`
  ADD COLUMN `user_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 user_id,本迁移末尾重命名为 user_id' AFTER `user_id`;

-- BEGIN BACKFILL(仅生产环境需要重放,理由见 0022)
UPDATE `sessions` s
  JOIN `users` u ON u.`id_old` = s.`user_id`
  SET s.`user_id_uuid` = u.`id`;
-- END BACKFILL

ALTER TABLE `sessions`
  DROP INDEX `idx_sessions_user_id`,
  DROP COLUMN `user_id`,
  CHANGE COLUMN `user_id_uuid` `user_id` BINARY(16) NOT NULL COMMENT '所属用户 id(UUID),对应 users.id,应用层维护,无外键约束',
  ADD KEY `idx_sessions_user_id` (`user_id`);
