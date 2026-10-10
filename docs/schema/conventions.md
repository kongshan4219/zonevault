# 1. 通用约定

- 元数据库为 SQLite，表使用 `STRICT`；文本采用 `BINARY` 比较，不做大小写折叠或 Unicode
  规范化。文本长度、非负整数、布尔和状态范围显式写在 CHECK 中，不能依赖类型名称隐式限制。
- UUIDv7 使用 `BLOB`，`CHECK(length(id)=16)`；Go 写入传 `id[:]`，读取仍 Scan 到
  `uuid.UUID` / `uuid.NullUUID`。根目录 `parent_id` 保留全零 UUID，不能换成 NULL 绕过重名约束。
- 时间用 `INTEGER` 保存 Unix 毫秒，Go 侧统一经 `internal/database` 转换 `time.Time` 和
  `sql.NullTime`，读取为 UTC。HTTP 时间格式维持原契约；数据库不会保存比毫秒更细的精度。
- SQLite 整数为有符号 64 位。非负业务字段加 CHECK；超出 `int64` 范围的 Go 无符号参数必须
  返回错误，不能截断或转浮点数。普通文本和哈希保持 TEXT；内容字节仍存 zonefs。
- 跨表关联仍由应用层维护，不新增外键级联。连接开启 `foreign_keys`，便于未来显式约束生效，
  但不能据此声称现有表已有外键。
- 用户名搜索保留原来大小写敏感的 LIKE 通配符语义，通过 GLOB 模式转换实现；普通文件名
  搜索继续由内存树按既有逻辑处理。不要使用 SQLite 默认 LIKE 替换并改变大小写行为。

连接、事务、文件位置及耐久性见[SQLite 运行约束](../engineering/sqlite.md)。

[返回数据库目录](../SCHEMA.md)
