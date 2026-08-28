# ZoneVault

ZoneVault 是 Linux 上面向 Host-Managed SMR/ZBD 和 `zonefs` 的本地 Web 存储管理系统:
单一 Go 可执行文件内嵌 React 前端产物,提供日常使用和管理入口。

技术栈固定为 Go(后端)+ React/TypeScript(前端)+ MySQL 8.4(运行时元数据库),
详细边界见 [AGENTS.md](AGENTS.md) 第 1 节。本仓库从空白 Schema 和新代码基开始,
按垂直切片增量实现,见第 4 节。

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
  "mysql": {
    "host": "...", "port": 3306,
    "user": "...", "password": "...",
    "database": "zonevault", "tls": "preferred"
  },
  "cookie_secure": true,
  "login_lock_threshold": 5,
  "login_lock_duration": "15m",
  "access_token_ttl": "15m",
  "refresh_token_ttl": "168h"
}
```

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
internal/httpapi/   HTTP 接口 handler
internal/migrate/   基于 internal/migrate/sql/*.up.sql 的 schema 迁移(无回滚)
internal/webui/     go:embed 内嵌 web-ui 构建产物
web-ui/             React + TypeScript 前端源码
designs/zonevault/  /design 产出的高保真原型(独立于 web-ui,不参与构建)
docs/               权威文档(见下)+ docs/slices/ 切片设计文档
```

## 文档索引

- [AGENTS.md](AGENTS.md) —— 项目边界、协作流程、验证门禁、真实环境安全规则,AI 和人类协作者都先读这份。
- [docs/HTTP_API.md](docs/HTTP_API.md) —— 已验收切片实际实现的 HTTP 接口契约。
- [docs/SCHEMA.md](docs/SCHEMA.md) —— 已验收切片实际建出的 MySQL 表结构。
- `docs/slices/<编号>-<名称>.md` —— 每个切片的可行性结论、方案取舍、接口/表设计、验收标准,是该切片的完整设计记录。

## 切片进度

| 编号 | 名称 | 状态 |
| :--- | :--- | :--- |
| [00](docs/slices/00-schema-bootstrap.md) | Schema 引导与启动校验 | 已合并 main,待用户黑盒验收 |
| [01](docs/slices/01-login.md) | 登录 | 已合并 main,待用户黑盒验收 |
| [02](docs/slices/02-home-shell.md) | 默认首页导航壳 | 已合并 main,待用户黑盒验收(文件管理功能待存储后端就绪后再实现) |

状态以 `git log` 和各切片文档的"状态"行为准,本表仅作导航,如有出入以前者为准。

## 真实环境安全

真实块设备、`zonefs` 挂载点、活动服务、生产配置、数据库默认只读,任何真实环境变更都需要
明确批准,细则见 [AGENTS.md](AGENTS.md) 第 6 节。
