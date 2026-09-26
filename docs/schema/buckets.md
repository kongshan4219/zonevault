# 3.12 `buckets`

S3 桶绑定关系(切片 [25-s3-endpoint-and-buckets](../slices/25-s3-endpoint-and-buckets.md)
§1.3/§5.2):一个桶绑定一个**已存在**的 `files` 目录节点,桶内对象就是该目录下的 `files`
树节点本身,不是独立的对象存储——同一份数据,S3 客户端和 Web UI 看到的是同一棵树。由
`0018_buckets.up.sql` 创建。`0032_buckets_ids_to_uuid.up.sql` 把 `id`/`owner_id`/
`root_file_id` 换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7) |
| `owner_id` | `BINARY(16) NOT NULL` | 对应 `users.id`,应用层维护,无外键约束 |
| `name` | `VARCHAR(63) NOT NULL` | 全局唯一(原生协议是路径风格寻址,没有用户前缀),规则见 HTTP_API.md §14.5 |
| `root_file_id` | `BINARY(16) NOT NULL` | 对应 `files.id` 且该节点 `type='folder'`,应用层维护,无外键约束 |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |
| `public_read` | `TINYINT(1) NOT NULL DEFAULT 0` | 桶级匿名对象读取开关，0 关闭、1 开启；不影响单文件分享 |

`public_read` 由 `0034_buckets_add_public_read.up.sql` 添加，对应
[切片 31](../slices/31-s3-bucket-public-read.md)。既有桶和新建桶均默认关闭；
不新增索引或 CHECK，应用层只写 0/1。设置开关按桶 ID 和所有者在事务内锁定行并写入明确值，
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
