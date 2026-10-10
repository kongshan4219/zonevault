-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `upload_tasks` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `user_id` BLOB NOT NULL CHECK (length(`user_id`) = 16),
  `sha256` TEXT COLLATE BINARY NOT NULL CHECK (length(`sha256`) <= 64),
  `path` TEXT COLLATE BINARY NOT NULL CHECK (length(`path`) <= 1024),
  `overwrite` INTEGER NOT NULL DEFAULT 0 CHECK (`overwrite` IN (0, 1)),
  `size_bytes` INTEGER NOT NULL CHECK (`size_bytes` >= 0),
  `created_at` INTEGER NOT NULL,
  PRIMARY KEY (`id`)
) STRICT;
CREATE INDEX IF NOT EXISTS `idx_upload_tasks_user_id` ON `upload_tasks` (`user_id`);
