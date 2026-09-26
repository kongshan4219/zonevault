# 3.8 `zone_content_segments`

`zone_contents` 一行可能跨多个 zone 的分段记录,一份内容对应若干行,按 `segment_order`
拼接。由 `0008_zone_content_segments.up.sql` 创建(切片
[10-zone-write](../slices/10-zone-write.md)),
`0026_zone_content_segments_ids_to_uuid.up.sql` 把 `id`/`content_id` 换成 UUID
(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 段主键(UUIDv7) |
| `content_id` | `BINARY(16) NOT NULL` | 对应 `zone_contents.id`(UUID),应用层维护,无外键约束 |
| `segment_order` | `INT UNSIGNED NOT NULL` | 从 0 开始,重建字节流时的拼接顺序 |
| `zone` | `BIGINT UNSIGNED NOT NULL` | 目标设备 `seq/` 下的 zone 编号 |
| `offset` | `BIGINT UNSIGNED NOT NULL` | 这个 zone 文件内的起始字节偏移;写入前是计划起始位置,也是失败/崩溃回滚 `truncate` 的目标值 |
| `length` | `BIGINT UNSIGNED NOT NULL` | 这一段的逻辑字节长度(不含对齐补零) |

主键 `(id)`,索引 `idx_zone_content_segments_content (content_id, segment_order)`。

[返回数据库目录](../SCHEMA.md)
