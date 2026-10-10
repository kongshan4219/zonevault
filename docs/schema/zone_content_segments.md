# 3.8 `zone_content_segments`

内容的物理分段账本，按顺序拼接。偏移同时是崩溃对账的依据，不能因为重建元数据库而假定旧 zone 为空。

由 SQLite 基线 [`0007_zone_content_segments.up.sql`](../../internal/migrate/sqlite/sql/0007_zone_content_segments.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 段主键(UUIDv7) |
| `content_id` | `BLOB NOT NULL CHECK (length(content_id) = 16)` | 对应 `zone_contents.id`(UUID),应用层维护,无外键约束 |
| `segment_order` | `INTEGER NOT NULL CHECK (segment_order >= 0)` | 从 0 开始,重建字节流时的拼接顺序 |
| `zone` | `INTEGER NOT NULL CHECK (zone >= 0)` | 目标设备 `seq/` 下的 zone 编号 |
| `offset` | `INTEGER NOT NULL CHECK (offset >= 0)` | 这个 zone 文件内的起始字节偏移;写入前是计划起始位置,也是失败/崩溃回滚 `truncate` 的目标值 |
| `length` | `INTEGER NOT NULL CHECK (length >= 0)` | 这一段的逻辑字节长度(不含对齐补零) |

主键 `(id)`,索引 `idx_zone_content_segments_content (content_id, segment_order)`。

[返回数据库目录](../SCHEMA.md)
