-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `failure_messages` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `user_id` BLOB NOT NULL CHECK (length(`user_id`) = 16),
  `kind` TEXT COLLATE BINARY NOT NULL DEFAULT 'write_failure' CHECK (length(`kind`) <= 32),
  `path` TEXT COLLATE BINARY NULL CHECK (length(`path`) <= 1024),
  `detail` TEXT COLLATE BINARY NULL CHECK (length(`detail`) <= 255),
  `created_at` INTEGER NOT NULL DEFAULT (CAST(unixepoch('subsec') * 1000 AS INTEGER)),
  `read_at` INTEGER NULL,
  PRIMARY KEY (`id`)
) STRICT;
CREATE INDEX IF NOT EXISTS `idx_failure_messages_user_created_at` ON `failure_messages` (`user_id`, `created_at`);
