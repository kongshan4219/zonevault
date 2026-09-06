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
internal/migrate/   基于 internal/migrate/sql/*.up.sql 的 schema 迁移(无回滚)
internal/storage/   直接接触 /sys、/proc/mounts 和 mkzonefs 的唯一一层
internal/uploadcache/ 上传缓存(流式落盘 + upload_tasks 队列),不碰 zonefs/设备
internal/webui/     go:embed 内嵌 web-ui 构建产物
internal/zonewrite/ zone 写入消费流水线 + 浅/深 GC + zone 用量统计
web-ui/             React + TypeScript 前端源码
designs/zonevault/  /design 产出的高保真原型(独立于 web-ui,不参与构建)
docs/               权威文档(见下)+ docs/slices/ 切片设计文档
```

## 文档索引

- [AGENTS.md](AGENTS.md) —— 项目边界、协作流程、验证门禁、真实环境安全规则,AI 和人类协作者都先读这份。
- [docs/HTTP_API.md](docs/HTTP_API.md) —— 已验收切片实际实现的 HTTP 接口契约。
- [docs/SCHEMA.md](docs/SCHEMA.md) —— 已验收切片实际建出的 MySQL 表结构。
- [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) —— 安装、配置、安全边界、升级和回滚。
- `docs/slices/<编号>-<名称>.md` —— 每个切片的可行性结论、方案取舍、接口/表设计、验收标准,是该切片的完整设计记录。

## 切片进度

| 编号 | 名称 | 状态 |
| :--- | :--- | :--- |
| [00](docs/slices/00-schema-bootstrap.md) | Schema 引导与启动校验 | 验收通过 |
| [01](docs/slices/01-login.md) | 登录 | 验收通过 |
| [02](docs/slices/02-home-shell.md) | 默认首页导航壳 | 验收通过(文件管理功能待存储后端就绪后再实现) |
| [03](docs/slices/03-session-restore.md) | 会话恢复 | 验收通过 |
| [04](docs/slices/04-admin-console.md) | 后台管理控制台 | 验收通过 |
| [05](docs/slices/05-super-admin-protection.md) | 管理员权限保护 | 验收通过 |
| [06](docs/slices/06-device-discovery.md) | 设备发现与登记 | 验收通过 |
| [07](docs/slices/07-device-format.md) | 设备格式化 | 验收通过 |
| [08](docs/slices/08-file-browser.md) | 文件管理(占位后端) | 验收通过 |
| [09](docs/slices/09-upload-cache.md) | 上传缓存(真实存储引擎接入·一期) | 验收通过 |
| [10](docs/slices/10-zone-write.md) | zone 写入 | 验收通过(pending 节点设计已被切片 16 推翻) |
| [11](docs/slices/11-admin-dashboard.md) | 后台看板 | 验收通过 |
| [12](docs/slices/12-admin-unlock.md) | 管理员解锁 | 验收通过 |
| [13](docs/slices/13-shallow-gc.md) | 浅 GC | 验收通过 |
| [14](docs/slices/14-zone-usage.md) | Zone 用量卡片 | 验收通过 |
| [15](docs/slices/15-admin-list-scope.md) | 普通管理员用户列表可见范围收紧 | 验收通过 |
| [16](docs/slices/16-defer-file-commit.md) | 文件延迟落库(推翻切片 10 的 pending 节点设计) | 验收通过 |
| [17](docs/slices/17-deep-gc.md) | 深 GC | 验收通过 |
| [18](docs/slices/18-orphan-zone-reclaim.md) | 孤儿 zone 回收 | 验收通过 |
| [19](docs/slices/19-web-change-password.md) | Web 端修改密码 | 验收通过 |
| [20](docs/slices/20-file-list-pagination.md) | 文件列表分页 / 无限滚动切换 | 验收通过 |
| [21](docs/slices/21-directory-upload.md) | 目录上传 | 验收通过 |
| [22](docs/slices/22-batch-file-operations.md) | 文件列表批量操作 | 验收通过 |
| [23](docs/slices/23-recycle-bin.md) | 回收站 | 验收通过 |
| [24](docs/slices/24-write-failure-notifications.md) | 写入失败消息通知 | 验收通过 |

全部 25 个切片(00-24)均已合并 main 并通过用户黑盒验收。状态以 `git log` 和各切片
文档的"状态"行为准,本表仅作导航,如有出入以前者为准。

## 真实环境安全

真实块设备、`zonefs` 挂载点、活动服务、生产配置、数据库默认只读,任何真实环境变更都需要
明确批准,细则见 [AGENTS.md](AGENTS.md) 第 6 节。
