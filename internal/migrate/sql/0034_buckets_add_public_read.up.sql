ALTER TABLE `buckets`
  ADD COLUMN `public_read` TINYINT(1) NOT NULL DEFAULT 0
  COMMENT '桶级公开读：0 关闭，1 允许匿名读取对象';
