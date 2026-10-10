# 3.17 `s3_multipart_parts`

已上传分段的 MD5 和大小，按 `(upload_id, part_number)` 唯一。覆盖同一分段号使用 `ON CONFLICT DO UPDATE`，物理暂存文件仍在 multipart 子目录。

由 SQLite 基线 [`0017_s3_multipart_parts.up.sql`](../../internal/migrate/sqlite/sql/0017_s3_multipart_parts.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `upload_id` | `BLOB NOT NULL CHECK (length(upload_id) = 16)` | 对应 `s3_multipart_uploads.id`(§3.16),应用层维护 |
| `part_number` | `INTEGER NOT NULL CHECK (part_number >= 0 AND part_number BETWEEN 1 AND 10000)` | 1-10000,应用层校验范围 |
| `md5` | `TEXT COLLATE BINARY NOT NULL CHECK (length(md5) <= 32)` | 该分段内容的 MD5 十六进制,小写 |
| `size_bytes` | `INTEGER NOT NULL CHECK (size_bytes >= 0)` | 该分段的字节数 |
| `created_at` | `INTEGER NOT NULL` | UTC,覆盖上传时更新为最新一次的时间 |

主键 `(upload_id, part_number)`——覆盖上传同一个分段号使用 `ON CONFLICT DO UPDATE`,不产生历史行。
不设外键约束(和仓库里其它跨表引用一致,应用层维护)。分段的物理暂存文件独立于这张
表(`upload_cache.dir` 下专属子目录,按 `uploadId`/`partNumber` 命名),不复用现有按
`sha256+userID` 内容寻址的去重缓存,避免和 `upload_tasks` 消费完即删缓存文件的既有
逻辑(§3.5)耦合。

[返回数据库目录](../SCHEMA.md)
