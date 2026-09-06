ALTER TABLE `zone_contents`
  ADD COLUMN `id_uuid` BINARY(16) NULL COMMENT '过渡列:新主键,本迁移末尾重命名为 id' AFTER `id`,
  ADD COLUMN `device_id_uuid` BINARY(16) NULL COMMENT '过渡列:新 device_id,本迁移末尾重命名为 device_id' AFTER `device_id`;

-- BEGIN BACKFILL(仅生产环境需要重放,理由见 0022)
UPDATE `zone_contents` SET `id_uuid` = UUID_TO_BIN(UUID());
UPDATE `zone_contents` c
  JOIN `devices` d ON d.`id_old` = c.`device_id`
  SET c.`device_id_uuid` = d.`id`;
-- END BACKFILL

ALTER TABLE `zone_contents`
  DROP PRIMARY KEY,
  DROP COLUMN `device_id`,
  CHANGE COLUMN `id` `id_old` BIGINT UNSIGNED NOT NULL COMMENT '迁移前的自增主键,只留给 zone_content_segments/files/trashed_files 做值映射用,应用层不再读写;由 0033 统一清理',
  CHANGE COLUMN `id_uuid` `id` BINARY(16) NOT NULL COMMENT '内容账本主键(UUIDv7)',
  CHANGE COLUMN `device_id_uuid` `device_id` BINARY(16) NOT NULL COMMENT '写在哪块已登记设备上(UUID),对应 devices.id,应用层维护,无外键约束',
  ADD PRIMARY KEY (`id`);
