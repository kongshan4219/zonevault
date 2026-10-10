-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `zone_contents` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `sha256` TEXT COLLATE BINARY NOT NULL CHECK (length(`sha256`) <= 64),
  `md5` TEXT COLLATE BINARY NULL CHECK (length(`md5`) <= 32),
  `size_bytes` INTEGER NOT NULL CHECK (`size_bytes` >= 0),
  `device_id` BLOB NOT NULL CHECK (length(`device_id`) = 16),
  `status` TEXT COLLATE BINARY NOT NULL DEFAULT 'pending' CHECK (length(`status`) <= 16 AND `status` IN ('pending', 'committed')),
  `created_at` INTEGER NOT NULL,
  PRIMARY KEY (`id`)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS `uq_zone_contents_sha_size` ON `zone_contents` (`sha256`, `size_bytes`);
