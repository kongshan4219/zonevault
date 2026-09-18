# 切片 49：会话过期行清理

状态：验收通过，已合并 `main`（`1a0ff88`）。
分支：`feature/slice-49-session-expiry-sweep`

## 1. 可行性

**解决的问题。** `sessions` 表（[SCHEMA.md](../SCHEMA.md) §3.3）的行只增不减：
`internal/auth/auth.go` 里只有两处删除路径——`Logout` 删掉自己那一行、`ChangePassword`
删掉同一用户的其它行——都不针对"已经过期"这个条件。一个从不主动登出、只是关掉浏览器
的用户，每次登录都会留下一行 12 小时后失效、但永远不会被删掉的记录。表会随使用时长
单调增长，`CheckSession` 每次请求都要在这张只涨不缩的表上做主键查找。

**为什么是新切片而不是挂靠原切片的缺陷修复。** 这不是"没达到已验收行为"：
[切片 03](03-session-restore.md) §3 决策 4 明确确认过 `CheckSession`"不删除过期行"，
[SCHEMA.md](../SCHEMA.md) §3.3 也写着"没有后台清理过期行的任务（留给后续切片按需
处理）"。清理能力是当时主动留空的后续工作，按 AGENTS.md §4 走新切片。

**跳过原型（AGENTS.md §4 第三条）。** 纯后台维护任务：没有新交互、没有视觉变化、不新增
也不修改任何 HTTP 接口、不改表结构。据此跳过"原型""字段与状态""接口""数据"四步，只保留
可行性与验收两个确认点，理由随可行性一并确认（用户 2026-09-19 确认）。

**项目边界。** 仍在第 1 节"本地 Web 存储管理系统"范围内：不新增依赖、不新增管理入口、
不改技术选型、不新增配置项。

**技术方案对比。**

| 方案 | 做法 | 取舍 |
| :--- | :--- | :--- |
| **A（采纳）** | 新增后台定时协程，每小时扫一次，按 `expires_at` 批量删除过期行 | 复用 [切片 37](37-s3-scheduled-sync.md) `s3sync.Service.RunScheduler`、[切片 44](44-storage-stats-and-trash-retention.md) `files.Service.RunTrashRetentionSweep` 已经建立的同一种后台协程惯例；清理时机确定、与用户是否登录无关；代价是多一个常驻 goroutine（和已有两个同构） |
| B | 登录时顺手清理当前用户的过期行 | 不需要新协程，但不再登录的账号残留永远清不掉，清理时机完全不可控；还把一次维护工作压进登录这条延迟敏感的路径 |
| C | 维持现状不清理 | 已在 SCHEMA §3.3 记录为已知现状；用户本轮明确要求处理，不采纳 |

**用户决策（2026-09-19）：** 做，采用方案 A。

## 2. 实现

`internal/auth`（纯新增，不修改任何现有函数体）：

- `SessionSweepBatchSize = 1000`：单条 `DELETE` 的行数上限。
- `PurgeExpiredSessions(ctx) (int64, error)`：循环执行
  ``DELETE FROM `sessions` WHERE expires_at < ? LIMIT 1000``，直到某一轮删掉的行数
  少于批大小为止，返回总共删除的行数。分批而不是一条 `DELETE` 删光，是为了避免首次
  启动时积压的大量历史行造成一次长事务、长时间持有行锁。
- `RunSessionSweep(ctx, scanInterval)`：`time.Ticker` 循环，`ctx` 取消即返回，单轮失败
  安静跳过、下一轮再试——和 `files.Service.RunTrashRetentionSweep` 逐行同构。

判定条件用 `cfg.now()`（本包既有约定，不额外 `.UTC()`），和 `CheckSession` 里
`expiresAt.After(cfg.now())` 是同一把时钟、同一个边界：被删掉的行一定是
`CheckSession` 已经会判为 `NOT_AUTHENTICATED` 的行，**不可能删掉任何一个当前仍然有效的
会话**。`expires_at` 恰好等于当前时刻的行按严格小于保留，交给下一轮。

`cmd/zonevaultd/main.go`：在现有 `filesService.RunTrashRetentionSweep` 一行旁边新增
`go authService.RunSessionSweep(context.Background(), time.Hour)`。扫描周期取 1 小时——
会话 TTL 是 12 小时，过期行多留最多一小时没有任何副作用，不需要更细的粒度（同切片 44
回收站保留策略取 1 小时的理由）。首轮在启动一小时后触发，不在启动时立刻扫一次：与已有
两个后台协程的行为保持一致，且启动路径已经有单实例锁和 reconcile，不再往里塞维护动作。

不涉及：HTTP 接口、表结构（`idx_sessions_expires_at` 索引 [切片 01](01-login.md) 建表时
已存在，本次正好用上）、前端、配置文件。[SCHEMA.md](../SCHEMA.md) §3.3 末句"没有后台
清理过期行的任务"随实现同批改写。

## 3. 验收标准与验证

**黑盒验收标准（用户视角）：**

1. 登录、刷新页面保持登录、登出这条既有闭环行为完全不变。
2. 一个已登录的会话在服务运行跨过清理周期后不掉线（不会误删有效会话）。
3. 登出或会话到期后，该 token 立即不可用（原有行为不变）。
4. 已过期的 `sessions` 行会在一小时内从数据库里消失——可直接查
   `SELECT COUNT(*) FROM sessions WHERE expires_at < NOW(3)` 验证其归零。

**AI 自验证（以下均为实际执行的结果，不是声称）：**

- `internal/auth` 新增 4 个单测，全部通过：
  - `TestPurgeExpiredSessionsRemovesOnlyExpiredRows`——三行会话（已过期／`expires_at`
    恰好等于当前时刻／仍然有效）中只删掉第一行，边界行保留，有效会话在清理之后
    `CheckSession` 依然通过。
  - `TestPurgeExpiredSessionsDeletesBeyondOneBatch`——`SessionSweepBatchSize + 1`
    行过期会话一次调用全部删干净，覆盖分批循环本身（不是只删一批就返回）。
  - `TestPurgeExpiredSessionsOnAnEmptyTableIsANoOp`——空表返回 0、不报错。
  - `TestRunSessionSweepPurgesOnTickAndStopsOnCancel`——10ms 周期下到点真的执行清理，
    `ctx` 取消后协程真的返回。
- `internal/auth` 整包：`ok`（17.0s）。
- 全量 `make test`（`-p 1`，真实 `config.json` 的 MySQL，`zvtest_` 前缀隔离）：
  全部包 `ok`，退出码 0，总耗时约 7.6 分钟；最慢的 `internal/httpapi` 118.7s、
  `internal/s3sync` 101.7s，都在切片 48 之后的正常区间内。
- `make build`：前端 `tsc -b && vite build` 通过，`internal/webui/dist` 产物哈希与已提交
  版本一致（确定性构建，工作区无新增改动），`go build` 产出 `build/zonevaultd`。

**未做的验证，如实记录：** 没有启动 `zonevaultd` 做真实服务端冒烟。自验证时
`pgrep -af zonevaultd` 显示有一个用户自己启动的实例（`go run ./cmd/zonevaultd`）正在
运行，按 AGENTS.md §6"同一配置只运行一个实例""不得停止、重启、替换用户启动的活动实例"，
没有再起第二个实例，也没有触碰这个进程。因此"启动后台协程的真实进程行为"和 §3 的第 4 条
标准（一小时后过期行归零）需要你在黑盒验收时确认——**验收前需要用新构建的二进制重启
服务**，当前正在跑的实例是改动之前的版本，不包含这个清理协程。
