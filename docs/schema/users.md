# 3.2 `users`

系统用户账号。由 `0001_users.up.sql` 创建、`0002_users_seed_admin.up.sql` 播种(切片
[01-login](../slices/01-login.md)),`0004_users_add_is_admin.up.sql` 追加 `is_admin` 列
(切片 [02-home-shell](../slices/02-home-shell.md)),`0022_users_ids_to_uuid.up.sql` 把
`id` 从自增整数换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7)。登录成功后所有关联/更新都以此为键 |
| `username` | `VARCHAR(64) NOT NULL` | 登录用户名,允许任意 Unicode(含中文);唯一键,按原样字节精确匹配,不做大小写折叠或规范化 |
| `password_hash` | `VARCHAR(255) NOT NULL` | bcrypt 哈希,不落明文密码 |
| `state` | `VARCHAR(16) NOT NULL DEFAULT 'ACTIVE'` | 账号状态,`ACTIVE` 或 `DISABLED`(`CHECK` 约束) |
| `must_change_password` | `BOOLEAN NOT NULL DEFAULT FALSE` | 为 `TRUE` 时登录返回 `403 PASSWORD_RESET_REQUIRED` |
| `is_admin` | `BOOLEAN NOT NULL DEFAULT FALSE` | 是否管理员,决定 Web 端是否展示"后台管理"入口(登录响应 `isAdmin` 字段,见 [02-home-shell.md](../slices/02-home-shell.md)) |
| `failed_login_count` | `INT UNSIGNED NOT NULL DEFAULT 0` | 连续登录失败次数,登录成功或锁定过期后清零 |
| `locked_until` | `DATETIME(3) NULL` | 锁定截止时间(UTC),`NULL` 表示未锁定 |
| `last_login_at` | `DATETIME(3) NULL` | 最近一次登录成功时间(UTC) |
| `created_at` | `DATETIME(3) NOT NULL` | 行创建时间(UTC) |
| `updated_at` | `DATETIME(3) NOT NULL` | 行最近更新时间(UTC) |

主键 `(id)`,唯一键 `uq_users_username (username)`。

**种子数据**:`0002_users_seed_admin.up.sql` 插入唯一一行 `admin`,`password_hash` 是
`admininit` 的 bcrypt 哈希,`must_change_password=FALSE`——允许直接用 `admin`/`admininit`
登录 Web(用户明确要求,2026-08-28,见 [01-login.md §3 决策 9](../slices/01-login.md))。
`zonevaultd set-admin-password` CLI 仍然可用,用于随时把密码改成别的值;暂不提供 Web 改密接口
(留给后续切片)。`0004_users_add_is_admin.up.sql` 把这一行的 `is_admin` 回填为 `TRUE`。

[返回数据库目录](../SCHEMA.md)
