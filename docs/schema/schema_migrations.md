# 3.1 `schema_migrations`

记录本数据库已提交的 SQLite 迁移文件及校验和。失败的整批迁移和记账一起回滚；正常记录只有 `SUCCEEDED`。

由 SQLite 基线 [`0000_schema_migrations.up.sql`](../../internal/migrate/sqlite/sql/0000_schema_migrations.up.sql) 创建。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `version` | `INTEGER NOT NULL CHECK (version >= 0)` | 主键。迁移文件的 `NNNN` 前缀 |
| `name` | `TEXT COLLATE BINARY NOT NULL CHECK (length(name) <= 128)` | 迁移文件名的 `<name>` 部分 |
| `checksum` | `TEXT COLLATE BINARY NOT NULL CHECK (length(checksum) <= 64)` | 执行当时该文件的小写十六进制 SHA-256 |
| `state` | `TEXT NOT NULL CHECK (state IN ('RUNNING', 'SUCCEEDED', 'FAILED'))` | 正常为 SUCCEEDED；非成功值阻止启动 |
| `error_text` | `TEXT NULL CHECK (length(error_text) <= 2000)` | 保留的诊断字段，正常为 NULL，长度上限 2000 字符 |
| `started_at` | `INTEGER NOT NULL` | 开始执行时刻 |
| `finished_at` | `INTEGER NULL` | 成功提交前记录的结束时刻 |

主键 `(version)`,无其它索引。

版本 0000 创建记账表并记录自身校验和，与后续迁移在同一事务提交。已有库首先只读校验
全部已应用记录，成功后才执行待应用 SQL。`RUNNING`/`FAILED` 仅用于拒绝异常记账；失败信息
直接返回启动错误，不在回滚后另外写入记录。

[返回数据库目录](../SCHEMA.md)
