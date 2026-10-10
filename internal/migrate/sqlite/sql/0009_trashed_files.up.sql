-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `trashed_files` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `owner_id` BLOB NOT NULL CHECK (length(`owner_id`) = 16),
  `batch_id` BLOB NOT NULL CHECK (length(`batch_id`) = 16),
  `content_id` BLOB NOT NULL CHECK (length(`content_id`) = 16),
  `size_bytes` INTEGER NOT NULL CHECK (`size_bytes` >= 0),
  `modified_at` INTEGER NOT NULL,
  `full_path` TEXT NOT NULL,
  `origin_parent_path` TEXT COLLATE BINARY NOT NULL CHECK (length(`origin_parent_path`) <= 2048),
  `entry_type` TEXT COLLATE BINARY NOT NULL CHECK (length(`entry_type`) <= 16 AND `entry_type` IN ('file', 'folder')),
  `display_name` TEXT COLLATE BINARY NOT NULL CHECK (length(`display_name`) <= 255),
  `deleted_at` INTEGER NOT NULL,
  PRIMARY KEY (`id`)
) STRICT;
CREATE INDEX IF NOT EXISTS `idx_trashed_files_owner_deleted_at` ON `trashed_files` (`owner_id`, `deleted_at`);
CREATE INDEX IF NOT EXISTS `idx_trashed_files_owner_batch` ON `trashed_files` (`owner_id`, `batch_id`);
