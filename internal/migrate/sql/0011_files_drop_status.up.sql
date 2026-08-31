ALTER TABLE `files`
  DROP CHECK `chk_files_status`,
  DROP COLUMN `status`;
