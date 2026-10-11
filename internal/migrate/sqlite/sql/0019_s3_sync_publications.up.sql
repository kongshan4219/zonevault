-- 同步下载的预期本地版本与持久发布回执；文件发布与 published 更新同事务提交。
CREATE TABLE IF NOT EXISTS `s3_sync_publications` (
 `task_id` BLOB NOT NULL PRIMARY KEY CHECK(length(`task_id`) = 16),
 `target_id` BLOB NOT NULL CHECK(length(`target_id`) = 16),
 `object_key` TEXT COLLATE BINARY NOT NULL CHECK(length(`object_key`) <= 1024),
 `local_md5` TEXT COLLATE BINARY NOT NULL CHECK(length(`local_md5`) = 32),
 `remote_etag` TEXT COLLATE BINARY NOT NULL CHECK(length(`remote_etag`) <= 64),
 `expected_id` BLOB NULL CHECK(length(`expected_id`) = 16),
 `expected_content_id` BLOB NULL CHECK(length(`expected_content_id`) = 16),
 `state` INTEGER NOT NULL DEFAULT 0 CHECK (`state` IN (0,1,2)),
 CHECK ((`expected_id` IS NULL) = (`expected_content_id` IS NULL))
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS `uq_s3_sync_publications_target_key` ON `s3_sync_publications` (`target_id`, `object_key`);
