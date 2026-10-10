-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `zone_content_segments` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `content_id` BLOB NOT NULL CHECK (length(`content_id`) = 16),
  `segment_order` INTEGER NOT NULL CHECK (`segment_order` >= 0),
  `zone` INTEGER NOT NULL CHECK (`zone` >= 0),
  `offset` INTEGER NOT NULL CHECK (`offset` >= 0),
  `length` INTEGER NOT NULL CHECK (`length` >= 0),
  PRIMARY KEY (`id`)
) STRICT;
CREATE INDEX IF NOT EXISTS `idx_zone_content_segments_content` ON `zone_content_segments` (`content_id`, `segment_order`);
