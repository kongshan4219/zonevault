# 3.1 `schema_migrations`

记录本数据库跑过哪些迁移文件。由 `0000_schema_migrations.up.sql` 创建(切片 00)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `version` | `INT UNSIGNED NOT NULL` | 主键。迁移文件的 `NNNN` 前缀 |
| `name` | `VARCHAR(128) NOT NULL` | 迁移文件名的 `<name>` 部分 |
| `checksum` | `CHAR(64) NOT NULL` | 执行当时该文件的小写十六进制 SHA-256 |
| `state` | `ENUM('RUNNING','SUCCEEDED','FAILED') NOT NULL` | 行的生命周期 |
| `error_text` | `TEXT NULL` | `state='FAILED'` 时的 MySQL 报错,截断到 2000 字节 |
| `started_at` | `DATETIME(3) NOT NULL` | 开始执行时刻 |
| `finished_at` | `DATETIME(3) NULL` | 结束时刻,`RUNNING` 期间为 `NULL` |

主键 `(version)`,无其它索引。

**版本 0000 是自举文件**:它创建 `schema_migrations` 自己,所以每次启动无条件执行
(`CREATE TABLE IF NOT EXISTS` 保证幂等),执行后用 `INSERT IGNORE` 补上自己的行。这样版本 0
也在校验和链条里,不是盲区。

[返回数据库目录](../SCHEMA.md)
