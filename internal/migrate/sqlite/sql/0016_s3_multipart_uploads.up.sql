-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `s3_multipart_uploads` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `user_id` BLOB NOT NULL CHECK (length(`user_id`) = 16),
  `bucket_id` BLOB NOT NULL CHECK (length(`bucket_id`) = 16),
  `object_key` TEXT COLLATE BINARY NOT NULL CHECK (length(`object_key`) <= 1024),
  `created_at` INTEGER NOT NULL,
  PRIMARY KEY (`id`)
) STRICT;
