# 3.10 `failure_messages`

上传落地失败和定时同步失败的站内消息。`kind` 区分类型，`path` 或 `detail` 提供展示上下文；不保存原始错误文本。

由 SQLite 基线 [`0010_failure_messages.up.sql`](../../internal/migrate/sqlite/sql/0010_failure_messages.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 主键(UUIDv7) |
| `user_id` | `BLOB NOT NULL CHECK (length(user_id) = 16)` | 触发失败的用户(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `kind` | `TEXT COLLATE BINARY NOT NULL DEFAULT 'write_failure' CHECK (length(kind) <= 32)` | 消息类型:`write_failure`=既有的上传/落地静默失败,`sync_failure`=定时同步失败(切片 37) |
| `path` | `TEXT COLLATE BINARY NULL CHECK (length(path) <= 1024)` | `kind=write_failure` 时失败任务的目标路径(`zonewrite.Task.Path`),前端拼进"文件 `<path>` 上传失败，请重新上传";`kind=sync_failure` 时为 `NULL` |
| `detail` | `TEXT COLLATE BINARY NULL CHECK (length(detail) <= 255)` | `kind=sync_failure` 时的目标描述("本地桶名 ↔ 外部桶名"),前端拼进"同步目标 `<detail>` 自动同步失败";`kind=write_failure` 时为 `NULL` |
| `created_at` | `INTEGER NOT NULL DEFAULT (CAST(unixepoch('subsec') * 1000 AS INTEGER))` | 失败发生时间 |
| `read_at` | `INTEGER NULL` | `NULL` 表示未读;展开消息面板时批量置为当前时间,消息本身不删除 |

主键 `(id)`,索引 `idx_failure_messages_user_created_at (user_id, created_at)`。应用层
保证 `path`/`detail` 按 `kind` 互斥(一个非空,另一个为 `NULL`),没有 DB 层 CHECK 约束。

不参与 `zonevaultd` 启动时的 `LoadAll` 内存树——`internal/messages.Service` 直接查库,不
维护内存缓存(消息量小、访问频率低,没有必要)。

[返回数据库目录](../SCHEMA.md)
