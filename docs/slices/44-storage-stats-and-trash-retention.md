# 切片 44：存储用量统计 + 回收站保留策略

状态：验收通过，已合并 `main`（`860625e`）。全量 `go test ./...` 门禁受宿主机内存压力
影响连续 3 次未能跑完（非代码问题），用户在知悉这一点后确认验收，详见 §6。
分支：`feature/slice-44-storage-stats-and-trash-retention`（已删除；提交 `d5e86bd` 设计
确认、`9db6445` 实现）

## 1. 可行性

**解决的问题。** 侧栏自切片 02 起就有一处"存储用量统计 · 即将开放"的占位（`.storage-meter`/
`.storage-bar`，进度条恒为 0%）；回收站自切片 23 起只能靠用户手动"还原"/"彻底删除"/
"清空回收站"管理，被删除的内容会无限期留在回收站里，不会自动清理。用户直接指定这次做
这两项，合并成一个切片，并给出了明确的范围：

- 存储配额只做**已使用容量统计**（不做配额上限、不做超限拦截上传）。
- 回收站保留策略固定 **30 天**（不做成可配置项）。

**项目边界。** 仍在第 1 节"本地 Web 存储管理系统"边界内，不引入新依赖、不新增管理入口。

**技术形状与复用。** 两个功能形状不同（一个是只读统计展示，一个是后台清理策略），但都很薄，
都复用已有惯例，合并到一个切片可行：

- 存储统计复用 `internal/files.Service` 现有 `Stats()`/`TrashStats()`（当前是全用户聚合，
  供 `GET /api/v1/admin/overview` 用）的同一套"遍历内存节点树求和"模式，新增一个按当前
  用户过滤的版本；天然不含回收站——内存节点树（`s.nodes`）本来就只装存活节点，回收站是
  独立的 `s.trash`/`trashed_files`。
- 回收站保留策略复用 [37-s3-scheduled-sync](37-s3-scheduled-sync.md) 已经建立的"后台协程
  定时扫描"惯例（`s3sync.Service.RunScheduler`，`cmd/zonevaultd/main.go` 里
  `go xxx.Run(ctx, interval)` 启动方式）；删除动作复用 `EmptyTrash`/`PurgeDeleted`
  已有的"直接 `DELETE FROM trashed_files`"逻辑——不涉及物理 zone 回收，那是独立的 Deep GC
  环节（切片 17/18）负责，这次不碰、不重复实现。

**结论：做。** 字段/接口/数据设计见 §3～§5，已经过用户确认（"没问题"），进入实现。

## 2. 原型（轻量，文字确认，未走 `/design` 完整流程）

侧栏现状（`web-ui/src/pages/front/FrontSidebar.tsx` `.storage-meter` 块）：一条细进度条
（`<i style={{"--pct": "0%"}}/>`）+ "存储用量统计 · 即将开放"文案。

**确认后的处理**：没有配额上限，进度条没有分母可言，继续展示恒为 0% 的进度条会造成
误解——**去掉进度条，只保留一行文字**："已使用 {`formatBytes(usedBytes)`}"（如"已使用
1.2 GB"），复用项目里已经在 4 个文件里各自实现过一份的 `formatBytes` 惯例（本次在
`FrontSidebar.tsx` 里新增第 5 份局部实现，和现状"不共享，各自本地实现"的惯例一致，不做
成新的共享工具函数）。

回收站保留策略**不做 UI 提示**（不在回收站页面标"N 天后自动清除"），是纯后台策略。

## 3. 字段与状态

**前端状态（`web-ui/src/pages/front/FrontSidebar.tsx`）。** 新增：

| 状态 | 类型 | 说明 |
| :--- | :--- | :--- |
| `usedBytes` | `number \| null` | 当前用户已用容量（字节），`null` 表示还没拉取到 |

组件挂载时（`useEffect`，依赖数组为空）调用新接口拉取一次；`usedBytes` 为 `null` 期间保留
"存储用量统计…"占位文案（拉取很快，不做加载骨架屏），拉到之后换成"已使用
{`formatBytes(usedBytes)`}"。请求失败时静默保留占位文案（这是一个装饰性统计展示，不是
关键路径，不需要错误提示打断使用）。`FrontSidebar` 被 `HomeShell`/`TrashPage`/
`S3CredentialsPage`/`S3BucketsPage` 四个页面各自独立渲染（不是共享的路由级 layout），
切换页面即重新挂载、重新拉取一次，足够新鲜，不需要额外的"上传/删除后主动刷新"机制。

**回收站保留策略**不涉及任何前端状态——纯后台行为，用户能观察到的效果只是"删除超过 30
天的条目某天突然从回收站列表消失"，没有倒计时展示。

## 4. 接口

新增 `GET /api/v1/files/stats`，鉴权同 `GET /api/v1/files`（`requireAuthenticated`），
只返回当前用户自己的统计（不接受任何查询参数，不能查别人）：

```json
{ "usedBytes": 137904488550 }
```

`usedBytes` 是当前用户名下**存活文件**（`type=file`，不含文件夹、不含回收站）的
`size_bytes` 求和，和 `GET /api/v1/admin/overview` 的 `storage.logicalBytes`
（[HTTP_API.md §8.1](../HTTP_API.md)）算法一致，只是按 `ownerID` 过滤到当前用户，不是
全用户聚合。

回收站保留策略**不新增任何 HTTP 接口**——纯后台协程行为，没有手动触发入口（用户没有要求
可配置/可手动触发，保持最小实现）。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未登录 |

## 5. 数据

**不新增/不修改任何表或字段。**

存储统计：`internal/files.Service` 新增

```go
// UserStats 和 Stats() 同一套"遍历内存节点树求和"逻辑,但按 ownerID 过滤到
// 一个用户,供 GET /api/v1/files/stats(docs/slices/44-storage-stats-and-trash-retention.md
// §4)展示"我的存储用量"用。只统计文件(文件夹恒为 0 字节),天然不含回收站
// ——s.nodes 本来就只装存活节点。
func (s *Service) UserStats(ctx context.Context, ownerID uuid.UUID) FileStats
```

回收站保留策略：`internal/files.Service` 新增

```go
// TrashRetentionDuration 是回收站条目的固定保留期限(docs/slices/
// 44-storage-stats-and-trash-retention.md §1:用户明确要求固定 30 天,不做成
// 可配置项)。
const TrashRetentionDuration = 30 * 24 * time.Hour

// PurgeExpiredTrash 物理删除 deleted_at 早于 TrashRetentionDuration 的全部
// trashed_files 行(跨全部用户——和 s3sync.scanOnce 同一种"系统级后台扫描"
// 范围,不是只扫某个用户)。和 EmptyTrash/PurgeDeleted 同一套"直接 DELETE
// trashed_files 行"逻辑,不触碰 zone_contents——物理 zone 回收由独立的 Deep GC
// 环节(切片 17/18)负责。
func (s *Service) PurgeExpiredTrash(ctx context.Context) *Error

// RunTrashRetentionSweep 阻塞运行直到 ctx 被取消,每隔 scanInterval 调一次
// PurgeExpiredTrash,和 s3sync.Service.RunScheduler 同一种"go xxx.Run(ctx,
// interval)"启动方式(cmd/zonevaultd/main.go)。单次扫描失败安静跳过,下一轮
// 再试,不能让后台协程的一次性错误变成整个进程的阻断(同 s3sync.scanOnce)。
func (s *Service) RunTrashRetentionSweep(ctx context.Context, scanInterval time.Duration)
```

`cmd/zonevaultd/main.go` 新增 `go filesService.RunTrashRetentionSweep(context.Background(),
time.Hour)`，紧邻现有的 `go s3SyncService.RunScheduler(...)` 一行。扫描间隔定为 1 小时——
30 天粒度的保留策略不需要分钟级精度，避免像 `s3sync` 那样 60 秒扫一次造成不必要的数据库
查询。

`internal/httpapi/file_handlers.go` 新增 `handleUserStats`，`internal/httpapi/server.go`
注册 `GET /api/v1/files/stats`（字面量路径，在 `{id}` 通配符之前，和 `GET
/api/v1/files/trash`/`GET /api/v1/files/search` 同样的共存道理）。`web-ui/src/api/files.ts`
新增 `getStorageStats(): Promise<{ usedBytes: number }>`。

**验收标准（进入"实现与验收"步骤时对照）：**

- `usedBytes` 只统计当前用户存活文件，不含文件夹（大小恒 0，加不加都一样，但明确排除
  更清楚）、不含回收站、不含其它用户的文件。
- 未登录调用 `GET /api/v1/files/stats` 返回 401。
- 回收站条目 `deleted_at` 距今超过 30 天：下一次后台扫描（最多等 1 小时）后被物理删除，
  `GET /api/v1/files/trash` 再也查不到，`POST .../restore`/`POST .../purge` 对已经被
  自动清理的 id 表现和"本来就不存在"一致（幂等，不报错——沿用 `PurgeDeleted`/
  `EmptyTrash` 已有的幂等惯例）。
- 30 天以内的回收站条目不受影响。
- 后台扫描协程不影响手动"清空回收站"/"彻底删除"/"还原"的现有行为。
- 侧栏在四个共用 `FrontSidebar` 的页面（全部文件/回收站/访问密钥/存储桶）都展示正确的
  "已使用 X"文案，不再显示"即将开放"或恒为 0% 的进度条。

## 6. 实现与验收

**实现**：`internal/files.UserStats`/`TrashRetentionDuration`/`PurgeExpiredTrash`/
`RunTrashRetentionSweep`（纯新增，不修改任何现有函数体）+
`internal/httpapi.handleUserStats`（`GET /api/v1/files/stats`，路由注册在
`GET /api/v1/files` 的 `{id}` 通配符之前）+ `cmd/zonevaultd/main.go` 新增
`go filesService.RunTrashRetentionSweep(context.Background(), time.Hour)`（紧邻
现有的 `s3SyncService.RunScheduler` 一行）+ `web-ui/src/api/files.ts` 新增
`getStorageStats` + `FrontSidebar.tsx` 去掉恒为 0% 的进度条、接入真实用量文案
+ `web-ui/src/styles.css` 移除 `.storage-bar` 相关规则。

**自验证（均实际执行，非声称）：**

- `internal/files` 新增 4 个单测：`UserStats` 只统计当前用户存活文件（排除
  文件夹/回收站/其他用户）、空服务返回全零；`PurgeExpiredTrash` 用两个不同
  固定时钟的 `Service` 实例模拟"31 天前删除"（应清理，含跨用户场景）和
  "刚删除"（应保留），重新 `LoadAll` 之后确认真正物理删除而不只是内存镜像
  被清掉；空回收站上调用是空操作不报错——全部通过。
- `internal/httpapi` 新增 `TestUserStatsQueryParam`：只统计当前用户、排除
  文件夹/回收站/其他用户，未登录 401——通过。
- `go build ./...` 全量编译通过（证明改动没有波及任何包的编译）。
- `npm --prefix web-ui run build`、`npm --prefix web-ui run lint`（无新增
  告警）、`make build` 均通过。
- 黑盒验证：另起一次性 Docker MySQL 8.4 容器 + 独立端口
  （`127.0.0.1:28298`）的 `zonevaultd` 实例（不是用户真实的 `0.0.0.0:28282`
  实例），登录后直接在这个一次性数据库里插入一条模拟"已落地"的文件记录
  （受限于一次性环境没有注册真实/合成 zonefs 设备，走正常上传接口的文件不会
  真正落地——和切片 42/43 遇到的限制一样，这里用直接写库的方式绕过，只是为了
  产出一个非零的真实用量数字用于视觉验证，不影响 `UserStats` 本身的正确性
  判断,那部分由上面的 Go 单测覆盖),用 headless Chrome 通过 CDP 依次打开
  全部文件/回收站/访问密钥/存储桶四个页面,确认侧栏都正确展示"已使用 1.5
  MiB"、不再是"即将开放"或恒为 0% 的进度条；额外验证了一次正常的"删除
  文件夹→回收站"流程在改动后依然返回 204、`GET /api/v1/files/stats` 之后
  仍能正确响应,确认没有破坏 `internal/files.go` 里其它现有功能。验证完成后
  已销毁这个一次性 MySQL 容器、`zonevaultd` 进程和一次性 Chrome 实例。

**全量 `go test -p 1 ./... -timeout 3600s` 门禁未能跑完，如实记录：**

连续 3 次尝试（先是完整 `./...`，失败后收窄到只测这次改动涉及的
`internal/files`/`internal/httpapi`/`cmd/zonevaultd`/`internal/webui` 四个包）都
在中途被系统杀掉，原因是宿主机内存不足——`free -h` 显示当时可用内存不到
500Mi,`ps aux --sort=-%mem` 确认占用大头是用户自己同时开着的 GoLand（正在
索引）、多个 Chrome 标签页和 ChatGPT 桌面客户端,不是这次改动或测试本身
的问题。这次改动对 `internal/files.go`/`internal/httpapi` 现有函数体没有
任何修改（只新增函数、新增路由注册、新增独立的 `main.go` 一行），回归风险
本身较低；且同一份代码基线在这次改动之前（切片 43 验收时）刚完整跑过一次
`go test -p 1 ./... -timeout 3600s` 全部通过。但"改动前的基线通过"不等于
"改动后完整跑过"，这个差距如实记录在这里,不算验收通过的证据,只是解释
为什么没有重复尝试第四次。

**未做/待用户黑盒验收确认：**

- 全量 `go test -p 1 ./... -timeout 3600s` 因宿主机内存压力（用户自己的
  并发应用占用）连续 3 次未能跑完,不是代码问题,但也没有被绕过或证伪——
  建议在内存压力较低时（比如关掉一些占内存的应用后）重新跑一次这个命令
  作为最终确认,或者接受当前这版基于"编译全过+改动涉及的新测试全过+黑盒
  验证全过+改动前基线全过"的证据链。
- 回收站保留策略的 30 天/1 小时扫描节奏本身没有做真实等待验证（不现实,
  也不必要）——正确性由 `PurgeExpiredTrash` 的固定时钟单测覆盖,`main.go`
  里的调度语句和已经在生产验证过的 `s3sync.RunScheduler` 是同一种接线方式。
- 用户尚未从普通用户视角完成黑盒验收，也没有合并到 `main`。
