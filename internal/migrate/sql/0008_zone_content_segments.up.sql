CREATE TABLE IF NOT EXISTS `zone_content_segments` (
  `id`             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '段主键',
  `content_id`     BIGINT UNSIGNED NOT NULL COMMENT '对应 zone_contents.id,应用层维护,无外键约束',
  `segment_order`  INT UNSIGNED    NOT NULL COMMENT '从 0 开始,重建字节流时的拼接顺序',
  `zone`           BIGINT UNSIGNED NOT NULL COMMENT '目标设备 seq/ 下的 zone 编号',
  `offset`         BIGINT UNSIGNED NOT NULL COMMENT '这个 zone 文件内的起始字节偏移;写入前是计划起始位置,也是失败/崩溃回滚 truncate 的目标值',
  `length`         BIGINT UNSIGNED NOT NULL COMMENT '这一段的字节长度',
  PRIMARY KEY (`id`),
  KEY `idx_zone_content_segments_content` (`content_id`, `segment_order`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='zone_contents 一行可能跨多个 zone 的分段记录,一份内容对应若干行,按 segment_order 拼接';
