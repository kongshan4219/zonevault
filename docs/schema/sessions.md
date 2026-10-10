# 3.3 `sessions`

登录会话表：保存 token 的 SHA-256 与用户关联，原始 token 只发给客户端。会话固定 12 小时，不自动刷新。

由 SQLite 基线 [`0003_sessions.up.sql`](../../internal/migrate/sqlite/sql/0003_sessions.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `token_hash` | `TEXT COLLATE BINARY NOT NULL CHECK (length(token_hash) <= 64)` | 会话 token 的小写十六进制 SHA-256,原始 token 只出现在 `zv_session` Cookie 里 |
| `user_id` | `BLOB NOT NULL CHECK (length(user_id) = 16)` | 所属用户 `id`(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `expires_at` | `INTEGER NOT NULL` | 会话过期时间(UTC),登录后固定 12 小时,不支持刷新 |
| `created_at` | `INTEGER NOT NULL` | 会话创建时间(UTC) |

主键 `(token_hash)`,索引 `idx_sessions_user_id (user_id)`、`idx_sessions_expires_at
(expires_at)`。登出删除对应行;改密删除同一用户的其它行(切片
[19-web-change-password](../slices/19-web-change-password.md));已过期的行由后台协程每小时
按 `idx_sessions_expires_at` 分批删除(切片
[49-session-expiry-sweep](../slices/49-session-expiry-sweep.md),不涉及表结构变更)。

[返回数据库目录](../SCHEMA.md)
