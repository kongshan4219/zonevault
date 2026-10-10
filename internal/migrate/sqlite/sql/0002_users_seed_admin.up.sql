-- 初始管理员沿用现有登录契约；SQL 生成 UUIDv7，不依赖旧 MySQL 的 ID 转换。
INSERT INTO `users` (`id`, `username`, `password_hash`, `state`, `must_change_password`, `is_admin`, `failed_login_count`, `created_at`, `updated_at`)
VALUES (
  unhex(printf('%012x', CAST(unixepoch('subsec') * 1000 AS INTEGER)) || '7' || substr(hex(randomblob(2)), 2, 3) || '8' || substr(hex(randomblob(8)), 2, 15)),
  'admin', '$2a$10$SoUMtJZi8iYGNiq6FAra0eyg88FwNMWFXiRhhNahPUbGfx0q1i2Qm', 'ACTIVE', 0, 1, 0,
  CAST(unixepoch('subsec') * 1000 AS INTEGER), CAST(unixepoch('subsec') * 1000 AS INTEGER)
);
