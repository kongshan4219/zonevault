# 3.11 `s3_credentials`

S3 协议访问密钥(切片 [25-s3-endpoint-and-buckets](../slices/25-s3-endpoint-and-buckets.md)
§1.4/§5.1):供独立 S3 监听器上的 SigV4 鉴权反查 `user_id`+密钥。`secret_access_key`
**明文存储**——用户已确认的决策(加密存储曾是推荐方案,被否),访问入口只在 Web UI 的
密钥管理页,secret 仅在创建那一次的响应里出现一次。由 `0017_s3_credentials.up.sql` 创建。
`0031_s3_credentials_ids_to_uuid.up.sql` 把 `id`/`user_id` 换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7) |
| `user_id` | `BINARY(16) NOT NULL` | 对应 `users.id`,应用层维护,无外键约束 |
| `access_key_id` | `VARCHAR(32) NOT NULL` | 全局唯一,`AKZV` 前缀 + 16 位十六进制随机数,SigV4 鉴权靠这个反查 `user_id`+secret |
| `secret_access_key` | `VARCHAR(64) NOT NULL` | 明文存储,64 位十六进制随机数 |
| `note` | `VARCHAR(64) NULL` | 可选备注 |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |
| `last_used_at` | `DATETIME(3) NULL` | 每次 SigV4 验签成功后按最佳努力更新,失败不阻断请求 |

主键 `(id)`,唯一索引 `uq_s3_credentials_access_key_id (access_key_id)`,索引
`idx_s3_credentials_user_id (user_id)`。不参与 `zonevaultd` 启动时的 `LoadAll` 内存
树——`internal/s3.Service` 直接查库。

[返回数据库目录](../SCHEMA.md)
