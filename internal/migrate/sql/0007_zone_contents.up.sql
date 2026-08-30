CREATE TABLE IF NOT EXISTS `zone_contents` (
  `id`          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '内容账本主键',
  `sha256`      CHAR(64)        NOT NULL COMMENT '内容哈希,小写十六进制',
  `size_bytes`  BIGINT UNSIGNED NOT NULL COMMENT '内容真实字节数',
  `device_id`   BIGINT UNSIGNED NOT NULL COMMENT '写在哪块已登记设备上,对应 devices.id,应用层维护,无外键约束',
  `status`      VARCHAR(16)     NOT NULL DEFAULT 'pending' COMMENT '写入状态:pending(写入前占位,可能是崩溃/失败残留) 或 committed(已确认写入成功)',
  `created_at`  DATETIME(3)     NOT NULL COMMENT '行创建(即开始写入)时间(UTC)',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_zone_contents_sha_size` (`sha256`, `size_bytes`),
  CONSTRAINT `chk_zone_contents_status` CHECK (`status` IN ('pending','committed'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='跨用户共享的内容账本:一份内容(按 sha256+size 去重)对应一行,写在哪些 zone/偏移见 zone_content_segments;pending 行是写入中途或崩溃/失败残留,启动时按 zone_content_segments 记录的 offset truncate 回滚后删除';
