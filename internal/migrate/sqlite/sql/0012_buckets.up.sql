-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `buckets` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `owner_id` BLOB NOT NULL CHECK (length(`owner_id`) = 16),
  `name` TEXT COLLATE BINARY NOT NULL CHECK (length(`name`) <= 63),
  `root_file_id` BLOB NOT NULL CHECK (length(`root_file_id`) = 16),
  `created_at` INTEGER NOT NULL,
  `public_read` INTEGER NOT NULL DEFAULT 0 CHECK (`public_read` IN (0, 1)),
  PRIMARY KEY (`id`)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS `uq_buckets_name` ON `buckets` (`name`);
CREATE UNIQUE INDEX IF NOT EXISTS `uq_buckets_root_file_id` ON `buckets` (`root_file_id`);
