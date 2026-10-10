-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `s3_credentials` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `user_id` BLOB NOT NULL CHECK (length(`user_id`) = 16),
  `access_key_id` TEXT COLLATE BINARY NOT NULL CHECK (length(`access_key_id`) <= 32),
  `secret_access_key` TEXT COLLATE BINARY NOT NULL CHECK (length(`secret_access_key`) <= 64),
  `note` TEXT COLLATE BINARY NULL CHECK (length(`note`) <= 64),
  `created_at` INTEGER NOT NULL,
  `last_used_at` INTEGER NULL,
  PRIMARY KEY (`id`)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS `uq_s3_credentials_access_key_id` ON `s3_credentials` (`access_key_id`);
CREATE INDEX IF NOT EXISTS `idx_s3_credentials_user_id` ON `s3_credentials` (`user_id`);
