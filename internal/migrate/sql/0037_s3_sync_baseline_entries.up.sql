CREATE TABLE `s3_sync_baseline_entries` (
  `id`              BINARY(16)    NOT NULL COMMENT '主键(UUIDv7)',
  `target_id`       BINARY(16)    NOT NULL COMMENT '对应 s3_sync_targets.id,应用层维护',
  `object_key`      VARCHAR(1024) NOT NULL COMMENT '桶内 S3 key,完整原始值',
  `object_key_hash` CHAR(64) GENERATED ALWAYS AS (SHA2(`object_key`, 256)) STORED
    COMMENT '仅用于承载下面的唯一索引:真实 S3 key 最长 1024 字节,utf8mb4 编码下 (target_id, object_key) 组合索引会达到 4112 字节,超过 InnoDB 单个索引 3072 字节上限(实现阶段实测触发 MySQL Error 1071),改成对 object_key 做 SHA-256 定长摘要再建唯一索引;object_key 列本身仍然存取完整原始 key,这一列纯粹是内部去重机制,不是切片文档 §5.2 确认的字段,不影响任何已确认的接口/产品行为',
  `local_md5`       CHAR(32)      NULL     COMMENT '上次同步时本地内容 MD5;NULL = 当时本地没有这个 key。实现阶段改用 MD5 而不是切片文档 §5.2 原先写的 sha256:真实 S3 单对象 ETag 就是内容 MD5,这样能直接和远端 ETag 比较判定真冲突,不用整份下载内容重算——只是内部比较用的哈希算法选择,不影响任何已确认的产品行为/接口字段',
  `remote_etag`     VARCHAR(64)   NULL     COMMENT '上次同步时远端 ETag(含引号原样存,分段上传的 ETag 形如 "xxx-N");NULL = 当时远端没有这个 key',
  `updated_at`      DATETIME(3)   NOT NULL COMMENT '该行最后一次刷新时间',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_s3_sync_baseline_target_key` (`target_id`, `object_key_hash`),
  KEY `idx_s3_sync_baseline_target_id` (`target_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='双向镜像删除用的基线快照(docs/slices/36-s3-bucket-sync.md §1.4.1/§5.2):一行对应一个目标下的一个 key';
