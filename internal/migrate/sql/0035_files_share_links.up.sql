CREATE TABLE `file_shares` (
  `file_id`     BINARY(16)  NOT NULL COMMENT '主键,直接是 files.id,应用层维护,无外键约束',
  `token`       CHAR(64)    NOT NULL COMMENT '分享链接 /public/s/{token} 的路径参数,64 位十六进制,明文存储',
  `expires_at`  DATETIME    NULL     COMMENT 'NULL 表示永久有效',
  `created_at`  DATETIME    NOT NULL COMMENT '生成/最近一次重新生成的时间(UTC)',
  PRIMARY KEY (`file_id`),
  UNIQUE KEY `uq_file_shares_token` (`token`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='文件分享链接:一个 file_id 至多一条活跃记录,替代 files.is_public(切片33)';

-- 把存量 is_public=1 的行迁移成分享记录:永久有效(NULL),token 用 MySQL
-- 8.4 自带的 RANDOM_BYTES 逐行生成,不需要应用层代码介入这次迁移。
INSERT INTO `file_shares` (`file_id`, `token`, `expires_at`, `created_at`)
SELECT `id`, LOWER(HEX(RANDOM_BYTES(32))), NULL, NOW()
FROM `files` WHERE `is_public` = 1;

ALTER TABLE `files` DROP COLUMN `is_public`;
