# 3.6 `files`

按用户隔离的存活文件/目录树，也是内存镜像的持久来源。文件节点只在内容实际落地或命中去重后创建，没有写入中的文件节点。根目录使用全零 UUID 哨兵，以保证根目录也受到重名约束。

由 SQLite 基线 [`0008_files.up.sql`](../../internal/migrate/sqlite/sql/0008_files.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 节点主键(UUIDv7),跨重启稳定,即 `internal/files.Node.ID`,对外 API 直接暴露 |
| `owner_id` | `BLOB NOT NULL CHECK (length(owner_id) = 16)` | 所属用户(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `parent_id` | `BLOB NOT NULL CHECK (length(parent_id) = 16)` | 所属目录的 `files.id`;全零 UUID(`00000000-0000-0000-0000-000000000000`,Go 侧 `uuid.Nil`)是根目录哨兵值。不用 `NULL` 是因为 SQLite 唯一索引里 `NULL` 互不相等,`NULL` 拦不住根目录下的重名 |
| `name` | `TEXT COLLATE BINARY NOT NULL CHECK (length(name) <= 255)` | 文件/文件夹名,同目录下唯一 |
| `type` | `TEXT COLLATE BINARY NOT NULL CHECK (length(type) <= 16 AND type IN ('folder', 'file'))` | `folder` 或 `file`(`CHECK` 约束) |
| `size_bytes` | `INTEGER NOT NULL DEFAULT 0 CHECK (size_bytes >= 0)` | 文件夹恒为 `0`;文件是创建时已知的真实字节数 |
| `content_id` | `BLOB NULL CHECK (length(content_id) = 16)` | 仅 `type=file` 有值,对应 `zone_contents.id`(UUID),应用层维护,无外键约束;文件行创建时必然已知(不落 DB 层 `NOT NULL`/`CHECK` 约束,由应用层保证) |
| `created_at` | `INTEGER NOT NULL` | 创建时间(UTC) |
| `modified_at` | `INTEGER NOT NULL` | 最近一次改名或移动的时间(UTC) |

主键 `(id)`,唯一键 `uq_files_owner_parent_name (owner_id, parent_id, name)`。

`zonevaultd` 启动时用 `LoadAll` 把这张表、`trashed_files` 表(§3.9)、`file_shares`
表(§3.13)一起整体读进内存重建 `internal/files.Service` 的镜像,此后读写都走内存、
同步写穿透回对应的表——和 `devices` 表"实时探测不落库"的路数不同,这几张表是浏览
树/回收站/分享状态的唯一真相来源。
`DELETE /api/v1/files/{id}` 及其批量版本(§7.7/§7.9,切片 23)把节点连同其子树物理从这张
表移出,子树里的文件各自写一行到 `trashed_files`(目录本身不留任何行),同一个事务里
还会把这些节点在 `file_shares`(§3.13)里对应的行一并删除(切片 33 §5.3);彻底删除
(`trash/purge`/`trash/empty`,§7.12/§7.13)只操作 `trashed_files`,不涉及这张表。物理
移出 `files` 表不联动 `zone_contents`/缓存文件(见 [09-upload-cache.md §1 决策
10](../slices/09-upload-cache.md)和 §3.5)——真正的 GC 由管理员手动触发的浅 GC(切片
[13-shallow-gc](../slices/13-shallow-gc.md))负责,清理已经没有任何存活引用(`files` 或
`trashed_files`)的 `zone_contents`/`zone_content_segments` 账本,并在一个 zone 彻底没有
存活内容时物理回收该 zone。

[返回数据库目录](../SCHEMA.md)
