# 架构概览

ZoneVault 由一个 Go 服务提供 Web 管理入口，内嵌 React + TypeScript 构建产物，元数据存储在
MySQL 8.4。真实设备访问集中在存储层；上传缓存和文件元数据不能代替内容已写入 zone 的证据。

| 位置 | 职责 |
| :--- | :--- |
| `cmd/zonevaultd/` | 配置、启动锁、服务装配与管理员密码引导命令 |
| `internal/auth/`、`internal/config/` | 密码、会话、登录限制与配置校验 |
| `internal/migrate/`、`internal/idgen/` | SQL 迁移与校验、UUIDv7 主键 |
| `internal/devices/`、`internal/storage/` | 设备发现登记、sysfs/挂载探测、zonefs I/O |
| `internal/files/` | 文件目录树、元数据持久化、回收站与分享 |
| `internal/uploadcache/` | 流式暂存、容量准入与上传任务队列 |
| `internal/zonewrite/` | 内容分配写入、去重、读取、用量统计与手动 GC |
| `internal/messages/` | 写入失败与定时同步失败的站内消息 |
| `internal/httpapi/` | Web 入口的 HTTP Handler |
| `internal/s3/`、`internal/s3api/` | 访问密钥与桶管理、独立监听器上的 S3 协议 |
| `internal/s3sync/` | 外部 S3 兼容端点双向同步与定时调度 |
| `internal/webui/`、`web-ui/` | 嵌入产物与 React 源码 |
| `designs/zonevault/` | 设计阶段的静态交互原型 |

Web 上传先进入缓存和任务队列，内容写入完成后才创建文件节点。S3 上传也有异步落地窗口；
客户端需要等待对象可见后再依赖读取或删除结果。设备 GC 只由管理员手动触发。

- 请求与响应：[HTTP API](HTTP_API.md)
- 表与迁移：[数据库结构](SCHEMA.md)
- 缓存、设备、网络边界：[部署与运维](DEPLOYMENT.md)
- 功能设计与算法依据：[切片目录](slices/README.md)
- 启动与测试约束：[工程约束](engineering/README.md)

[返回文档目录](README.md)
