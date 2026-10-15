# 2. 变更方式

结构以 SQL 源码维护，不提供自动降级或 down 迁移。

- SQLite 的实际 SQL 位于 `internal/migrate/sqlite/sql/NNNN_<name>.up.sql`，由 `go:embed`
  嵌入。文件原文就是执行内容，业务代码不内联 DDL。
- 编号从 `0000` 连续递增，文件名匹配 `^[0-9]{4}_[a-z0-9_]+\.up\.sql$`，不允许缺号、重号、
  子目录或不匹配的文件。每个结构动作独立文件，一个版本只处理一张表；种子账号单独文件。
- 已执行的 SQL 不可改写，需要调整时追加下一编号。文件 SHA-256 与成功记录逐项核对。
- SQLite 支持事务 DDL。启动时在 IMMEDIATE 事务内校验并执行整批待应用文件，DDL 与成功记录
  一起提交；任一语句或提交失败，整批回滚，不留下半完成的表和 RUNNING/FAILED 记录。
- MySQL 的 `internal/migrate/sql/` 原文仅保留为历史，不再嵌入或执行。SQLite 从最终结构
  建立独立基线，不导入 MySQL 记账或数据；开发环境切换规则见[切片 54](../slices/54-sqlite-metadata.md)。

新增变更按[开发流程](../development-workflow.md)确认涉及的设计后执行：追加 SQL → 相关测试
→ 全量门禁 → 同步逐表文档及受影响的功能或机制说明。SQL 迁移版本继续按上述规则递增。

[返回数据库目录](../SCHEMA.md)
