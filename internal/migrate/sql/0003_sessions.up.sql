CREATE TABLE IF NOT EXISTS `sessions` (
  `token_hash`  CHAR(64)        NOT NULL COMMENT '会话 token 的小写十六进制 SHA-256,原始 token 只出现在 Cookie 里',
  `user_id`     BIGINT UNSIGNED NOT NULL COMMENT '所属用户 id,对应 users.id,应用层维护,无外键约束',
  `expires_at`  DATETIME(3)     NOT NULL COMMENT '会话过期时间(UTC),登录后固定 12 小时,不支持刷新',
  `created_at`  DATETIME(3)     NOT NULL COMMENT '会话创建时间(UTC)',
  PRIMARY KEY (`token_hash`),
  KEY `idx_sessions_user_id` (`user_id`),
  KEY `idx_sessions_expires_at` (`expires_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin COMMENT='登录会话:token 哈希到用户的映射';
