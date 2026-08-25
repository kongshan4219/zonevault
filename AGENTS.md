# ZoneVault AI 开发契约

本文件约束 AI 在 ZoneVault 仓库中的开发行为。项目从空白 Schema 和新代码基开始实现。

## 1. 项目边界

- ZoneVault 是 Linux 上面向 Host-Managed SMR/ZBD 和 `zonefs` 的本地 Web 存储管理系统。
- 后端固定使用 Go；Web UI 固定使用 React + TypeScript；运行时元数据库固定使用 MySQL 8.4。
- 单一 Go 可执行文件嵌入 React 产物，Web UI 是日常使用和管理入口。
- 不得引入 PRD 未批准的替代技术栈、元数据后端、管理入口或 API 边界。
- 新增网络依赖、运行时依赖或改变核心技术选型前，必须获得用户明确同意。

## 2. 权威文档

- `docs/PRD.md`：产品目标、功能范围、优先级和验收标准。
- `docs/REQUIREMENTS.md`：获批后的可实现需求与状态追踪，文件建立后作为开发基线。
- `docs/HTTP_API.md`：版本化 HTTP API 契约，文件建立后作为前后端共同约束。
- `docs/DEPLOYMENT.md`：安装、配置、安全边界、升级和回滚。

用户可见行为必须先映射到 PRD 需求编号；需求未覆盖时先更新并获批产品基线。

## 3. 工作方式

1. 检查 Git 状态、需求、相关代码、测试面和硬件假设。
2. 在独立分支实现最小内聚变更，保留用户未提交修改。
3. 先运行最窄相关测试，再运行全量门禁。
4. 复核崩溃点、错误路径、授权、真实设备风险和缺失测试。
5. 用户批准并完成合并后，确认源提交已包含在 `main` 且工作区干净，再删除本地源分支。

分支使用 `feature/`、`fix/`、`docs/`、`test/` 或 `chore/` 前缀和小写 kebab-case。
未经用户验证并明确批准，不得合并回 `main`。
已合并的本地工作分支使用 `git branch -d` 安全删除，不得强制删除未合并分支，不得删除当前分支或
`main`。
远程分支只有在用户明确要求时才可删除。

## 4. 真实环境安全

真实块设备、`zonefs` 挂载点、活动服务、生产配置、数据库、锁和日志默认只读。

- 不得停止、重启、替换或重配活动实例。
- 不得对真实设备或数据执行写入、初始化、挂载、卸载、Reset、格式化、恢复、Truncate 或 GC。
- 任何真实环境变更都必须先获得用户对确切命令、目标、影响和恢复方案的明确批准。
- 测试只使用临时 MySQL、目录、配置、锁、日志和合成设备标识。
- 开发构建输出到 `/tmp`，不运行 `go install`，不覆盖已安装二进制。

## 5. 验证门禁

| 修改类型 | 最小验证 |
| :--- | :--- |
| Go 代码 | 相关包测试，再执行 `env GOCACHE=/tmp/zonevault-go-build-cache go test ./...` |
| CLI、启动或配置 | 全部 Go 测试，再执行 `go build -buildvcs=false -o /tmp/zonevault-dev-build .` |
| React 源码 | `npm --prefix web-ui run build`，再构建 Go 二进制到 `/tmp` |
| HTTP API | 相关 Handler 测试、全部 Go 测试，并同步检查 `docs/HTTP_API.md` |
| 纯文档 | `git diff --check`、失效引用和需求/API 一致性检查 |

数据库改动必须对隔离临时 MySQL 运行全量测试。自动化测试不代表真实硬件验收通过。

## 6. 交付说明

- 只声称实际运行并通过的检查。
- 总结需求映射、修改结果、分支、提交和验证状态。
- 明确说明是否操作过真实 HM-SMR/ZBD 设备、生产配置、数据库或活动服务。
