-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `schema_migrations` (
  `version` INTEGER NOT NULL CHECK (`version` >= 0),
  `name` TEXT COLLATE BINARY NOT NULL CHECK (length(`name`) <= 128),
  `checksum` TEXT COLLATE BINARY NOT NULL CHECK (length(`checksum`) <= 64),
  `state` TEXT NOT NULL CHECK (`state` IN ('RUNNING', 'SUCCEEDED', 'FAILED')),
  `error_text` TEXT NULL CHECK (length(`error_text`) <= 2000),
  `started_at` INTEGER NOT NULL,
  `finished_at` INTEGER NULL,
  PRIMARY KEY (`version`)
) STRICT;
