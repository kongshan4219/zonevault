-- Bookkeeping for every other migration file.
--
-- One row per NNNN_<name>.up.sql that this database has run. `checksum` is the
-- SHA-256 of the file as it was when it ran, which is what lets startup tell
-- an untouched schema apart from one whose source has drifted.
CREATE TABLE IF NOT EXISTS `schema_migrations` (
  `version`     INT UNSIGNED NOT NULL COMMENT 'NNNN prefix of the migration file',
  `name`        VARCHAR(128) NOT NULL COMMENT 'name part of the migration file',
  `checksum`    CHAR(64)     NOT NULL COMMENT 'lowercase hex SHA-256 of the file',
  `state`       ENUM('RUNNING','SUCCEEDED','FAILED') NOT NULL,
  `error_text`  TEXT         NULL COMMENT 'MySQL error when state is FAILED',
  `started_at`  DATETIME(3)  NOT NULL,
  `finished_at` DATETIME(3)  NULL,
  PRIMARY KEY (`version`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
