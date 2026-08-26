# ZoneVault

ZoneVault 是面向 Linux Host-Managed SMR/ZBD 和 `zonefs` 的本地归档存储管理系统。

项目使用 Go 后端和 React + TypeScript Web UI，以 MySQL 8.4 保存权威元数据，
并以单一 Go 可执行文件嵌入 Web UI 进行交付。

当前阶段：M1 生命周期设计已批准，M2 Schema 设计正在评审，尚未进入实现。

- [产品需求文档](docs/PRD.md)
- [P0 需求与状态追踪](docs/REQUIREMENTS.md)
- [M1 生命周期、事务与崩溃恢复设计](docs/LIFECYCLE_DESIGN.md)
- [M2 MySQL 8.4 Schema 设计](docs/SCHEMA.md)

本仓库从空白 Schema 和新代码基开始实现。
