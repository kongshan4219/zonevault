-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `sessions` (
  `token_hash` TEXT COLLATE BINARY NOT NULL CHECK (length(`token_hash`) <= 64),
  `user_id` BLOB NOT NULL CHECK (length(`user_id`) = 16),
  `expires_at` INTEGER NOT NULL,
  `created_at` INTEGER NOT NULL,
  PRIMARY KEY (`token_hash`)
) STRICT;
CREATE INDEX IF NOT EXISTS `idx_sessions_user_id` ON `sessions` (`user_id`);
CREATE INDEX IF NOT EXISTS `idx_sessions_expires_at` ON `sessions` (`expires_at`);
