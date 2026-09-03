ALTER TABLE `files`
  DROP INDEX `uq_files_owner_parent_active_name`,
  DROP COLUMN `active_name`,
  DROP COLUMN `deleted_at`,
  ADD UNIQUE KEY `uq_files_owner_parent_name` (`owner_id`, `parent_id`, `name`);
