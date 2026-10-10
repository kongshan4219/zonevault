# 3.11 `s3_credentials`

S3 SigV4 访问密钥。`secret_access_key` 按已确认决策明文保存，仅创建响应展示一次；数据库文件权限因此必须受保护，见切片 [25](../slices/25-s3-endpoint-and-buckets.md)。

由 SQLite 基线 [`0011_s3_credentials.up.sql`](../../internal/migrate/sqlite/sql/0011_s3_credentials.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 主键(UUIDv7) |
| `user_id` | `BLOB NOT NULL CHECK (length(user_id) = 16)` | 对应 `users.id`,应用层维护,无外键约束 |
| `access_key_id` | `TEXT COLLATE BINARY NOT NULL CHECK (length(access_key_id) <= 32)` | 全局唯一,`AKZV` 前缀 + 16 位十六进制随机数,SigV4 鉴权靠这个反查 `user_id`+secret |
| `secret_access_key` | `TEXT COLLATE BINARY NOT NULL CHECK (length(secret_access_key) <= 64)` | 明文存储,64 位十六进制随机数 |
| `note` | `TEXT COLLATE BINARY NULL CHECK (length(note) <= 64)` | 可选备注 |
| `created_at` | `INTEGER NOT NULL` | UTC |
| `last_used_at` | `INTEGER NULL` | 每次 SigV4 验签成功后按最佳努力更新,失败不阻断请求 |

主键 `(id)`,唯一索引 `uq_s3_credentials_access_key_id (access_key_id)`,索引
`idx_s3_credentials_user_id (user_id)`。不参与 `zonevaultd` 启动时的 `LoadAll` 内存
树——`internal/s3.Service` 直接查库。

[返回数据库目录](../SCHEMA.md)
