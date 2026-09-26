# 3.9 `trashed_files`

回收站(切片 [23-recycle-bin](../slices/23-recycle-bin.md) §4/§5 第二版设计):和 `files`
表完全解耦的扁平记录,不维护父子结构,只有文件会产生行——删除一个目录时,目录本身不留
任何痕迹,只有它子树里的文件各自写一行。由 `0014_trashed_files.up.sql` 创建。
`0029_trashed_files_ids_to_uuid.up.sql` 把 `id`/`owner_id`/`batch_id`/`content_id`
换成 UUID(§1 通用约定)——`batch_id` 从来不是真正的外键,历史整数值按"同一个旧值内
的所有行映射到同一个新 UUID"原样搬迁,分组语义不变。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 回收站行主键(UUIDv7),和 `files.id` 是两套独立的 id 空间 |
| `owner_id` | `BINARY(16) NOT NULL` | 所属用户(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `batch_id` | `BINARY(16) NOT NULL` | 这次删除操作的标识(UUID):删除单个文件时是该文件原来在 `files.id` 里的值;删除目录时是该目录原来的 `files.id`。同一次目录删除产生的所有行共享这个值,`GET /api/v1/files/trash` 按它分组合并显示,还原/彻底删除也按它寻址 |
| `content_id` | `BINARY(16) NOT NULL` | 对应 `zone_contents.id`(UUID),应用层维护,无外键约束 |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL` | 删除时的文件字节数快照 |
| `modified_at` | `DATETIME(3) NOT NULL` | 文件删除前最后一次改名/移动的时间快照 |
| `full_path` | `TEXT NOT NULL` | 删除那一刻这个文件的完整原始路径(含文件名),还原时按这个路径在 `files` 表里重建目录结构 |
| `origin_parent_path` | `VARCHAR(2048) NOT NULL` | 这个回收站条目在界面上显示的"原来所在目录":batch 内每一行都是同一个值——`entry_type=file` 时是这个文件自己的父目录;`entry_type=folder` 时是被删除目录本身的父目录(不是目录内某个文件的父目录) |
| `entry_type` | `VARCHAR(16) NOT NULL` | `file`:单独删除的文件;`folder`:删除目录时批量产生的文件行,前台按 `batch_id` 合并只显示一个目录条目(`CHECK` 约束) |
| `display_name` | `VARCHAR(255) NOT NULL` | `entry_type=file` 时是文件自己的名字;`entry_type=folder` 时是被删除目录的名字,batch 内每一行都是同一个值 |
| `deleted_at` | `DATETIME(3) NOT NULL` | 删除时间(UTC),同一个 `batch_id` 内每一行相同 |

主键 `(id)`,索引 `idx_trashed_files_owner_deleted_at (owner_id, deleted_at)`、
`idx_trashed_files_owner_batch (owner_id, batch_id)`。

`zonevaultd` 启动时 `LoadAll` 把这张表和 `files` 表一起整体读进内存(§3.6),`Service`
内存里对应一张独立的 `trash` map(以这张表自己的行 id 为键)。还原(`trash/restore`)
按 `full_path` 逐级在 `files` 表里重建目录结构后,把消费掉的行从这张表物理删除;彻底
删除(`trash/purge`/`trash/empty`)直接物理删除这张表的行,不联动 `files`/`zone_contents`。
一个递归删除下来完全没有文件的文件夹不产生任何行——这个文件夹删除后既不在回收站列表
出现,也无法还原,是这版设计接受的代价。

[返回数据库目录](../SCHEMA.md)
