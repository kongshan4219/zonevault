# 3.7 `zone_contents`

跨用户共享的内容账本:一份内容(按 `sha256`+`size_bytes` 去重)对应一行,写在哪些
zone/偏移见 §3.8。由 `0007_zone_contents.up.sql` 创建(切片
[10-zone-write](../slices/10-zone-write.md))。`0020_zone_contents_add_md5.up.sql`
加了 `md5` 列(切片 [26-s3-object-read-write](../slices/26-s3-object-read-write.md)):
`internal/zonewrite` 真实写入时和 `sha256` 一起流式累积算出,给 S3 协议和 Web 下载/分享
链接(切片 [52-web-download-etag](../slices/52-web-download-etag.md))共同用作 `ETag`,
不参与 `uq_zone_contents_sha_size` 的去重判断。`0025_zone_contents_ids_to_uuid.up.sql`
把 `id`/`device_id` 换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 内容账本主键(UUIDv7),`files.content_id` 引用它 |
| `sha256` | `CHAR(64) NOT NULL` | 内容哈希,小写十六进制 |
| `md5` | `CHAR(32) NULL` | 内容的 MD5,小写十六进制,供 S3 与 Web 下载/分享链接的 `ETag` 使用;升级前已存在的行是 `NULL`,此时 `ListObjectsV2` 输出空字符串、`GetObject` 与 Web 下载不带 `ETag` 响应头,不是遗漏 |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL` | 内容真实字节数 |
| `device_id` | `BINARY(16) NOT NULL` | 写在哪块已登记设备上(UUID),对应 `devices.id`,应用层维护,无外键约束 |
| `status` | `VARCHAR(16) NOT NULL DEFAULT 'pending'` | `pending`(写入前占位,可能是崩溃/失败残留)或 `committed`(已确认写入成功)(`CHECK` 约束) |
| `created_at` | `DATETIME(3) NOT NULL` | 行创建(即开始写入)时间(UTC) |

主键 `(id)`,唯一键 `uq_zone_contents_sha_size (sha256, size_bytes)`。

`pending` 行是写入中途或崩溃/失败残留:`zonevaultd` 启动时的 `Reconcile` 按 §3.8 记录的
`offset` 把对应 zone 文件 `truncate` 回滚,再删掉这一行(含它的段)。删除文件不会同步
级联删除已 `committed` 的行(见 §3.6);已经没有任何存活 `files` 引用的 `committed` 行,
由浅 GC(切片 [13-shallow-gc](../slices/13-shallow-gc.md),`POST
/api/v1/admin/gc/run`)整份删除——不管其分段落在哪个 zone,删除后若某个 zone 已经没有
任何剩余分段,该 zone 才会被物理 Reset;只要 zone 里还有一份存活内容,浅 GC 不会回收这个
zone,这是已知的浅 GC 局限。深度回收(跨 zone 搬迁存活数据)由深 GC(切片
[17-deep-gc](../slices/17-deep-gc.md),`POST /api/v1/admin/gc/deep/run`,详见
[HTTP_API.md](../HTTP_API.md) §11)补上。

[返回数据库目录](../SCHEMA.md)
