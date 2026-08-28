ALTER TABLE `users`
  ADD COLUMN `is_admin` BOOLEAN NOT NULL DEFAULT FALSE COMMENT '是否管理员,决定 Web 端是否展示后台管理入口'
  AFTER `must_change_password`;

UPDATE `users` SET `is_admin` = TRUE WHERE `username` = 'admin';
