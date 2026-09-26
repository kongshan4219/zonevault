# 3.15 `s3_sync_baseline_entries`

双向镜像删除用的基线快照(切片 [36-s3-bucket-sync](../slices/36-s3-bucket-sync.md)
§1.4.1/§5.2):一行对应一个同步目标下的一个 S3 key,记录上次成功同步时两侧各自的内容
哈希/ETag,下次同步靠它分清"这边新增的"和"那边被删的"。由
`0037_s3_sync_baseline_entries.up.sql` 创建。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7) |
| `target_id` | `BINARY(16) NOT NULL` | 对应 `s3_sync_targets.id`,应用层维护 |
| `object_key` | `VARCHAR(1024) NOT NULL` | 桶内 S3 key,完整原始值 |
| `object_key_hash` | `CHAR(64) GENERATED ALWAYS AS (SHA2(object_key, 256)) STORED` | 仅用于承载下面的唯一索引:`object_key` 最长 1024 字节,utf8mb4 编码下 `(target_id, object_key)` 组合索引会达到 4112 字节,超过 InnoDB 单个索引 3072 字节上限(实现阶段实测触发 MySQL Error 1071),改成对 `object_key` 做 SHA-256 定长摘要再建唯一索引;`object_key` 列本身仍然存取完整原始 key,纯内部去重机制,不是业务字段 |
| `local_md5` | `CHAR(32) NULL` | 上次同步时本地内容 MD5;`NULL` = 当时本地没有这个 key。用 MD5 而不是内容 sha256 是因为真实 S3 单对象 ETag 就是内容 MD5,能直接和远端 ETag 比较判定真冲突,不用整份下载内容重算 |
| `remote_etag` | `VARCHAR(64) NULL` | 上次同步时远端 ETag(含引号原样存,分段上传的 ETag 形如 `"xxx-N"`);`NULL` = 当时远端没有这个 key |
| `updated_at` | `DATETIME(3) NOT NULL` | 该行最后一次刷新时间 |

主键 `(id)`,唯一索引 `uq_s3_sync_baseline_target_key (target_id, object_key_hash)`,
索引 `idx_s3_sync_baseline_target_id (target_id)`(删除同步目标时按这个索引批量清理
基线行,`DELETE /api/v1/s3-sync/targets/{id}` 在同一个事务里一次性删掉目标行和全部
基线行;删除桶时连带删除同步目标也是同一个做法)。`zonevaultd` 启动时还会删除 `target_id`
已经没有对应同步目标的悬空行(切片 [50-bucket-unbind-sync-cascade](../slices/50-bucket-unbind-sync-cascade.md)
§5)。不新增冲突历史表:冲突副本本身是写进 `files` 树的真实文件(按
`<name>.conflict-remote-<时间戳>.<ext>` 命名),在"全部文件"或 S3 客户端里直接可见,
不需要专门的表去追踪历史冲突记录。

[返回数据库目录](../SCHEMA.md)
