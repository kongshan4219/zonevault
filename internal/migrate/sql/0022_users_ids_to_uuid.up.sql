ALTER TABLE `users`
  ADD COLUMN `id_uuid` BINARY(16) NULL COMMENT '过渡列:新主键,本迁移末尾重命名为 id' AFTER `id`;

-- BEGIN BACKFILL(仅生产环境需要重放:测试 fixture 里的表总是从空表起步,
-- 没有历史行需要回填,直接跳过这一段,只重放上下两段 ALTER TABLE 就能拿到
-- 和生产环境一致的最终列形状)
UPDATE `users` SET `id_uuid` = UUID_TO_BIN(UUID());
-- END BACKFILL

ALTER TABLE `users`
  DROP PRIMARY KEY,
  CHANGE COLUMN `id` `id_old` BIGINT UNSIGNED NOT NULL COMMENT '迁移前的自增主键,只留给依赖 users.id 的其它表做值映射用,应用层不再读写;所有依赖表迁移完成后由 0033 统一清理',
  CHANGE COLUMN `id_uuid` `id` BINARY(16) NOT NULL COMMENT '用户主键(UUIDv7),登录成功后所有关联/更新都以此为键',
  ADD PRIMARY KEY (`id`);
