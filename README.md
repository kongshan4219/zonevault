# ZoneVault

Linux 上面向 Host-Managed SMR/ZBD 和 `zonefs` 的本地 Web 存储管理系统。
Go 可执行文件内嵌 React + TypeScript 前端，使用 MySQL 8.4 保存元数据。

项目说明统一在 `docs/`，从下面的入口按需阅读。

| 我想了解 | 文档入口 |
| :--- | :--- |
| 启动开发、构建项目 | [开发指南](docs/development.md) |
| 安装、配置、设备准备与升级 | [部署与运维](docs/DEPLOYMENT.md) |
| 模块职责与代码位置 | [架构概览](docs/architecture.md) |
| HTTP 接口与错误语义 | [HTTP API](docs/HTTP_API.md) |
| 数据表与迁移约定 | [数据库结构](docs/SCHEMA.md) |
| 功能范围、设计理由与状态 | [切片目录](docs/slices/README.md) |
| 测试、启动锁与验证边界 | [工程约束](docs/engineering/README.md) |
| 查看或维护交互原型 | [原型说明](docs/prototypes/README.md) |
| 同步、整理与检查文档 | [文档维护](docs/maintenance/documentation.md) |

[完整文档目录](docs/README.md) · [AI 开发契约](AGENTS.md)
