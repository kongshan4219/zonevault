UPDATE `users` SET `must_change_password` = FALSE, `updated_at` = NOW(3)
WHERE `username` = 'admin' AND `must_change_password` = TRUE;
