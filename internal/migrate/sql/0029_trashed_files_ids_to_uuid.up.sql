ALTER TABLE `trashed_files`
  ADD COLUMN `id_uuid` BINARY(16) NULL COMMENT '过渡列:新主键,本迁移末尾重命名为 id' AFTER `id`,
  ADD COLUMN `owner_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 owner_id,本迁移末尾重命名为 owner_id' AFTER `owner_id`,
  ADD COLUMN `batch_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 batch_id,本迁移末尾重命名为 batch_id' AFTER `batch_id`,
  ADD COLUMN `content_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 content_id,本迁移末尾重命名为 content_id' AFTER `content_id`;

-- BEGIN BACKFILL(仅生产环境需要重放,理由见 0022)
UPDATE `trashed_files` SET `id_uuid` = UUID_TO_BIN(UUID());
UPDATE `trashed_files` t
  JOIN `users` u ON u.`id_old` = t.`owner_id`
  SET t.`owner_id_uuid` = u.`id`;
UPDATE `trashed_files` t
  JOIN `zone_contents` c ON c.`id_old` = t.`content_id`
  SET t.`content_id_uuid` = c.`id`;
-- batch_id 从来不是真正的外键——删除发生时原 files 行已经被物理移出 files
-- 表,不存在可供 JOIN 的活行,历史上只是"恰好等于被删节点原来的 files.id"
-- 的一个分组标识(见 0014_trashed_files.up.sql 的列注释)。这里给每个历史
-- batch_id 分配一个新 UUID,同一个旧值内的所有行拿到同一个新值,分组语义
-- 不变,不要求这个新值和任何表有关联,和它迁移前的语义一致。
CREATE TEMPORARY TABLE `trashed_files_batch_map` (
  `batch_id`   BIGINT UNSIGNED NOT NULL PRIMARY KEY,
  `batch_uuid` BINARY(16)      NOT NULL
);
-- 注意:UUID_TO_BIN(UUID()) 不能和 SELECT DISTINCT 写在同一层——DISTINCT 是
-- 按整行(含 UUID() 这一列)去重,而 UUID() 每行都不一样,起不到"每个旧
-- batch_id 只分配一个新值"的效果,所以先在子查询里单独去重出 batch_id,
-- 外层再对每个已经唯一的 batch_id 生成一次 UUID。
INSERT INTO `trashed_files_batch_map` (`batch_id`, `batch_uuid`)
  SELECT `batch_id`, UUID_TO_BIN(UUID())
  FROM (SELECT DISTINCT `batch_id` FROM `trashed_files`) AS `distinct_batches`;
UPDATE `trashed_files` t
  JOIN `trashed_files_batch_map` m ON m.`batch_id` = t.`batch_id`
  SET t.`batch_id_uuid` = m.`batch_uuid`;
DROP TEMPORARY TABLE `trashed_files_batch_map`;
-- END BACKFILL

ALTER TABLE `trashed_files`
  DROP PRIMARY KEY,
  DROP INDEX `idx_trashed_files_owner_deleted_at`,
  DROP INDEX `idx_trashed_files_owner_batch`,
  DROP COLUMN `id`,
  DROP COLUMN `owner_id`,
  DROP COLUMN `batch_id`,
  DROP COLUMN `content_id`,
  CHANGE COLUMN `id_uuid` `id` BINARY(16) NOT NULL COMMENT '回收站行主键(UUIDv7),和 files.id 是两套独立的 id 空间',
  CHANGE COLUMN `owner_id_uuid` `owner_id` BINARY(16) NOT NULL COMMENT '所属用户(UUID),对应 users.id,应用层维护,无外键约束',
  CHANGE COLUMN `batch_id_uuid` `batch_id` BINARY(16) NOT NULL COMMENT '这次删除操作的标识(UUID):删除单个文件时是该文件原来在 files.id 里的值;删除目录时是该目录原来的 files.id。同一次目录删除产生的所有行共享这个值',
  CHANGE COLUMN `content_id_uuid` `content_id` BINARY(16) NOT NULL COMMENT '对应 zone_contents.id(UUID),应用层维护,无外键约束',
  ADD PRIMARY KEY (`id`),
  ADD KEY `idx_trashed_files_owner_deleted_at` (`owner_id`, `deleted_at`),
  ADD KEY `idx_trashed_files_owner_batch` (`owner_id`, `batch_id`);
