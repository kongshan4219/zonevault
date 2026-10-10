# 3.12 `buckets`

S3 桶与既有目录的绑定关系，两种访问入口共用同一文件树。一个目录至多绑定一个桶，公开读默认关闭。

由 SQLite 基线 [`0012_buckets.up.sql`](../../internal/migrate/sqlite/sql/0012_buckets.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 主键(UUIDv7) |
| `owner_id` | `BLOB NOT NULL CHECK (length(owner_id) = 16)` | 对应 `users.id`,应用层维护,无外键约束 |
| `name` | `TEXT COLLATE BINARY NOT NULL CHECK (length(name) <= 63)` | 全局唯一(原生协议是路径风格寻址,没有用户前缀),规则见 HTTP_API.md §14.5 |
| `root_file_id` | `BLOB NOT NULL CHECK (length(root_file_id) = 16)` | 对应 `files.id` 且该节点 `type='folder'`,应用层维护,无外键约束 |
| `created_at` | `INTEGER NOT NULL` | UTC |
| `public_read` | `INTEGER NOT NULL DEFAULT 0 CHECK (public_read IN (0, 1))` | 桶级匿名对象读取开关，0 关闭、1 开启；不影响单文件分享 |

`public_read` 对应
[切片 31](../slices/31-s3-bucket-public-read.md)。既有桶和新建桶均默认关闭；
不新增索引；CHECK 与应用层均约束值为 0/1。设置开关按桶 ID 和所有者在 IMMEDIATE 写事务内核对归属并写入明确值，
重复设置成功；解绑删除行，重新建桶不继承公开状态。桶查询直接读库，不缓存公开权限。

主键 `(id)`,唯一索引 `uq_buckets_name (name)`、`uq_buckets_root_file_id (root_file_id)`
(DB 层面保证"一个目录只能绑一个桶")。**嵌套包含关系**(桶根不能在另一个桶子树内/包含
另一个桶)无法用普通索引表达,由 `internal/s3.Service.CreateBucket` 在应用层校验,只在
同一个 `owner_id` 内比较。

`internal/files.Service` 持有一个只读钩子字段 `BucketRootFileIDs
func(ctx) (map[uuid.UUID]struct{}, error)`,由 `cmd/zonevaultd/main.go` 组装时接上
`s3.Service.BucketRootFileIDs`(避免 `files`/`s3` 两个包互相引用成环)。`Move`/
`BatchMoveFiles`/`Delete`/`BatchDeleteFiles` 在改变节点存在性或位置前调用它,命中
`buckets.root_file_id` 的节点一律拒绝(`FOLDER_BOUND_AS_BUCKET`,见 HTTP_API.md
§14.7)——删除会检查整个待删除子树(防止删除祖先目录连带摧毁子树里的桶根),移动只检查
被移动节点自身。不参与 `zonevaultd` 启动时的 `LoadAll` 内存树——`internal/s3.Service`
直接查库。

[返回数据库目录](../SCHEMA.md)
