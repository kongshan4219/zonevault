CREATE TABLE IF NOT EXISTS `files` (
  `id`           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '节点主键,跨重启稳定,即 internal/files.Node.ID',
  `owner_id`     BIGINT UNSIGNED NOT NULL COMMENT '所属用户,对应 users.id,应用层维护,无外键约束',
  `parent_id`    BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '所属目录的 files.id;0 是根目录哨兵值(id 从 1 自增,0 不会是真实节点),不用 NULL 是为了让唯一索引能拦住根目录下的重名',
  `name`         VARCHAR(255)    NOT NULL COMMENT '文件/文件夹名,同目录下唯一',
  `type`         VARCHAR(16)     NOT NULL COMMENT 'folder 或 file',
  `size_bytes`   BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '文件夹恒为 0;文件是上传时已知的真实字节数,pending 期间也有值',
  `status`       VARCHAR(16)     NULL COMMENT '仅 type=file 有意义:pending 或 committed;文件夹这一列是 NULL',
  `content_id`   BIGINT UNSIGNED NULL COMMENT '仅 type=file 且 status=committed 有值,对应 zone_contents.id,应用层维护,无外键约束',
  `created_at`   DATETIME(3)     NOT NULL COMMENT '创建时间(UTC)',
  `modified_at`  DATETIME(3)     NOT NULL COMMENT '最近一次改名或移动的时间(UTC)',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_files_owner_parent_name` (`owner_id`, `parent_id`, `name`),
  CONSTRAINT `chk_files_type` CHECK (`type` IN ('folder','file')),
  CONSTRAINT `chk_files_status` CHECK (`status` IS NULL OR `status` IN ('pending','committed'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='按用户隔离的文件/文件夹节点树,internal/files.Service 内存树的耐久影子,parent_id 自引用(0=根目录)';
