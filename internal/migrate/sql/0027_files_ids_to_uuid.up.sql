ALTER TABLE `files`
  ADD COLUMN `id_uuid` BINARY(16) NULL COMMENT '过渡列:新主键,本迁移末尾重命名为 id' AFTER `id`,
  ADD COLUMN `owner_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 owner_id,本迁移末尾重命名为 owner_id' AFTER `owner_id`,
  ADD COLUMN `parent_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 parent_id,本迁移末尾重命名为 parent_id' AFTER `parent_id`,
  ADD COLUMN `content_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 content_id,本迁移末尾重命名为 content_id' AFTER `content_id`;

-- BEGIN BACKFILL(仅生产环境需要重放,理由见 0022)
UPDATE `files` SET `id_uuid` = UUID_TO_BIN(UUID());
UPDATE `files` f
  JOIN `users` u ON u.`id_old` = f.`owner_id`
  SET f.`owner_id_uuid` = u.`id`;
-- parent_id 自引用:此时 f.id/p.id 都还是旧的 BIGINT 列(还没重命名),按旧
-- 主键匹配,取对方已经算好的 id_uuid;0 是根目录哨兵值,映射成全零 UUID。
UPDATE `files` f
  JOIN `files` p ON p.`id` = f.`parent_id`
  SET f.`parent_id_uuid` = p.`id_uuid`
  WHERE f.`parent_id` <> 0;
UPDATE `files` SET `parent_id_uuid` = UUID_TO_BIN('00000000-0000-0000-0000-000000000000') WHERE `parent_id` = 0;
UPDATE `files` f
  JOIN `zone_contents` c ON c.`id_old` = f.`content_id`
  SET f.`content_id_uuid` = c.`id`
  WHERE f.`content_id` IS NOT NULL;
-- END BACKFILL

ALTER TABLE `files`
  DROP PRIMARY KEY,
  DROP INDEX `uq_files_owner_parent_name`,
  DROP COLUMN `owner_id`,
  DROP COLUMN `parent_id`,
  DROP COLUMN `content_id`,
  CHANGE COLUMN `id` `id_old` BIGINT UNSIGNED NOT NULL COMMENT '迁移前的自增主键,只留给 buckets 做值映射用,应用层不再读写;由 0033 统一清理',
  CHANGE COLUMN `id_uuid` `id` BINARY(16) NOT NULL COMMENT '节点主键(UUIDv7),跨重启稳定,即 internal/files.Node.ID',
  CHANGE COLUMN `owner_id_uuid` `owner_id` BINARY(16) NOT NULL COMMENT '所属用户(UUID),对应 users.id,应用层维护,无外键约束',
  CHANGE COLUMN `parent_id_uuid` `parent_id` BINARY(16) NOT NULL COMMENT '所属目录的 files.id;全零 UUID(00000000-0000-0000-0000-000000000000)是根目录哨兵值,不用 NULL 是为了让唯一索引能拦住根目录下的重名',
  CHANGE COLUMN `content_id_uuid` `content_id` BINARY(16) NULL COMMENT '仅 type=file 且 status=committed 有值(UUID),对应 zone_contents.id,应用层维护,无外键约束',
  ADD PRIMARY KEY (`id`),
  ADD UNIQUE KEY `uq_files_owner_parent_name` (`owner_id`, `parent_id`, `name`);
