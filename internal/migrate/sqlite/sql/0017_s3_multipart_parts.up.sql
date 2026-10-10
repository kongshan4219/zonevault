-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `s3_multipart_parts` (
  `upload_id` BLOB NOT NULL CHECK (length(`upload_id`) = 16),
  `part_number` INTEGER NOT NULL CHECK (`part_number` >= 0 AND `part_number` BETWEEN 1 AND 10000),
  `md5` TEXT COLLATE BINARY NOT NULL CHECK (length(`md5`) <= 32),
  `size_bytes` INTEGER NOT NULL CHECK (`size_bytes` >= 0),
  `created_at` INTEGER NOT NULL,
  PRIMARY KEY (`upload_id`, `part_number`)
) STRICT;
