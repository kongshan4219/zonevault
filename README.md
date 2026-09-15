# ZoneVault

ZoneVault 是 Linux 上面向 Host-Managed SMR/ZBD 和 `zonefs` 的本地 Web 存储管理系统:
单一 Go 可执行文件内嵌 React 前端产物,提供日常使用和管理入口。

技术栈固定为 Go(后端)+ React/TypeScript(前端)+ MySQL 8.4(运行时元数据库),
详细边界见 [AGENTS.md](AGENTS.md) 第 1 节。功能按垂直切片增量实现,流程见第 4 节。

## 快速开始

```bash
# 前端 + 后端一起跑,复用项目根目录的 config.json,连接真实 MySQL
make dev

# 只构建二进制(先重建前端产物,再编译到 build/,不覆盖已安装二进制)
make build
```

`config.json`(未纳入版本控制,需自行创建)结构:

```json
{
  "listen_addr": ":28282",
  "cookie_secure": false,
  "mysql": {
    "host": "...", "port": 3306,
    "user": "...", "password": "...",
    "database": "zonevault", "tls": "preferred"
  },
  "upload_cache": {
    "dir": "/var/lib/zonevault/upload-cache",
    "max_bytes": "10g"
  }
}
```

个人开发阶段可用局域网 HTTP：`cookie_secure` 缺省或 `false` 时允许 HTTP 会话，
直接 TLS 请求仍设置 `Secure`。以后通过 Nginx 提供 HTTPS 时设为 `true`，并从 HTTPS
入口访问；该配置不依赖 `X-Forwarded-Proto`。旧配置中若已经写了 `true`，开发阶段
需显式改成 `false`。HTTP 会明文传输密码、会话和文件。

登录失败锁定阈值/时长（5 次、15 分钟）及 Cookie 的 12 小时有效期仍为固定值。
详见 [HTTP 兼容修复记录](docs/slices/30-lan-http-support.md)。

初始管理员账号由 `0002_users_seed_admin.up.sql` 播种,首次登录后应尽快用 CLI 换掉初始密码:

```bash
go run ./cmd/zonevaultd set-admin-password   # 交互式读取新密码,不接受命令行参数
go run ./cmd/zonevaultd -check               # 只校验 schema 是否为最新,不做任何改动
```

## 目录结构

```
cmd/zonevaultd/     服务入口(启动流程)+ set-admin-password 子命令
internal/auth/      密码哈希、会话/登录失败计数等鉴权逻辑
internal/config/    config.json 加载
internal/devices/   设备发现与登记业务逻辑,只读 internal/storage 暴露的 Scanner
internal/files/     文件管理树(节点表 + 内存镜像,parent_id 自引用)
internal/httpapi/   HTTP 接口 handler
internal/idgen/     统一生成各表主键使用的 UUIDv7
internal/messages/  写入/落地失败的站内消息通知
internal/migrate/   基于 internal/migrate/sql/*.up.sql 的 schema 迁移(无回滚)
internal/s3/        S3 访问密钥与桶绑定的业务逻辑
internal/s3api/     独立监听器上的原生 S3 协议端点(SigV4、对象读写、分段上传、公开读)
internal/s3sync/    本地桶与外部 S3 兼容端点的双向同步(含定时同步)
internal/storage/   直接接触 /sys、/proc/mounts 和 mkzonefs 的唯一一层
internal/uploadcache/ 上传缓存(流式落盘 + upload_tasks 队列),不碰 zonefs/设备
internal/webui/     go:embed 内嵌 web-ui 构建产物
internal/zonewrite/ zone 写入消费流水线 + 浅/深 GC + zone 用量统计
web-ui/             React + TypeScript 前端源码
designs/zonevault/  高保真原型,约定见该目录 README.md(独立于 web-ui,不参与构建)
docs/               权威文档(见下)+ docs/slices/ 切片设计文档
```

## 文档索引

- [AGENTS.md](AGENTS.md) —— 项目边界、协作流程、验证门禁、真实环境安全规则,AI 和人类协作者都先读这份。
- [docs/HTTP_API.md](docs/HTTP_API.md) —— 已验收切片实际实现的 HTTP 接口契约。
- [docs/SCHEMA.md](docs/SCHEMA.md) —— 已验收切片实际建出的 MySQL 表结构。
- [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) —— 安装、配置、安全边界、升级和回滚。
- `docs/slices/<编号>-<名称>.md` —— 每个切片的可行性结论、方案取舍、接口/表设计、验收标准,是该切片的完整设计记录。

## 切片进度

切片清单和进度以 [docs/slices/](docs/slices/) 下各切片文档开头的"状态"行为准,本文件不另维护
进度表(见 [AGENTS.md](AGENTS.md) 第 3 节)。一次列出全部切片的状态:

```bash
grep -m1 '^状态' docs/slices/*.md
```

## 真实环境安全

真实块设备、`zonefs` 挂载点、活动服务、生产配置、数据库、上传缓存目录默认只读。开发阶段 AI
可以用根目录 `config.json` 启动单个实例、按正常使用方式自验证;格式化、GC 等不可逆操作仍需明确
批准。细则见 [AGENTS.md](AGENTS.md) 第 6 节。
