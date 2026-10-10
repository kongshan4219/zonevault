# 3.16 `s3_multipart_uploads`

S3 分段上传会话，`id` 就是 UploadId。会话按既有契约不跨服务重启存活。

由 SQLite 基线 [`0016_s3_multipart_uploads.up.sql`](../../internal/migrate/sqlite/sql/0016_s3_multipart_uploads.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 主键(UUIDv7),即 S3 协议里的 `UploadId` |
| `user_id` | `BLOB NOT NULL CHECK (length(user_id) = 16)` | 发起这次会话的用户,对应 `users.id`,应用层维护 |
| `bucket_id` | `BLOB NOT NULL CHECK (length(bucket_id) = 16)` | 对应 `buckets.id`(§3.12),应用层维护 |
| `object_key` | `TEXT COLLATE BINARY NOT NULL CHECK (length(object_key) <= 1024)` | 目标 key,规则同 `PutObject` |
| `created_at` | `INTEGER NOT NULL` | UTC |

主键 `(id)`。不加 `user_id`/`bucket_id` 索引——查询入口永远是客户端给出的
`uploadId`(主键查询),没有"列出某个用户/某个桶下所有进行中会话"这个需求
(`ListMultipartUploads` 未实现,见 HTTP_API.md §15)。`zonevaultd` 启动时清空全部
行,分段上传会话不跨重启存活。

[返回数据库目录](../SCHEMA.md)
