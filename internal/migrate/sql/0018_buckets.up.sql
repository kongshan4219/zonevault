CREATE TABLE IF NOT EXISTS `buckets` (
  `id`            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `owner_id`      BIGINT UNSIGNED NOT NULL COMMENT '桶所属用户,对应 users.id,应用层维护,无外键约束',
  `name`          VARCHAR(63)  NOT NULL COMMENT 'S3 桶名,全局唯一(路径风格寻址没有用户前缀),命名规则见 docs/slices/25-s3-endpoint-and-buckets.md §1.3',
  `root_file_id`  BIGINT UNSIGNED NOT NULL COMMENT '绑定的目录节点,对应 files.id 且该节点 type=folder,应用层维护,无外键约束',
  `created_at`    DATETIME(3)  NOT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_buckets_name` (`name`),
  UNIQUE KEY `uq_buckets_root_file_id` (`root_file_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='S3 桶与目录的绑定关系(docs/slices/25-s3-endpoint-and-buckets.md):桶内对象就是 root_file_id 指向目录下的 files 节点,root_file_id 唯一约束保证一个目录只能绑一个桶;嵌套包含关系无法用索引表达,由应用层校验';
