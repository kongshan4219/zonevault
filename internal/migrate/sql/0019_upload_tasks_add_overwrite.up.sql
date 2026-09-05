ALTER TABLE `upload_tasks`
  ADD COLUMN `overwrite` BOOLEAN NOT NULL DEFAULT FALSE COMMENT '为 TRUE 时落地使用 files.PutFile(覆盖写),FALSE 时使用 files.CreateFile(撞同名报错);仅 S3 PutObject 路径写 TRUE,Web 端上传恒为 FALSE(docs/slices/26-s3-object-read-write.md §3.2)' AFTER `path`;
