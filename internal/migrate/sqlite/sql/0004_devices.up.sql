-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `devices` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `device_id` TEXT COLLATE BINARY NOT NULL CHECK (length(`device_id`) <= 255),
  `device_path` TEXT COLLATE BINARY NOT NULL CHECK (length(`device_path`) <= 255),
  `serial` TEXT COLLATE BINARY NULL CHECK (length(`serial`) <= 255),
  `model` TEXT COLLATE BINARY NULL CHECK (length(`model`) <= 255),
  `vendor` TEXT COLLATE BINARY NULL CHECK (length(`vendor`) <= 255),
  `capacity_bytes` INTEGER NOT NULL CHECK (`capacity_bytes` >= 0),
  `zone_size_bytes` INTEGER NOT NULL CHECK (`zone_size_bytes` >= 0),
  `nr_zones` INTEGER NOT NULL CHECK (`nr_zones` >= 0),
  `max_open_zones` INTEGER NOT NULL CHECK (`max_open_zones` >= 0),
  `logical_block_size` INTEGER NOT NULL CHECK (`logical_block_size` >= 0),
  `registered_at` INTEGER NOT NULL,
  PRIMARY KEY (`id`)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS `uq_devices_device_id` ON `devices` (`device_id`);
