# 3.10 `failure_messages`

失败消息通知(切片 [24-write-failure-notifications](../slices/24-write-failure-notifications.md)/
[37-s3-scheduled-sync](../slices/37-s3-scheduled-sync.md)):`internal/zonewrite` 静默丢弃
写入/落地失败、或后台定时同步失败时各插入一行,给触发失败的用户一个前台可见入口。只
覆盖谁的/什么类型/哪个路径或目标/什么时候/读没读,不存原始错误文本。由
`0016_failure_messages.up.sql` 创建。`0030_failure_messages_ids_to_uuid.up.sql` 把
`id`/`user_id` 换成 UUID(§1 通用约定)。`0040_failure_messages_add_kind.up.sql`(切片
37,真出现新的静默失败点复用这张表,按既定的 schema 演进方式直接 `ALTER` 加字段)加了
`kind`/`detail` 两列,并把 `path` 从 `NOT NULL` 改成 `NULL`。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7) |
| `user_id` | `BINARY(16) NOT NULL` | 触发失败的用户(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `kind` | `VARCHAR(32) NOT NULL DEFAULT 'write_failure'` | 消息类型:`write_failure`=既有的上传/落地静默失败,`sync_failure`=定时同步失败(切片 37) |
| `path` | `VARCHAR(1024) NULL` | `kind=write_failure` 时失败任务的目标路径(`zonewrite.Task.Path`),前端拼进"文件 `<path>` 上传失败，请重新上传";`kind=sync_failure` 时为 `NULL` |
| `detail` | `VARCHAR(255) NULL` | `kind=sync_failure` 时的目标描述("本地桶名 ↔ 外部桶名"),前端拼进"同步目标 `<detail>` 自动同步失败";`kind=write_failure` 时为 `NULL` |
| `created_at` | `DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3)` | 失败发生时间 |
| `read_at` | `DATETIME(3) NULL` | `NULL` 表示未读;展开消息面板时批量置为当前时间,消息本身不删除 |

主键 `(id)`,索引 `idx_failure_messages_user_created_at (user_id, created_at)`。应用层
保证 `path`/`detail` 按 `kind` 互斥(一个非空,另一个为 `NULL`),没有 DB 层 CHECK 约束。

不参与 `zonevaultd` 启动时的 `LoadAll` 内存树——`internal/messages.Service` 直接查库,不
维护内存缓存(消息量小、访问频率低,没有必要)。

[返回数据库目录](../SCHEMA.md)
