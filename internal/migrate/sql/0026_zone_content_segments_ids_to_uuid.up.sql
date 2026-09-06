ALTER TABLE `zone_content_segments`
  ADD COLUMN `id_uuid` BINARY(16) NULL COMMENT '过渡列:新主键,本迁移末尾重命名为 id' AFTER `id`,
  ADD COLUMN `content_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 content_id,本迁移末尾重命名为 content_id' AFTER `content_id`;

-- BEGIN BACKFILL(仅生产环境需要重放,理由见 0022)
UPDATE `zone_content_segments` SET `id_uuid` = UUID_TO_BIN(UUID());
UPDATE `zone_content_segments` s
  JOIN `zone_contents` c ON c.`id_old` = s.`content_id`
  SET s.`content_id_uuid` = c.`id`;
-- END BACKFILL

ALTER TABLE `zone_content_segments`
  DROP PRIMARY KEY,
  DROP INDEX `idx_zone_content_segments_content`,
  DROP COLUMN `id`,
  DROP COLUMN `content_id`,
  CHANGE COLUMN `id_uuid` `id` BINARY(16) NOT NULL COMMENT '段主键(UUIDv7)',
  CHANGE COLUMN `content_id_uuid` `content_id` BINARY(16) NOT NULL COMMENT '对应 zone_contents.id(UUID),应用层维护,无外键约束',
  ADD PRIMARY KEY (`id`),
  ADD KEY `idx_zone_content_segments_content` (`content_id`, `segment_order`);
