-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `s3_sync_targets` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `owner_id` BLOB NOT NULL CHECK (length(`owner_id`) = 16),
  `bucket_id` BLOB NOT NULL CHECK (length(`bucket_id`) = 16),
  `endpoint` TEXT COLLATE BINARY NOT NULL CHECK (length(`endpoint`) <= 255),
  `remote_bucket` TEXT COLLATE BINARY NOT NULL CHECK (length(`remote_bucket`) <= 63),
  `region` TEXT COLLATE BINARY NOT NULL DEFAULT 'us-east-1' CHECK (length(`region`) <= 64),
  `schedule_enabled` INTEGER NOT NULL DEFAULT 0 CHECK (`schedule_enabled` IN (0, 1)),
  `schedule_interval_minutes` INTEGER NOT NULL DEFAULT 120 CHECK (`schedule_interval_minutes` >= 0),
  `access_key_id` TEXT COLLATE BINARY NOT NULL CHECK (length(`access_key_id`) <= 128),
  `secret_access_key` TEXT COLLATE BINARY NOT NULL CHECK (length(`secret_access_key`) <= 256),
  `last_sync_at` INTEGER NULL,
  `last_sync_failed` INTEGER NOT NULL DEFAULT 0 CHECK (`last_sync_failed` IN (0, 1)),
  `created_at` INTEGER NOT NULL,
  PRIMARY KEY (`id`)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS `uq_s3_sync_targets_bucket_id` ON `s3_sync_targets` (`bucket_id`);
CREATE INDEX IF NOT EXISTS `idx_s3_sync_targets_owner_id` ON `s3_sync_targets` (`owner_id`);
