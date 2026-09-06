ALTER TABLE `buckets`
  ADD COLUMN `id_uuid` BINARY(16) NULL COMMENT '过渡列:新主键,本迁移末尾重命名为 id' AFTER `id`,
  ADD COLUMN `owner_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 owner_id,本迁移末尾重命名为 owner_id' AFTER `owner_id`,
  ADD COLUMN `root_file_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 root_file_id,本迁移末尾重命名为 root_file_id' AFTER `root_file_id`;

-- BEGIN BACKFILL(仅生产环境需要重放,理由见 0022)
UPDATE `buckets` SET `id_uuid` = UUID_TO_BIN(UUID());
UPDATE `buckets` b
  JOIN `users` u ON u.`id_old` = b.`owner_id`
  SET b.`owner_id_uuid` = u.`id`;
UPDATE `buckets` b
  JOIN `files` f ON f.`id_old` = b.`root_file_id`
  SET b.`root_file_id_uuid` = f.`id`;
-- END BACKFILL

ALTER TABLE `buckets`
  DROP PRIMARY KEY,
  DROP INDEX `uq_buckets_root_file_id`,
  DROP COLUMN `id`,
  DROP COLUMN `owner_id`,
  DROP COLUMN `root_file_id`,
  CHANGE COLUMN `id_uuid` `id` BINARY(16) NOT NULL,
  CHANGE COLUMN `owner_id_uuid` `owner_id` BINARY(16) NOT NULL COMMENT '桶所属用户(UUID),对应 users.id,应用层维护,无外键约束',
  CHANGE COLUMN `root_file_id_uuid` `root_file_id` BINARY(16) NOT NULL COMMENT '绑定的目录节点(UUID),对应 files.id 且该节点 type=folder,应用层维护,无外键约束',
  ADD PRIMARY KEY (`id`),
  ADD UNIQUE KEY `uq_buckets_root_file_id` (`root_file_id`);
