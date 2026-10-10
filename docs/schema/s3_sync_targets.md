# 3.14 `s3_sync_targets`

本地桶与外部 S3 桶的同步配置，一个本地桶至多一个目标。外部密钥按已确认决策明文存储，数据库文件权限也保护外部账号访问能力。运行中的同步状态仍在内存中维护。

由 SQLite 基线 [`0014_s3_sync_targets.up.sql`](../../internal/migrate/sqlite/sql/0014_s3_sync_targets.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 主键(UUIDv7) |
| `owner_id` | `BLOB NOT NULL CHECK (length(owner_id) = 16)` | 对应 `users.id`,应用层维护,无外键约束 |
| `bucket_id` | `BLOB NOT NULL CHECK (length(bucket_id) = 16)` | 对应 `buckets.id`,应用层维护,无外键约束;删除桶(Web 解绑或原生 S3 `DeleteBucket`)时在同一个事务里连带删除这一行及其基线,`zonevaultd` 启动时清理 `bucket_id` 已不存在的行(切片 [50-bucket-unbind-sync-cascade](../slices/50-bucket-unbind-sync-cascade.md)) |
| `endpoint` | `TEXT COLLATE BINARY NOT NULL CHECK (length(endpoint) <= 255)` | 外部 S3 端点,含协议前缀 |
| `remote_bucket` | `TEXT COLLATE BINARY NOT NULL CHECK (length(remote_bucket) <= 63)` | 外部桶名称 |
| `region` | `TEXT COLLATE BINARY NOT NULL DEFAULT 'us-east-1' CHECK (length(region) <= 64)` | SigV4 签名区域,留空按 `us-east-1` 处理 |
| `schedule_enabled` | `INTEGER NOT NULL DEFAULT 0 CHECK (schedule_enabled IN (0, 1))` | 是否开启定时同步,默认关闭(切片 37) |
| `schedule_interval_minutes` | `INTEGER NOT NULL DEFAULT 120 CHECK (schedule_interval_minutes >= 0)` | 定时间隔(分钟),30~10080 由应用层校验;`schedule_enabled=0` 时不参与任何判断 |
| `access_key_id` | `TEXT COLLATE BINARY NOT NULL CHECK (length(access_key_id) <= 128)` | 外部访问密钥 ID(外部服务格式不定,放宽到 128) |
| `secret_access_key` | `TEXT COLLATE BINARY NOT NULL CHECK (length(secret_access_key) <= 256)` | 外部密钥,**明文存储**——对齐 `s3_credentials`(§3.11)已确认的先例;差异在于这张表泄露会连带暴露用户的外部云账号访问权限,风险量级更高于 `s3_credentials`(泄露只能打到 ZoneVault 自己),用户在两者间仍选择明文(HTTP_API.md §17 记录的取舍),数据库自身的访问权限保护因此比以前更重要 |
| `last_sync_at` | `INTEGER NULL` | 上次执行时间——成功由 `commitRun` 写入,失败(含连接/认证/桶已解绑等前置失败)由 `markRunFailed` 写入(切片 [37：调度与失败计时](../slices/37-s3-scheduled-sync.md));`NULL` = 从未记录执行尝试，用于首次确认界面与调度计时；零删除并集由空基线决定，见[同步依据](../slices/36-s3-bucket-sync.md#142-空基线时的零删除并集) |
| `last_sync_failed` | `INTEGER NOT NULL DEFAULT 0 CHECK (last_sync_failed IN (0, 1))` | 上次执行是否存在失败项 |
| `created_at` | `INTEGER NOT NULL` | UTC |

主键 `(id)`,唯一索引 `uq_s3_sync_targets_bucket_id (bucket_id)`(一个桶只能配一个同步
目标),索引 `idx_s3_sync_targets_owner_id (owner_id)`。不参与 `zonevaultd` 启动时的
`LoadAll` 内存树,直接查库(和 `s3_credentials`/`buckets` 同一个模式)。"同步中"不是
持久状态:同步是阻塞单请求执行(HTTP_API.md §17.8),"正在跑"只在请求处理期间存在,用
进程内存里的 `map[targetID]struct{}` + 互斥锁表示,`zonevaultd` 重启会清空,不需要
持久化或启动时清理;定时同步的后台扫描协程(HTTP_API.md §17.10)复用同一把锁。

[返回数据库目录](../SCHEMA.md)
