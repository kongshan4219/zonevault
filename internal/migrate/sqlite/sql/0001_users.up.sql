-- 切片 54：当前最终结构的 SQLite 基线，时间均为 UTC 毫秒整数。
CREATE TABLE IF NOT EXISTS `users` (
  `id` BLOB NOT NULL CHECK (length(`id`) = 16),
  `username` TEXT COLLATE BINARY NOT NULL CHECK (length(`username`) <= 64),
  `password_hash` TEXT COLLATE BINARY NOT NULL CHECK (length(`password_hash`) <= 255),
  `state` TEXT COLLATE BINARY NOT NULL DEFAULT 'ACTIVE' CHECK (length(`state`) <= 16 AND `state` IN ('ACTIVE', 'DISABLED')),
  `must_change_password` INTEGER NOT NULL DEFAULT 0 CHECK (`must_change_password` IN (0, 1)),
  `is_admin` INTEGER NOT NULL DEFAULT 0 CHECK (`is_admin` IN (0, 1)),
  `failed_login_count` INTEGER NOT NULL DEFAULT 0 CHECK (`failed_login_count` >= 0),
  `locked_until` INTEGER NULL,
  `last_login_at` INTEGER NULL,
  `created_at` INTEGER NOT NULL,
  `updated_at` INTEGER NOT NULL,
  PRIMARY KEY (`id`)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS `uq_users_username` ON `users` (`username`);
