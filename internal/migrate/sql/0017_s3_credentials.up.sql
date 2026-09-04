CREATE TABLE IF NOT EXISTS `s3_credentials` (
  `id`                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `user_id`           BIGINT UNSIGNED NOT NULL COMMENT '密钥所属用户,对应 users.id,应用层维护,无外键约束',
  `access_key_id`     VARCHAR(32)  NOT NULL COMMENT 'SigV4 鉴权靠这个反查 user_id 和 secret,全局唯一',
  `secret_access_key` VARCHAR(64)  NOT NULL COMMENT '明文存储(docs/slices/25-s3-endpoint-and-buckets.md §1.4 已确认决策):SigV4 验签要用明文重算 HMAC,不能像密码一样单向哈希',
  `note`              VARCHAR(64)  NULL COMMENT '用户自己填的备注,用于在只看得到 access_key_id 的列表里区分多个密钥的用途',
  `created_at`        DATETIME(3)  NOT NULL,
  `last_used_at`      DATETIME(3)  NULL COMMENT '每次 SigV4 验签成功后异步更新,NULL 表示从未使用过',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_s3_credentials_access_key_id` (`access_key_id`),
  KEY `idx_s3_credentials_user_id` (`user_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='S3 兼容接口的访问密钥(docs/slices/25-s3-endpoint-and-buckets.md):每个用户自助创建,SigV4 请求靠 access_key_id 反查 user_id 和 secret 明文完成鉴权';
