ALTER TABLE `devices`
  ADD COLUMN `id_uuid` BINARY(16) NULL COMMENT '过渡列:新主键,本迁移末尾重命名为 id' AFTER `id`;

-- BEGIN BACKFILL(仅生产环境需要重放,理由见 0022)
UPDATE `devices` SET `id_uuid` = UUID_TO_BIN(UUID());
-- END BACKFILL

ALTER TABLE `devices`
  DROP PRIMARY KEY,
  CHANGE COLUMN `id` `id_old` BIGINT UNSIGNED NOT NULL COMMENT '迁移前的自增主键,只留给 zone_contents 做值映射用,应用层不再读写;由 0033 统一清理',
  CHANGE COLUMN `id_uuid` `id` BINARY(16) NOT NULL COMMENT '设备主键(UUIDv7)',
  ADD PRIMARY KEY (`id`);
