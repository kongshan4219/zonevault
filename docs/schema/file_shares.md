# 3.13 `file_shares`

单个文件或文件夹的分享链接(切片 [33-file-share-links](../slices/33-file-share-links.md)
§5,替代 `files.is_public`;切片 [34-folder-share-links](../slices/34-folder-share-links.md)
§5 把适用范围从"仅文件"放开到"文件或文件夹",表结构本身未变):一个
`file_id` 至多一条**活跃**记录,`POST /api/v1/files/{id}/share`(HTTP_API.md
§7.14)按 `file_id` upsert(`INSERT ... ON DUPLICATE KEY UPDATE`),不管调用前
是否已有记录都会换发新 `token`。由 `0035_files_share_links.up.sql` 创建,
同一份迁移把存量 `files.is_public=1` 的行迁移成本表记录(`token` 用 MySQL
自带的 `RANDOM_BYTES(32)` 逐行生成)、随后删掉 `is_public` 列。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `file_id` | `BINARY(16) NOT NULL` | 主键,直接是 `files.id`,应用层维护,无外键约束;是主键这一点本身就保证了"一个文件至多一条活跃分享" |
| `token` | `CHAR(64) NOT NULL` | 64 位十六进制,`GET /public/s/{token}`(HTTP_API.md §16)的路径参数。**明文存储,不哈希**——和 `sessions.token_hash` 不同,分享链接要能在"已分享"弹窗里随时原样再展示给用户,产品要求本身就要求可逆 |
| `expires_at` | `DATETIME NULL` | `NULL` 表示永久有效 |
| `created_at` | `DATETIME NOT NULL` | 生成/最近一次"重新生成"的时间(UTC) |

主键 `(file_id)`,唯一键 `uq_file_shares_token (token)`(`GET /public/s/{token}`
的查询入口)。过期是**读的时候才判定**,不做定时清理:`expires_at` 已经过了
的行还留在表里,`internal/files.Service` 在响应列表接口、处理
`GET /public/s/{token}` 时按当前时间现算,超时一律当"未分享"/`404` 处理
(`Node.ActiveShare`)。文件被删除(`DELETE /api/v1/files/{id}` 及批量版本,
§3.6)时,这张表里对应的行在同一个事务里被物理删除,分享访问随之自然失效。
`zonevaultd` 启动时的 `LoadAll` 把这张表一起读进 `internal/files.Service`
的内存镜像(§3.6),不是独立生命周期。

[返回数据库目录](../SCHEMA.md)
