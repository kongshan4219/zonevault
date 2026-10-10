-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `s3_sync_baseline_entries` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `target_id` BLOB NOT NULL CHECK (length(`target_id`) = 16),
  `object_key` TEXT COLLATE BINARY NOT NULL CHECK (length(`object_key`) <= 1024),
  `local_md5` TEXT COLLATE BINARY NULL CHECK (length(`local_md5`) <= 32),
  `remote_etag` TEXT COLLATE BINARY NULL CHECK (length(`remote_etag`) <= 64),
  `updated_at` INTEGER NOT NULL,
  PRIMARY KEY (`id`)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS `uq_s3_sync_baseline_target_key` ON `s3_sync_baseline_entries` (`target_id`, `object_key`);
CREATE INDEX IF NOT EXISTS `idx_s3_sync_baseline_target_id` ON `s3_sync_baseline_entries` (`target_id`);
