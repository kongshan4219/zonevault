ALTER TABLE `files`
  ADD COLUMN `is_public` TINYINT(1) NOT NULL DEFAULT 0 COMMENT '仅 type=file 的行可能为 1;type=folder 恒为 0,应用层保证,不加 CHECK 约束(docs/slices/29-public-file-links.md §5)' AFTER `content_id`;
