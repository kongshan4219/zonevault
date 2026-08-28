INSERT INTO `users` (`username`, `password_hash`, `state`, `must_change_password`, `failed_login_count`, `created_at`, `updated_at`)
VALUES ('admin', '$2a$10$SoUMtJZi8iYGNiq6FAra0eyg88FwNMWFXiRhhNahPUbGfx0q1i2Qm', 'ACTIVE', FALSE, 0, NOW(3), NOW(3));
