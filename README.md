# ZoneVault

ZoneVault 是面向 Linux Host-Managed SMR/ZBD 和 `zonefs` 的本地归档存储管理系统。

项目使用 Go 后端和 React + TypeScript Web UI，以 MySQL 8.4 保存权威元数据，
并以单一 Go 可执行文件嵌入 Web UI 进行交付。

当前阶段：产品需求与生命周期设计文档已移除，项目重新设计中；仅保留数据库 Schema 设计草案。

- [MySQL 8.4 Schema 设计](docs/SCHEMA.md)

本仓库从空白 Schema 和新代码基开始实现。
