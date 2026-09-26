# 3.16 `s3_multipart_uploads`

S3 分段上传会话(切片 [39-s3-multipart-upload](../slices/39-s3-multipart-upload.md)
§5.1):一行代表一次进行中的分段上传,`id` 就是 S3 协议里的 `UploadId`。由
`0041_s3_multipart_uploads.up.sql` 创建。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7),即 S3 协议里的 `UploadId` |
| `user_id` | `BINARY(16) NOT NULL` | 发起这次会话的用户,对应 `users.id`,应用层维护 |
| `bucket_id` | `BINARY(16) NOT NULL` | 对应 `buckets.id`(§3.12),应用层维护 |
| `object_key` | `VARCHAR(1024) NOT NULL` | 目标 key,规则同 `PutObject` |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |

主键 `(id)`。不加 `user_id`/`bucket_id` 索引——查询入口永远是客户端给出的
`uploadId`(主键查询),没有"列出某个用户/某个桶下所有进行中会话"这个需求
(`ListMultipartUploads` 未实现,见 HTTP_API.md §15)。`zonevaultd` 启动时清空全部
行,分段上传会话不跨重启存活。

[返回数据库目录](../SCHEMA.md)
