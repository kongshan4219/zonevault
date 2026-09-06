-- 0022~0032 把所有表的主键/外键列都从自增 BIGINT 换成了 UUID(BINARY(16))。
-- users/devices/zone_contents/files 四张表在各自的迁移里临时保留了
-- id_old(迁移前的自增主键),供后续迁移里的其它表按值 JOIN 出对应的新
-- UUID;依赖它们做值映射的表(sessions/upload_tasks/zone_content_segments/
-- files/trashed_files/failure_messages/s3_credentials/buckets)都已经完成
-- 迁移,这几列不再被任何地方读写,清理掉。
ALTER TABLE `users` DROP COLUMN `id_old`;
ALTER TABLE `devices` DROP COLUMN `id_old`;
ALTER TABLE `zone_contents` DROP COLUMN `id_old`;
ALTER TABLE `files` DROP COLUMN `id_old`;
