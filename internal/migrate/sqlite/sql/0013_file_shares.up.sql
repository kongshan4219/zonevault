-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `file_shares` (
  `file_id` BLOB NOT NULL CHECK (length(`file_id`) = 16),
  `token` TEXT COLLATE BINARY NOT NULL CHECK (length(`token`) <= 64),
  `expires_at` INTEGER NULL,
  `created_at` INTEGER NOT NULL,
  PRIMARY KEY (`file_id`)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS `uq_file_shares_token` ON `file_shares` (`token`);
