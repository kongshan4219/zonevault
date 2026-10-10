# 3.13 `file_shares`

文件或目录的分享链接，一个 `file_id` 至多一条记录。重新生成使用 `ON CONFLICT(file_id) DO UPDATE` 换发 token；明文 token 用于界面再次展示。过期在读取时判断。

由 SQLite 基线 [`0013_file_shares.up.sql`](../../internal/migrate/sqlite/sql/0013_file_shares.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `file_id` | `BLOB NOT NULL CHECK (length(file_id) = 16)` | 主键,直接是 `files.id`,应用层维护,无外键约束;是主键这一点本身就保证了"一个文件至多一条活跃分享" |
| `token` | `TEXT COLLATE BINARY NOT NULL CHECK (length(token) <= 64)` | 64 位十六进制,`GET /public/s/{token}`(HTTP_API.md §16)的路径参数。**明文存储,不哈希**——和 `sessions.token_hash` 不同,分享链接要能在"已分享"弹窗里随时原样再展示给用户,产品要求本身就要求可逆 |
| `expires_at` | `INTEGER NULL` | `NULL` 表示永久有效 |
| `created_at` | `INTEGER NOT NULL` | 生成/最近一次"重新生成"的时间(UTC) |

主键 `(file_id)`,唯一键 `uq_file_shares_token (token)`(`GET /public/s/{token}`
的查询入口)。过期是**读的时候才判定**,不做定时清理:`expires_at` 已经过了
的行还留在表里,`internal/files.Service` 在响应列表接口、处理
`GET /public/s/{token}` 时按当前时间现算,超时一律当"未分享"/`404` 处理
(`Node.ActiveShare`)。文件被删除(`DELETE /api/v1/files/{id}` 及批量版本,
§3.6)时,这张表里对应的行在同一个事务里被物理删除,分享访问随之自然失效。
`zonevaultd` 启动时的 `LoadAll` 把这张表一起读进 `internal/files.Service`
的内存镜像(§3.6),不是独立生命周期。

[返回数据库目录](../SCHEMA.md)
