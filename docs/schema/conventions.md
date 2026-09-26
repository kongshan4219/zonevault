# 1. 通用约定

- 引擎 `InnoDB`,字符集 `utf8mb4`,排序规则 `utf8mb4_bin`(表和连接都是)。
- 不使用 `BINARY` / `VARBINARY`,二进制值用十六进制或 Base64 字符串列存放——**主键/外键 id 列例外**:
  全部使用 `BINARY(16)` 存 UUIDv7(`github.com/google/uuid` 的 `uuid.NewV7()`),Go 侧写入用
  `id[:]`(16 字节切片)作为驱动参数,读取直接 `Scan` 进 `uuid.UUID`/`uuid.NullUUID`,不手工转换;
  对外 HTTP API 序列化成标准 UUID 字符串(如 `"018f4c2e-..."`,见 [HTTP_API.md](../HTTP_API.md)
  开头的通用约定)。选择 UUIDv7 是因为它的高位是时间戳,插入顺序和 `BIGINT AUTO_INCREMENT` 一样
  基本单调递增,不会像纯随机 UUIDv4 那样打乱 InnoDB 聚簇索引的顺序写入模式(
  见迁移 `0022`~`0033`;之前所有表的 id 曾是 `BIGINT UNSIGNED AUTO_INCREMENT`)。
- 时间列用 `DATETIME(3)`,存 UTC。连接以 `loc=UTC` + `parseTime=true` 打开。

[返回数据库目录](../SCHEMA.md)
