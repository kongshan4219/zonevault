# 3.17 `s3_multipart_parts`

分段上传里已上传的分段(切片 [39-s3-multipart-upload](../slices/39-s3-multipart-upload.md)
§5.2)。由 `0041_s3_multipart_uploads.up.sql` 同一个迁移文件创建。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `upload_id` | `BINARY(16) NOT NULL` | 对应 `s3_multipart_uploads.id`(§3.16),应用层维护 |
| `part_number` | `INT UNSIGNED NOT NULL` | 1-10000,应用层校验范围 |
| `md5` | `CHAR(32) NOT NULL` | 该分段内容的 MD5 十六进制,小写 |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL` | 该分段的字节数 |
| `created_at` | `DATETIME(3) NOT NULL` | UTC,覆盖上传时更新为最新一次的时间 |

主键 `(upload_id, part_number)`——覆盖上传同一个分段号直接 `REPLACE`,不产生历史行。
不设外键约束(和仓库里其它跨表引用一致,应用层维护)。分段的物理暂存文件独立于这张
表(`upload_cache.dir` 下专属子目录,按 `uploadId`/`partNumber` 命名),不复用现有按
`sha256+userID` 内容寻址的去重缓存,避免和 `upload_tasks` 消费完即删缓存文件的既有
逻辑(§3.5)耦合。

[返回数据库目录](../SCHEMA.md)
