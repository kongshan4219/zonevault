# 3.9 `trashed_files`

独立的扁平回收站，只保存文件。删除目录时，子文件以同一 `batch_id` 分组；空目录不会产生回收站记录。

由 SQLite 基线 [`0009_trashed_files.up.sql`](../../internal/migrate/sqlite/sql/0009_trashed_files.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 回收站行主键(UUIDv7),和 `files.id` 是两套独立的 id 空间 |
| `owner_id` | `BLOB NOT NULL CHECK (length(owner_id) = 16)` | 所属用户(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `batch_id` | `BLOB NOT NULL CHECK (length(batch_id) = 16)` | 这次删除操作的标识(UUID):删除单个文件时是该文件原来在 `files.id` 里的值;删除目录时是该目录原来的 `files.id`。同一次目录删除产生的所有行共享这个值,`GET /api/v1/files/trash` 按它分组合并显示,还原/彻底删除也按它寻址 |
| `content_id` | `BLOB NOT NULL CHECK (length(content_id) = 16)` | 对应 `zone_contents.id`(UUID),应用层维护,无外键约束 |
| `size_bytes` | `INTEGER NOT NULL CHECK (size_bytes >= 0)` | 删除时的文件字节数快照 |
| `modified_at` | `INTEGER NOT NULL` | 文件删除前最后一次改名/移动的时间快照 |
| `full_path` | `TEXT NOT NULL` | 删除那一刻这个文件的完整原始路径(含文件名),还原时按这个路径在 `files` 表里重建目录结构 |
| `origin_parent_path` | `TEXT COLLATE BINARY NOT NULL CHECK (length(origin_parent_path) <= 2048)` | 这个回收站条目在界面上显示的"原来所在目录":batch 内每一行都是同一个值——`entry_type=file` 时是这个文件自己的父目录;`entry_type=folder` 时是被删除目录本身的父目录(不是目录内某个文件的父目录) |
| `entry_type` | `TEXT COLLATE BINARY NOT NULL CHECK (length(entry_type) <= 16 AND entry_type IN ('file', 'folder'))` | `file`:单独删除的文件;`folder`:删除目录时批量产生的文件行,前台按 `batch_id` 合并只显示一个目录条目(`CHECK` 约束) |
| `display_name` | `TEXT COLLATE BINARY NOT NULL CHECK (length(display_name) <= 255)` | `entry_type=file` 时是文件自己的名字;`entry_type=folder` 时是被删除目录的名字,batch 内每一行都是同一个值 |
| `deleted_at` | `INTEGER NOT NULL` | 删除时间(UTC),同一个 `batch_id` 内每一行相同 |

主键 `(id)`,索引 `idx_trashed_files_owner_deleted_at (owner_id, deleted_at)`、
`idx_trashed_files_owner_batch (owner_id, batch_id)`。

`zonevaultd` 启动时 `LoadAll` 把这张表和 `files` 表一起整体读进内存(§3.6),`Service`
内存里对应一张独立的 `trash` map(以这张表自己的行 id 为键)。还原(`trash/restore`)
按 `full_path` 逐级在 `files` 表里重建目录结构后,把消费掉的行从这张表物理删除;彻底
删除(`trash/purge`/`trash/empty`)直接物理删除这张表的行,不联动 `files`/`zone_contents`。
一个递归删除下来完全没有文件的文件夹不产生任何行——这个文件夹删除后既不在回收站列表
出现,也无法还原,是这版设计接受的代价。

[返回数据库目录](../SCHEMA.md)
