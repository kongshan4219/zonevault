# 3.3 `sessions`

登录会话:token 哈希到用户的映射。由 `0003_sessions.up.sql` 创建(切片
[01-login](../slices/01-login.md)),`0023_sessions_user_id_to_uuid.up.sql` 把
`user_id` 换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `token_hash` | `CHAR(64) NOT NULL` | 会话 token 的小写十六进制 SHA-256,原始 token 只出现在 `zv_session` Cookie 里 |
| `user_id` | `BINARY(16) NOT NULL` | 所属用户 `id`(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `expires_at` | `DATETIME(3) NOT NULL` | 会话过期时间(UTC),登录后固定 12 小时,不支持刷新 |
| `created_at` | `DATETIME(3) NOT NULL` | 会话创建时间(UTC) |

主键 `(token_hash)`,索引 `idx_sessions_user_id (user_id)`、`idx_sessions_expires_at
(expires_at)`。登出删除对应行;改密删除同一用户的其它行(切片
[19-web-change-password](../slices/19-web-change-password.md));已过期的行由后台协程每小时
按 `idx_sessions_expires_at` 分批删除(切片
[49-session-expiry-sweep](../slices/49-session-expiry-sweep.md),不涉及表结构变更)。

[返回数据库目录](../SCHEMA.md)
