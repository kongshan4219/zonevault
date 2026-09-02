ALTER TABLE `files`
  ADD COLUMN `deleted_at` DATETIME(3) NULL COMMENT '非 NULL 表示这一行在回收站里(软删除时间);物理行仍在,parent_id 不变' AFTER `modified_at`,
  ADD COLUMN `active_name` VARCHAR(255)
    GENERATED ALWAYS AS (CASE WHEN `deleted_at` IS NULL THEN `name` ELSE NULL END) STORED
    COMMENT '存活时等于 name,已删除时恒为 NULL;唯一索引靠它绕开"回收站同名占位"问题——MySQL 唯一索引里 NULL 互不判重',
  DROP INDEX `uq_files_owner_parent_name`,
  ADD UNIQUE KEY `uq_files_owner_parent_active_name` (`owner_id`, `parent_id`, `active_name`);
