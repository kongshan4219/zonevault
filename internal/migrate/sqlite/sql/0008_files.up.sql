-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `files` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `owner_id` BLOB NOT NULL CHECK (length(`owner_id`) = 16),
  `parent_id` BLOB NOT NULL CHECK (length(`parent_id`) = 16),
  `name` TEXT COLLATE BINARY NOT NULL CHECK (length(`name`) <= 255),
  `type` TEXT COLLATE BINARY NOT NULL CHECK (length(`type`) <= 16 AND `type` IN ('folder', 'file')),
  `size_bytes` INTEGER NOT NULL DEFAULT 0 CHECK (`size_bytes` >= 0),
  `content_id` BLOB NULL CHECK (length(`content_id`) = 16),
  `created_at` INTEGER NOT NULL,
  `modified_at` INTEGER NOT NULL,
  PRIMARY KEY (`id`)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS `uq_files_owner_parent_name` ON `files` (`owner_id`, `parent_id`, `name`);
