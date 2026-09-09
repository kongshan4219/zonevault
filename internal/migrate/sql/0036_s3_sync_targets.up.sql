CREATE TABLE `s3_sync_targets` (
  `id`                 BINARY(16)   NOT NULL COMMENT '主键(UUIDv7)',
  `owner_id`           BINARY(16)   NOT NULL COMMENT '对应 users.id,应用层维护,无外键约束',
  `bucket_id`          BINARY(16)   NOT NULL COMMENT '对应 buckets.id,应用层维护,无外键约束',
  `endpoint`           VARCHAR(255) NOT NULL COMMENT '外部 S3 端点,含协议前缀',
  `remote_bucket`      VARCHAR(63)  NOT NULL COMMENT '外部桶名称',
  `access_key_id`      VARCHAR(128) NOT NULL COMMENT '外部访问密钥 ID,外部服务格式不定,放宽到 128',
  `secret_access_key`  VARCHAR(256) NOT NULL COMMENT '外部密钥,明文存储(docs/slices/36-s3-bucket-sync.md §4.2 已确认)',
  `last_sync_at`       DATETIME(3)  NULL     COMMENT 'NULL 表示从未执行过,是首次同步判定依据(§3.2)',
  `last_sync_failed`   TINYINT(1)   NOT NULL DEFAULT 0 COMMENT '上次执行是否存在失败项',
  `created_at`         DATETIME(3)  NOT NULL COMMENT 'UTC',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_s3_sync_targets_bucket_id` (`bucket_id`),
  KEY `idx_s3_sync_targets_owner_id` (`owner_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='S3 桶双向同步目标配置(docs/slices/36-s3-bucket-sync.md §5.1):一个本地桶只能配一个同步目标';
