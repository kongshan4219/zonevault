ALTER TABLE `s3_sync_targets`
  ADD COLUMN `schedule_enabled` TINYINT(1) NOT NULL DEFAULT 0
  COMMENT '是否开启定时同步,docs/slices/37-s3-scheduled-sync.md §1.3/§3.1,默认关闭'
  AFTER `region`,
  ADD COLUMN `schedule_interval_minutes` INT UNSIGNED NOT NULL DEFAULT 120
  COMMENT '定时间隔分钟数,30~10080 由应用层校验;schedule_enabled=0 时不参与任何判断'
  AFTER `schedule_enabled`;
