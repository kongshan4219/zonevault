CREATE TABLE IF NOT EXISTS `users` (
  `id`                   BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '用户主键,登录成功后所有关联/更新都以此为键',
  `username`             VARCHAR(64)  NOT NULL COMMENT '登录用户名,允许任意 Unicode(含中文);唯一键,原样字节精确匹配,不做大小写折叠或规范化',
  `password_hash`        VARCHAR(255) NOT NULL COMMENT 'bcrypt 哈希,不落明文密码',
  `state`                VARCHAR(16)  NOT NULL DEFAULT 'ACTIVE' COMMENT '账号状态,ACTIVE 或 DISABLED',
  `must_change_password` BOOLEAN      NOT NULL DEFAULT FALSE COMMENT '为 TRUE 时登录返回 403 PASSWORD_RESET_REQUIRED',
  `failed_login_count`   INT UNSIGNED NOT NULL DEFAULT 0 COMMENT '连续登录失败次数,登录成功后清零',
  `locked_until`         DATETIME(3)  NULL COMMENT '锁定截止时间(UTC),NULL 表示未锁定',
  `last_login_at`        DATETIME(3)  NULL COMMENT '最近一次登录成功时间(UTC)',
  `created_at`           DATETIME(3)  NOT NULL COMMENT '行创建时间(UTC)',
  `updated_at`           DATETIME(3)  NOT NULL COMMENT '行最近更新时间(UTC)',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_users_username` (`username`),
  CONSTRAINT `chk_users_state` CHECK (`state` IN ('ACTIVE','DISABLED'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin COMMENT='系统用户账号';
