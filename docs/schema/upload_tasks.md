# 3.5 `upload_tasks`

已经落进本地上传缓存目录、等待写入真实 zone 存储的任务队列。由 `0006_upload_tasks.up.sql`
创建(切片 [09-upload-cache](../slices/09-upload-cache.md));`0010_upload_tasks_add_target_file_id.up.sql`
曾追加过 `target_file_id` 列(切片 [10-zone-write](../slices/10-zone-write.md)),
`0012_upload_tasks_drop_target_file_id.up.sql` 又把它删掉了(切片
[16-defer-file-commit](../slices/16-defer-file-commit.md)——见 §3.6 的架构调整)。
`0019_upload_tasks_add_overwrite.up.sql` 加了 `overwrite` 列(切片
[26-s3-object-read-write](../slices/26-s3-object-read-write.md)):S3 `PutObject`
按 S3 协议语义是覆盖写,Web 端上传撞同名要报错,两条入口共用这张队列表、只是落地时调用
`files.Service` 的方法不同。`0028_upload_tasks_ids_to_uuid.up.sql` 把 `id`/`user_id`
换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7),纯内部用,不对外暴露 |
| `user_id` | `BINARY(16) NOT NULL` | 上传者(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `sha256` | `CHAR(64) NOT NULL` | 内容哈希,小写十六进制,服务端计算并校验通过后的值 |
| `path` | `VARCHAR(1024) NOT NULL` | 目标虚拟路径,如 `/文档/收据/9月.pdf`;由上传时的目标文件夹链拼接文件名得出。消费时的权威字段:worker 按 `/` 切分这个字符串、沿用户的节点树逐级找父目录,落地时才创建 `files` 行 |
| `overwrite` | `BOOLEAN NOT NULL DEFAULT FALSE` | `TRUE` 时落地调用 `files.Service.PutFile`(覆盖写,中间目录不存在则隐式创建),`FALSE` 时调用 `files.Service.CreateFile`(撞同名报错)。只有 S3 `PutObject` 写 `TRUE`,Web 端上传恒为 `FALSE` |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL` | 内容真实字节数 |
| `created_at` | `DATETIME(3) NOT NULL` | 落地时间(UTC) |

主键 `(id)`,索引 `idx_upload_tasks_user_id (user_id)`。

**这张表真正被消费**:`internal/zonewrite.Service` 有一个独立 goroutine 持续轮询这张表
(按 `id` 从小到大,一次处理一行,全局锁串行化,`Run(ctx, idleDelay)`),按
`sha256`+`size_bytes` 到 `zone_contents` 查跨用户去重,命中就跳过真实写入,未命中才真的把
字节写进 zonefs 顺序 zone;拿到内容账本 `id` 后按 `path` 解析出父目录和文件名,按
`overwrite` 调用 `internal/files.Service` 的 `CreateFile` 或 `PutFile` 创建/覆盖一行已经带
`content_id` 的 `files` 节点(不存在中间态,见 §3.6)——目标目录已失效(非 `overwrite`)或
撞了同名节点(排队期间的竞态,`overwrite=false` 时)按既定"静默丢弃"路径处理。不管走哪条
路径,处理完都会删掉物理缓存文件(引用计数式释放,同一份缓存文件被多行任务共享时只在真正
删除物理文件那次核销容量配额)、删除这一行。写入失败(真实设备 I/O 错误等)同样静默丢弃、
不重试(见 [10-zone-write.md §1](../slices/10-zone-write.md))。`zonevaultd` 启动时的
`Reconcile` 只回滚残留的 `pending` 内容行(§3.7),不再需要清理这张表本身的孤儿行——`path`
恢复权威字段之后,这张表不再依赖 `files` 表的存在。

[返回数据库目录](../SCHEMA.md)
