CREATE TABLE IF NOT EXISTS `devices` (
  `id`                  BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '设备主键',
  `device_id`           VARCHAR(255)    NOT NULL COMMENT '稳定身份锚点:优先取 sysfs wwid 原始值(总线不同格式不同,不做归一化),取不到时回退设备序列号;登记后不再变化',
  `device_path`         VARCHAR(255)    NOT NULL COMMENT '登记时刻探测到的设备路径,如 /dev/sda;仅供人读,不作身份判定,设备当前定位不到时用作兜底展示',
  `serial`              VARCHAR(255)    NULL COMMENT '序列号,探测不到时为 NULL',
  `model`               VARCHAR(255)    NULL COMMENT '型号,探测不到时为 NULL',
  `vendor`              VARCHAR(255)    NULL COMMENT '厂商,探测不到时为 NULL',
  `capacity_bytes`      BIGINT UNSIGNED NOT NULL COMMENT '容量(字节),来自 size × 512',
  `zone_size_bytes`     BIGINT UNSIGNED NOT NULL COMMENT 'Zone 大小(字节),来自 chunk_sectors × 512',
  `nr_zones`            INT UNSIGNED    NOT NULL COMMENT 'Zone 数量',
  `max_open_zones`      INT UNSIGNED    NOT NULL COMMENT '最大同时打开 Zone 数',
  `logical_block_size`  INT UNSIGNED    NOT NULL COMMENT '逻辑块大小(字节)',
  `registered_at`       DATETIME(3)     NOT NULL COMMENT '登记时间(UTC)',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_devices_device_id` (`device_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='已登记的存储设备:仅记录身份,不记录挂载状态——挂载点/文件系统/写入权限等均为实时探测,不落库';
