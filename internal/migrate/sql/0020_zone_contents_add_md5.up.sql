ALTER TABLE `zone_contents`
  ADD COLUMN `md5` CHAR(32) NULL COMMENT '内容的 MD5(小写十六进制),只给 S3 协议的 ETag 展示用,不参与去重判断(去重键仍是 sha256+size_bytes);历史行为 NULL,ETag 此时输出空字符串(docs/slices/26-s3-object-read-write.md §3.5)' AFTER `sha256`;
