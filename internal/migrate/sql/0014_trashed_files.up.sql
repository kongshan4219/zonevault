CREATE TABLE IF NOT EXISTS `trashed_files` (
  `id`                 BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '回收站行主键,和 files.id 是两套独立的 id 空间',
  `owner_id`           BIGINT UNSIGNED NOT NULL COMMENT '所属用户,对应 users.id,应用层维护,无外键约束',
  `batch_id`           BIGINT UNSIGNED NOT NULL COMMENT '这次删除操作的标识:删除单个文件时是该文件原来在 files.id 里的值;删除目录时是该目录原来的 files.id。同一次目录删除产生的所有行共享这个值,前台按它分组合并显示,还原/彻底删除也按它寻址',
  `content_id`         BIGINT UNSIGNED NOT NULL COMMENT '对应 zone_contents.id,应用层维护,无外键约束',
  `size_bytes`         BIGINT UNSIGNED NOT NULL COMMENT '删除时的文件字节数快照',
  `modified_at`        DATETIME(3) NOT NULL COMMENT '文件删除前最后一次改名/移动的时间快照',
  `full_path`          TEXT NOT NULL COMMENT '删除那一刻这个文件的完整原始路径(含文件名),还原时按这个路径在 files 表里重建目录结构',
  `origin_parent_path` VARCHAR(2048) NOT NULL COMMENT '这个回收站条目在界面上显示的"原来所在目录":batch 内每一行都是同一个值——entry_type=file 时是这个文件自己的父目录;entry_type=folder 时是被删除目录本身的父目录(不是目录内某个文件的父目录)',
  `entry_type`         VARCHAR(16) NOT NULL COMMENT 'file:单独删除的文件；folder:删除目录时批量产生的文件行,前台按 batch_id 合并只显示一个目录条目',
  `display_name`       VARCHAR(255) NOT NULL COMMENT 'entry_type=file 时是文件自己的名字；entry_type=folder 时是被删除目录的名字,batch 内每一行都是同一个值',
  `deleted_at`         DATETIME(3) NOT NULL COMMENT '删除时间(UTC),同一个 batch_id 内每一行相同',
  PRIMARY KEY (`id`),
  KEY `idx_trashed_files_owner_deleted_at` (`owner_id`, `deleted_at`),
  KEY `idx_trashed_files_owner_batch` (`owner_id`, `batch_id`),
  CONSTRAINT `chk_trashed_files_entry_type` CHECK (`entry_type` IN ('file','folder'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='回收站(docs/slices/23-recycle-bin.md §4 第二版设计):和 files 表完全解耦的扁平记录,不维护父子结构。删除时把节点物理移出 files 表,按文件逐条写入这里;还原时按 full_path 在 files 表里重新建出所需的目录结构';
