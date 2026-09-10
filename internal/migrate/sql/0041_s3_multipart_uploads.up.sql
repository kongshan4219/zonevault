CREATE TABLE `s3_multipart_uploads` (
  `id` BINARY(16) NOT NULL COMMENT '主键(UUIDv7),即 S3 协议 UploadId',
  `user_id` BINARY(16) NOT NULL COMMENT '发起会话的用户,对应 users.id,应用层维护',
  `bucket_id` BINARY(16) NOT NULL COMMENT '对应 buckets.id,应用层维护',
  `object_key` VARCHAR(1024) NOT NULL COMMENT '目标 key,规则同 PutObject(docs/slices/39-s3-multipart-upload.md §4)',
  `created_at` DATETIME(3) NOT NULL COMMENT 'UTC',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE `s3_multipart_parts` (
  `upload_id` BINARY(16) NOT NULL COMMENT '对应 s3_multipart_uploads.id,应用层维护',
  `part_number` INT UNSIGNED NOT NULL COMMENT '1-10000,应用层校验范围',
  `md5` CHAR(32) NOT NULL COMMENT '该分段内容的 MD5 十六进制,小写',
  `size_bytes` BIGINT UNSIGNED NOT NULL COMMENT '该分段的字节数',
  `created_at` DATETIME(3) NOT NULL COMMENT 'UTC,覆盖上传时更新为最新一次的时间',
  PRIMARY KEY (`upload_id`, `part_number`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
