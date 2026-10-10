# 3.2 `users`

系统用户账号。UUIDv7 标识跨重启稳定；用户名按原样字节比较。种子管理员沿用切片 [01](../slices/01-login.md) 的初始化契约。

由 SQLite 基线 [`0001_users.up.sql`](../../internal/migrate/sqlite/sql/0001_users.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 主键(UUIDv7)。登录成功后所有关联/更新都以此为键 |
| `username` | `TEXT COLLATE BINARY NOT NULL CHECK (length(username) <= 64)` | 登录用户名,允许任意 Unicode(含中文);唯一键,按原样字节精确匹配,不做大小写折叠或规范化 |
| `password_hash` | `TEXT COLLATE BINARY NOT NULL CHECK (length(password_hash) <= 255)` | bcrypt 哈希,不落明文密码 |
| `state` | `TEXT COLLATE BINARY NOT NULL DEFAULT 'ACTIVE' CHECK (length(state) <= 16 AND state IN ('ACTIVE', 'DISABLED'))` | 账号状态,`ACTIVE` 或 `DISABLED`(`CHECK` 约束) |
| `must_change_password` | `INTEGER NOT NULL DEFAULT 0 CHECK (must_change_password IN (0, 1))` | 为 `TRUE` 时登录返回 `403 PASSWORD_RESET_REQUIRED` |
| `is_admin` | `INTEGER NOT NULL DEFAULT 0 CHECK (is_admin IN (0, 1))` | 是否管理员,决定 Web 端是否展示"后台管理"入口(登录响应 `isAdmin` 字段,见 [02-home-shell.md](../slices/02-home-shell.md)) |
| `failed_login_count` | `INTEGER NOT NULL DEFAULT 0 CHECK (failed_login_count >= 0)` | 连续登录失败次数,登录成功或锁定过期后清零 |
| `locked_until` | `INTEGER NULL` | 锁定截止时间(UTC),`NULL` 表示未锁定 |
| `last_login_at` | `INTEGER NULL` | 最近一次登录成功时间(UTC) |
| `created_at` | `INTEGER NOT NULL` | 行创建时间(UTC) |
| `updated_at` | `INTEGER NOT NULL` | 行最近更新时间(UTC) |

主键 `(id)`,唯一键 `uq_users_username (username)`。

**种子数据**:`0002_users_seed_admin.up.sql` 插入唯一一行 `admin`,`password_hash` 是
`admininit` 的 bcrypt 哈希,`must_change_password=FALSE`——允许直接用 `admin`/`admininit`
登录 Web(用户明确要求,2026-08-28,见 [01-login.md §3 决策 9](../slices/01-login.md))。
`is_admin=TRUE` 随种子行直接写入。`zonevaultd set-admin-password` CLI 仍然可用；Web 改密
见[切片 19](../slices/19-web-change-password.md)，管理员重置见[切片 04](../slices/04-admin-console.md)。

[返回数据库目录](../SCHEMA.md)
