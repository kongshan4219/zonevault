# 3.6 `files`

按用户隔离的文件/文件夹节点树,`internal/files.Service` 内存树的耐久影子,**只装存活
节点**。由 `0009_files.up.sql` 创建(切片 [10-zone-write](../slices/10-zone-write.md)),
`0011_files_drop_status.up.sql` 删掉 `status` 列(切片
[16-defer-file-commit](../slices/16-defer-file-commit.md))——**文件节点不再有"写入中"的
中间态**:上传只往 `upload_tasks` 插一行,`files` 行只在字节真正写完 zone(或命中跨用户
去重)之后才由后台 worker 创建,创建时 `content_id` 就已知,不需要再有一个字段区分"还没
写完"和"写完了"。`0013_files_add_deleted_at.up.sql` 曾加过 `deleted_at`/`active_name`
实现软删除(切片 [23-recycle-bin](../slices/23-recycle-bin.md) 第一版设计),
`0015_files_drop_soft_delete.up.sql` 又把这两列删掉、唯一键换回直接约束
`name`——回收站改成第二版设计(独立的 `trashed_files` 表,见 §3.9),`files` 表重新
回到"只装存活节点"的单一形态,删除即把节点物理移出这张表。
`0021_files_add_is_public.up.sql` 曾加过 `is_public` 列(切片
[29-public-file-links](../slices/29-public-file-links.md),单文件公开链接的第一版
设计)。`0027_files_ids_to_uuid.up.sql` 把 `id`/`owner_id`/`parent_id`/`content_id`
换成 UUID(§1 通用约定),根目录哨兵值同时从整数 `0` 换成全零 UUID。
`0035_files_share_links.up.sql`(切片
[33-file-share-links](../slices/33-file-share-links.md))把公开链接改造成分享
链接:存量 `is_public=1` 的行自动迁移成 `file_shares`(§3.13)记录,`is_public`
列随之删除——文件是否有活跃分享现在完全由 `file_shares` 判断,`files` 表不再
携带这个状态。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 节点主键(UUIDv7),跨重启稳定,即 `internal/files.Node.ID`,对外 API 直接暴露 |
| `owner_id` | `BINARY(16) NOT NULL` | 所属用户(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `parent_id` | `BINARY(16) NOT NULL` | 所属目录的 `files.id`;全零 UUID(`00000000-0000-0000-0000-000000000000`,Go 侧 `uuid.Nil`)是根目录哨兵值。不用 `NULL` 是因为 MySQL 唯一索引里 `NULL` 互不相等,`NULL` 拦不住根目录下的重名 |
| `name` | `VARCHAR(255) NOT NULL` | 文件/文件夹名,同目录下唯一 |
| `type` | `VARCHAR(16) NOT NULL` | `folder` 或 `file`(`CHECK` 约束) |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL DEFAULT 0` | 文件夹恒为 `0`;文件是创建时已知的真实字节数 |
| `content_id` | `BINARY(16) NULL` | 仅 `type=file` 有值,对应 `zone_contents.id`(UUID),应用层维护,无外键约束;文件行创建时必然已知(不落 DB 层 `NOT NULL`/`CHECK` 约束,由应用层保证) |
| `created_at` | `DATETIME(3) NOT NULL` | 创建时间(UTC) |
| `modified_at` | `DATETIME(3) NOT NULL` | 最近一次改名或移动的时间(UTC) |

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
10](slices/09-upload-cache.md)和 §3.5)——真正的 GC 由管理员手动触发的浅 GC(切片
[13-shallow-gc](../slices/13-shallow-gc.md))负责,清理已经没有任何存活引用(`files` 或
`trashed_files`)的 `zone_contents`/`zone_content_segments` 账本,并在一个 zone 彻底没有
存活内容时物理回收该 zone。

[返回数据库目录](../SCHEMA.md)
