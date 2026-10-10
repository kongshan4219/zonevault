# 3.5 `upload_tasks`

已落入上传缓存、等待 worker 写入 zone 的任务队列。目标虚拟路径是落地依据；`overwrite` 区分 Web 重名拒绝和 S3 覆盖写。

由 SQLite 基线 [`0005_upload_tasks.up.sql`](../../internal/migrate/sqlite/sql/0005_upload_tasks.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 主键(UUIDv7),纯内部用,不对外暴露 |
| `user_id` | `BLOB NOT NULL CHECK (length(user_id) = 16)` | 上传者(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `sha256` | `TEXT COLLATE BINARY NOT NULL CHECK (length(sha256) <= 64)` | 内容哈希,小写十六进制,服务端计算并校验通过后的值 |
| `path` | `TEXT COLLATE BINARY NOT NULL CHECK (length(path) <= 1024)` | 目标虚拟路径,如 `/文档/收据/9月.pdf`;由上传时的目标文件夹链拼接文件名得出。消费时的权威字段:worker 按 `/` 切分这个字符串、沿用户的节点树逐级找父目录,落地时才创建 `files` 行 |
| `overwrite` | `INTEGER NOT NULL DEFAULT 0 CHECK (overwrite IN (0, 1))` | `TRUE` 时落地调用 `files.Service.PutFile`(覆盖写,中间目录不存在则隐式创建),`FALSE` 时调用 `files.Service.CreateFile`(撞同名报错)。只有 S3 `PutObject` 写 `TRUE`,Web 端上传恒为 `FALSE` |
| `size_bytes` | `INTEGER NOT NULL CHECK (size_bytes >= 0)` | 内容真实字节数 |
| `created_at` | `INTEGER NOT NULL` | 落地时间(UTC) |

主键 `(id)`,索引 `idx_upload_tasks_user_id (user_id)`。

**这张表真正被消费**:`internal/zonewrite.Service` 有一个独立 goroutine 持续轮询这张表
(按 `id` 从小到大,一次处理一行,全局锁串行化,`Run(ctx, idleDelay)`),按
`sha256`+`size_bytes` 到 `zone_contents` 查跨用户去重,命中就跳过真实写入,未命中才真的把
字节写进 zonefs 顺序 zone;拿到内容账本 `id` 后按 `path` 解析出父目录和文件名,按
`overwrite` 调用 `internal/files.Service` 的 `CreateFile` 或 `PutFile` 创建/覆盖一行已经带
`content_id` 的 `files` 节点(不存在中间态,见 §3.6)——目标目录已失效(非 `overwrite`)或
撞了同名节点(排队期间的竞态,`overwrite=false` 时)按既定"静默丢弃"路径处理。不管走哪条
路径,处理完都会删掉物理缓存文件(引用计数式释放,同一份缓存文件被多行任务共享时只在真正
删除物理文件那次核销容量配额)、删除这一行。缓存查询或删除失败时保留任务行，
由[清理重试](../engineering/upload-cache-ownership.md)接管；不改变表结构。写入失败(真实设备 I/O 错误等)同样静默丢弃、
不重试(见 [10-zone-write.md §1](../slices/10-zone-write.md))。`zonevaultd` 启动时的
`Reconcile` 只回滚残留的 `pending` 内容行(§3.7),不再需要清理这张表本身的孤儿行——`path`
恢复权威字段之后,这张表不再依赖 `files` 表的存在。

[返回数据库目录](../SCHEMA.md)
