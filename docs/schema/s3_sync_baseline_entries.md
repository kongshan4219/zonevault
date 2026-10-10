# 3.15 `s3_sync_baseline_entries`

双向同步的上次成功快照。SQLite 直接对 `(target_id, object_key)` 建唯一索引；不再需要 MySQL 为索引长度限制增加的 `object_key_hash` 生成列。

由 SQLite 基线 [`0015_s3_sync_baseline_entries.up.sql`](../../internal/migrate/sqlite/sql/0015_s3_sync_baseline_entries.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 主键(UUIDv7) |
| `target_id` | `BLOB NOT NULL CHECK (length(target_id) = 16)` | 对应 `s3_sync_targets.id`,应用层维护 |
| `object_key` | `TEXT COLLATE BINARY NOT NULL CHECK (length(object_key) <= 1024)` | 桶内 S3 key,完整原始值 |
| `local_md5` | `TEXT COLLATE BINARY NULL CHECK (length(local_md5) <= 32)` | 上次同步时本地内容 MD5;`NULL` = 当时本地没有这个 key。用 MD5 而不是内容 sha256 是因为真实 S3 单对象 ETag 就是内容 MD5,能直接和远端 ETag 比较判定真冲突,不用整份下载内容重算 |
| `remote_etag` | `TEXT COLLATE BINARY NULL CHECK (length(remote_etag) <= 64)` | 上次同步时远端 ETag(含引号原样存,分段上传的 ETag 形如 `"xxx-N"`);`NULL` = 当时远端没有这个 key |
| `updated_at` | `INTEGER NOT NULL` | 该行最后一次刷新时间 |

主键 `(id)`,唯一索引 `uq_s3_sync_baseline_target_key (target_id, object_key)`,
索引 `idx_s3_sync_baseline_target_id (target_id)`(删除同步目标时按这个索引批量清理
基线行,`DELETE /api/v1/s3-sync/targets/{id}` 在同一个事务里一次性删掉目标行和全部
基线行;删除桶时连带删除同步目标也是同一个做法)。`zonevaultd` 启动时还会删除 `target_id`
已经没有对应同步目标的悬空行(切片 [50-bucket-unbind-sync-cascade](../slices/50-bucket-unbind-sync-cascade.md)
§5)。不新增冲突历史表:冲突副本本身是写进 `files` 树的真实文件(按
`<name>.conflict-remote-<时间戳>.<ext>` 命名),在"全部文件"或 S3 客户端里直接可见,
不需要专门的表去追踪历史冲突记录。

[返回数据库目录](../SCHEMA.md)
