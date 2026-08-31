# 切片 13：浅 GC

状态：实现完成，待用户黑盒验收
分支：`feature/slice-13-shallow-gc`

## 1. 可行性

**解决的问题。** 切片 10 把字节从上传缓存挪进了真实 zone，但删除侧没有跟上：
`internal/files.Service.Delete` 只删 `files` 表的节点行，从不联动 `zone_contents`/
`zone_content_segments`（[10-zone-write.md §1 决策
1](10-zone-write.md)"GC/空间回收——`zone_contents` 本轮只增不减，`files` 行删除不联动
清理"，当时明确留给后续切片）。结果是文件在 UI 上删干净了，但底层 zone 占用永远不会
释放——对一个容量有限的 Zone 存储系统，这是一个真实存在、会随时间恶化的问题。

**两层 GC 的关系（2026-08-31，用户确认）：**

- **浅 GC**（本切片）：一个 zone 里涉及的全部内容都已经没有任何存活引用时，整 zone
  执行 Reset。不做搬迁，不保证收回所有能收回的空间——只要 zone 里还有一个存活文件，
  这个 zone 就回收不了。
- **深 GC**（留给后续切片，不在本轮设计）：把能收回的空间尽量收回，需要"搬迁存活
  数据、再 Reset 那个 zone"。工程量对标参考项目 `smr-manager` 的 `GCCompact`
  （`operations.go` 400+ 行，历史上有过一次 `gc_redesign` 返工），远超一个切片，
  且要不要做、阈值怎么定，应该等浅 GC 上线后用真实设备的占用数据判断，而不是现在
  凭空设计。

**项目边界。** 复用既有 `/api/v1/admin/*` 分组、管理员看板入口、`zonewrite` 包已有的
全局锁和设备解析逻辑，不引入新技术栈、新管理入口、新系统级运行时依赖，符合 AGENTS.md
§1。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 本轮做多大 | **只做浅 GC**：一个 zone 涉及的全部内容都不再存活时，整 zone 执行 Reset（2026-08-31，用户确认） | 深 GC（压缩搬迁）：见上方"两层 GC 的关系"，明确排除，留给后续切片视真实占用数据决定 |
| 2 | 存活判定 | **按需查询，不维护显式引用计数字段**：一份内容是否存活 = `files` 表里是否还存在 `status=committed` 且 `content_id` 指向它的行；一个 zone 是否可回收 = 它涉及的所有内容是否都不再存活 | 维护引用计数字段：需要在写入（切片 10 的去重命中路径）和删除两条路径上都小心做增减，容易因遗漏而漂移；删除/GC 都不是高频路径，按需查询没有性能问题 |
| 3 | 触发方式 | **管理员在看板上点按钮手动触发，不做自动后台巡检**，不新增独立常驻 goroutine/定时器；点击后同步执行完（扫描 + 回收），直接返回结果（回收了几个 zone、释放多少空间）（2026-08-31，用户确认） | 自动定时/事件触发：Zone Reset 是真实抹除设备数据的操作，交给管理员主动触发更符合"真实设备变更需要明确批准"的谨慎态度；异步 + 轮询进度：浅 GC 只处理已经全死的 zone，单次操作量可控，同步返回和已有的"解锁"/"重置密码"等管理员按钮模式一致，不需要新的轮询机制 |
| 4 | 并发安全 | 复用切片 10 决策 7 的同一把全局锁（同一个 `zonewrite.Service` 实例），保证任意时刻只有一个真实 zone 操作（写入或 Reset）在跑 | 单独一把 GC 锁：Zone 写入和 Zone Reset 都是真实设备操作，两把锁并存没有实际收益，只增加"两个操作撞车"的风险面 |
| 5 | 物理 Reset 方式 | zonefs 对 `seq/N` 文件 `truncate` 到 0 即可触发内核层面的 Zone Reset，用标准 `os.Truncate`，不引入新工具/新系统调用绑定 | 通过 `os/exec` 调用外部工具（如 `blkzone reset`）：zonefs 语义下 truncate 就是标准做法，额外引入进程调用只会增加依赖面，对齐切片 10"不新增系统级运行时依赖"的边界 |
| 6 | UI 落点 | 放在切片 11 的管理员看板，新增一张卡片/按钮，不新开页面（2026-08-31，用户确认） | 新开一个独立的存储维护页面：目前只有这一个手动操作，看板已经是管理员看统计数据的地方，不值得为一个按钮新开页面 |

**本切片不做**（明确排除，留给深 GC 或真有需求时的后续切片）：

- 深 GC / 跨 zone 压缩搬迁存活数据。
- 引用计数字段的持久化维护（决策 2）。
- 自动/定时触发、触发阈值或频率的可配置项（决策 3）。
- 异步执行 + 进度轮询（决策 3，本轮同步返回结果）。

**结论：做。**

## 2. 原型

在 `designs/zonevault/pages/admin-dashboard.html`（切片 11 已确认的看板）新增一张
"浅 GC · 手动回收空间"卡片，放在既有"上传队列"卡片正下方，同样是独立一行、
`.panel-card` 容器，不并入 KPI 网格四列。视觉上直接复用队列卡片已确认的结构
（`.queue-icon`/`.queue-body`/`.queue-title`/`.queue-hint`），不新起一套风格：

- **图标**：方框 + 对勾（象征"Zone 已核验回收"），装在同款 `accent-soft` 圆角图标框里。
- **按钮**：`.btn.btn-secondary`，图标复用看板顶栏「刷新」按钮的同一个圆形箭头 SVG。
- **回收结果条**：紧贴卡片主行下方，按状态显示或隐藏。

**五个状态（已用无头 Chrome 逐场景截图核对，2026-08-31 用户确认）：**

| 场景 | 按钮 | 结果条 |
| :-- | :--- | :--- |
| 正常态（未触发/结果已清空） | 「手动回收空间」，可点击 | 不显示 |
| 进行中态 | 禁用 + 转圈 + "回收中…"，和顶栏刷新按钮的既有交互一致 | 不显示 |
| 完成态·有回收 | 恢复可点击，允许再次触发 | `.alert.success`："回收了 **N** 个 Zone，释放 **X** 空间" |
| 完成态·空态（本次无可回收 zone） | 恢复可点击 | 一行灰色提示文字（不用 `.alert`，明确这不是错误）："本次没有可回收空间——大部分 Zone 里仍有存活文件，不是错误" |
| 错误态（请求失败） | 恢复可点击，允许重试 | `.alert.danger`："回收失败，请检查网络后重试"，文案口吻对齐看板已有的加载失败提示 |

用户回复「可以了」，无修改意见。卡片位置、视觉语言、五个状态的文案和交互按本节设计
确定，进入下一步（字段与状态）。

## 3. 字段与状态

**不新增任何表或字段**——浅 GC 只是在 `files`/`zone_contents`/`zone_content_segments`/
`devices`（[SCHEMA.md §3.4/3.6/3.7/3.8](../SCHEMA.md)）这几张已有表上跑一段清理逻辑，
不需要新的持久化状态。

### 3.1 前端状态机（GC 卡片，对齐 §2 已确认的五个场景）

| 状态 | 触发 | 卡片表现 |
| :-- | :--- | :--- |
| `idle` | 初始加载 / 切换到看板 / 结果已清空 | 「手动回收空间」按钮可点击，不显示结果条 |
| `running` | 点击按钮 | 按钮禁用 + 转圈 + "回收中…"，不显示结果条 |
| `success` | 请求成功且 `zonesReclaimed > 0` | 按钮恢复可点击；结果条 `.alert.success` 显示 `zonesReclaimed`/`bytesReclaimed` |
| `empty` | 请求成功且 `zonesReclaimed = 0` | 按钮恢复可点击；结果条为灰色提示文字（不是 `.alert`，不是错误） |
| `error` | 请求失败 | 按钮恢复可点击；结果条 `.alert.danger` |

结果只存在于当前页面会话内存中，不跨刷新持久化——刷新页面回到 `idle`，符合 §1 决策 3
"同步返回结果，不做异步轮询/历史记录"的范围。

### 3.2 服务端回收算法（两步，2026-08-31 用户确认）

**第一步·账本清理。** 扫描 `zone_contents`（`status='committed'`）里已经没有任何
`files`（`status='committed'`）行的 `content_id` 指向它的行，判定为"死内容"，**无条件
删除**该行和它全部的 `zone_content_segments`——不论这些段落分布在哪个 zone、那个 zone
本轮是否会被物理 Reset。死内容不会再被读取，账本可以立即清；这一步是纯 DB 操作，不碰
真实设备。

**第二步·物理回收。** 第一步完成后，对第一步触及过的每一个 `(device_id, zone)`，检查
是否已经**一行 `zone_content_segments` 都不剩**——不剩才对整个 zone 执行 Reset（`seq/N`
`truncate` 到 0，[§1 决策 5](#1-可行性)）；还剩（zone 里还有别的活内容），本轮不碰这个
zone。

两步不能合并的原因：一份内容可能跨多个 zone（大文件，[10-zone-write.md §1 决策
3](10-zone-write.md)）。若只按"这个 zone 是否全死"判断要不要删账本，会出现"内容 A
在 zone 5 的段所在 zone 被回收（物理清零），但它在 zone 6 的段账本还留着"——未来一次
完全相同内容的上传会误命中去重，链接到一份已经被物理清零的坏内容。分两步、账本清理
无条件先行，杜绝这个问题。**代价**：账本已删、物理字节还没抹掉的死内容残留字节会作为
不可寻址的垃圾留在还没彻底清空的 zone 里，等那个 zone 以后所有内容都死了才会被回收——
这就是 §1"浅 GC 有一定卡住概率"的具体机制。

### 3.3 结果字段定义

- `zonesReclaimed`：第二步实际执行了 Reset 的 zone 数量。
- `bytesReclaimed = zonesReclaimed × devices.zone_size_bytes`——回收拿回的是整个 zone
  的容量，不是"死内容原来占的字节数"（两者通常不同：zone 之前有没有写满不影响回收后
  能拿回多少）。

### 3.4 目标设备解析

复用切片 10 已有的"唯一 `status='ok'` 已登记设备"解析逻辑（[10-zone-write.md §1 决策
2](10-zone-write.md)），零个或多个已登记设备都视为配置错误，和 §1 决策 4（复用同一把
全局锁）保持一致的谨慎态度——浅 GC 和 zone 写入面对"哪块盘"这个问题用同一套判定，不
另开一套。

## 4. 接口

### `POST /api/v1/admin/gc/run`

鉴权：复用 §5 分组的 `requireAdmin`（普通管理员即可，不要求超级管理员）——理由见下方
决策表。请求：无请求体。

成功响应 `200`：

```json
{ "zonesReclaimed": 3, "bytesReclaimed": 805306368 }
```

`zonesReclaimed = 0` 就是"无可回收"（空态），不是单独的响应形状，前端按数值区分完成态
·有回收 / 空态（§3.1）。`bytesReclaimed` 是原始字节数（`zonesReclaimed ×
devices.zone_size_bytes`，§3.3），格式化交给前端，和看板其它字节字段
（`storage.logicalBytes` 等，[HTTP_API.md §8.1](../HTTP_API.md)）的既有做法一致。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未登录/会话失效（§5 通用） |
| 403 | `FORBIDDEN` | 已登录但不是管理员（§5 通用） |
| 409 | `NO_WRITABLE_DEVICE` | 零个或多个 `status=ok` 已登记设备（§3.4 判定），不区分具体是哪种 |
| 500 | `GC_FAILED` | 账本清理（第一步）之后、物理 Reset 某个 zone（第二步）时失败（真实设备 I/O 错误等），`error.message` 截断到 2000 字节的错误原文，对齐 §6.7 格式化接口 `FORMAT_FAILED` 的先例 |
| 500 | `INTERNAL_ERROR` | 数据库查询/删除失败等服务端内部错误 |

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 鉴权级别 | **普通管理员（`requireAdmin`）即可，不要求超级管理员**（2026-08-31，用户确认） | 对齐格式化的超级管理员门槛：浅 GC 按设计只处理"已确认没有任何存活引用"的内容，不可能销毁用户还需要的数据，风险层级更接近"解锁"/"重置密码"这类常规管理操作，不是"格式化"那种可摧毁在用数据的操作 |
| 2 | 部分失败的语义 | **不做整体事务回滚**：账本清理对死内容的删除永远安全、独立于后续物理回收是否成功；处理到某个 zone 物理 Reset 失败时，前面已经成功 Reset 的 zone 结果保留，只是这次响应整体报 `GC_FAILED`，不在响应里单独下发"已经收回 N 个"的中间数字（2026-08-31，用户确认） | 事务补偿/回滚已删除的账本：没有必要——已删除的死内容账本本身是正确的，回滚反而会让本已判定死亡的内容"复活"；响应里额外携带部分成功数字：徒增响应形状的复杂度，管理员再点一次即可，失败的 zone 不会被重复计入（下次扫描会发现已回收的 zone 没有残留记录） |

**补充说明（2026-08-31，通过 fork 查证确认）**：决策 2 的语义能够正确工作，依赖
`internal/zonewrite/alloc.go` 现有分配算法的一个既有性质——它**不维护持久化游标**，
每次分配都现场扫描 `seq/` 目录、用 `os.Stat` 读每个 zone 文件的当前真实大小判断是否
可写。已成功 Reset 的 zone 文件大小变回 0，下次分配会被判定为可用空间并优先复用（按
编号升序扫描）；Reset 失败的 zone 文件大小未变，照常被跳过。这意味着"部分失败、下次
继续"这个语义不需要写入路径为兼容 GC 做任何改动，是分配算法现有行为的自然结果，不是
本切片需要新增的逻辑。

## 5. 数据

**零 schema 改动**，复用 [SCHEMA.md §3.4/3.6/3.7/3.8](../SCHEMA.md) 已确认的
`devices`/`files`/`zone_contents`/`zone_content_segments` 四张表现有列，不新增列、不
新增表、不写 migration 文件。

**第一步·账本清理**（不用显式 SQL 事务，逐个死内容独立删除——每一行删除本身就是幂等
的，中途失败只是这一轮少清理几行，下次 GC 会重新发现，不会有数据损坏，和这个包里其它
方法一贯不用事务、靠全局锁串行化的风格一致；只扫当前活跃设备的行，`device_id` 指向
已经不是活跃设备的历史行本轮不碰，见 §3.4）：

```sql
SELECT id FROM zone_contents
WHERE status = 'committed' AND device_id = ?
  AND NOT EXISTS (
    SELECT 1 FROM files WHERE files.content_id = zone_contents.id AND files.status = 'committed'
  )
```

对查到的每个死内容 `id`：先 `SELECT zone FROM zone_content_segments WHERE content_id = ?`
记下它touch过的 zone 编号（累加进一个 Go `map[uint64]struct{}` 集合），再
`DELETE FROM zone_content_segments WHERE content_id = ?` 和
`DELETE FROM zone_contents WHERE id = ?`。

**第二步·物理回收**（逐 zone 顺序执行，按编号升序；失败即停止，见 §4 决策 2）：对第一
步集合里的每个 zone 编号 `Z`：

```sql
SELECT COUNT(*) FROM zone_content_segments s
JOIN zone_contents c ON c.id = s.content_id
WHERE s.zone = ? AND c.device_id = ?
```

（按 `device_id` 限定，避免理论上的跨设备 zone 编号巧合导致误判。）计数为 0 才对
`<mountPoint>/seq/<Z>` 执行 `os.Truncate(path, 0)`（§1 决策 5），成功则
`zonesReclaimed++`；计数不为 0，这个 zone 本轮跳过。全部处理完后
`bytesReclaimed = zonesReclaimed × device.ZoneSizeBytes`。

**代码落点**：新增 `internal/zonewrite/gc.go`，给已有的 `zonewrite.Service`
（`internal/zonewrite/zonewrite.go`）加一个方法 `RunShallowGC(ctx context.Context)
(zonesReclaimed int, bytesReclaimed uint64, err error)`，内部复用现有的 `s.mu`
全局锁（决策 4）、`cfg.findSingleActiveDevice`（§3.4）和已有的 `ZoneContentsTable`/
`ZoneContentSegmentsTable`/`FilesTable` 字段，找不到挂载点时返回代表
`NO_WRITABLE_DEVICE` 的哨兵错误。零个新的依赖注入——`internal/httpapi.Server` 已经持有
`ZoneWrite *zonewrite.Service`（`cmd/zonevaultd/main.go` 现有装配），`main.go`/
`NewMux` 签名都不用改。

`internal/httpapi/admin_handlers.go` 新增 `handleRunGC`，调用
`s.ZoneWrite.RunShallowGC(ctx)` 并按 §4 的错误表映射状态码；`internal/httpapi/server.go`
的路由表新增 `POST /api/v1/admin/gc/run`。

前端 `web-ui/src/api.ts` 新增 `runShallowGC()`，返回 `{ zonesReclaimed, bytesReclaimed
}`；`web-ui/src/AdminDashboardPage.tsx` 按 §2/§3.1 已确认的原型加卡片和五态状态机。

## 6. 验收标准（实现阶段的验收标准草案，实现完成后如有偏差以实际提交为准）

1. 一个 zone 里涉及的全部内容都已经没有存活 `files` 引用时，`RunShallowGC` 对整个
   zone 执行 Reset（物理 truncate 到 0），`zonesReclaimed`/`bytesReclaimed` 如实反映。
2. 一个 zone 里只要还有一份存活内容，这个 zone 本轮不被 Reset；但死内容的账本
   （`zone_contents`/`zone_content_segments`）无条件删除，不受这个 zone 是否被回收
   影响。
3. 一份内容跨多个 zone 时，死后账本整份删除；只有真正没有剩余分段的 zone 才被物理
   回收，不会出现"部分 zone 被清零、部分账本残留指向已清零字节"的坏状态。
4. 零个或多个 `status=ok` 已登记设备时，`POST /api/v1/admin/gc/run` 返回
   `409 NO_WRITABLE_DEVICE`。
5. 处理到某个 zone 物理 Reset 失败时，之前已经成功 Reset 的 zone 结果保留，不整体
   回滚；接口返回 `500 GC_FAILED`。
6. `POST /api/v1/admin/gc/run` 普通管理员权限即可，非管理员 `403`，未登录 `401`。
7. 黑盒：管理员看板"浅 GC"卡片五个状态（正常/进行中/有回收/无可回收/失败）的按钮
   交互、文案、视觉和 §2 已确认的原型一致；点击后能看到真实回收结果。
8. `npm --prefix web-ui run build` 通过；真实构建产物截图确认卡片五态渲染与本文档
   §2 描述一致。

**自验证记录（2026-08-31）：**

1–6 由 Go 测试覆盖：`internal/zonewrite/gc_test.go` 新增 7 个用例
（`TestRunShallowGCReclaimsFullyDeadZone`、`TestRunShallowGCSkipsZoneWithLiveContent`、
`TestRunShallowGCNoOpWhenNothingDead`、
`TestRunShallowGCDeletesLedgerAcrossZonesEvenWhenOneZoneStaysLive`——直接验证 §3.2
两步分离的核心正确性、`TestRunShallowGCErrNoWritableDeviceWhenZeroActiveDevices`、
`TestRunShallowGCErrNoWritableDeviceWhenMultipleActiveDevices`、
`TestRunShallowGCPartialFailureKeepsPriorReclaims`——验证 §4 决策 2 的部分失败语义），
测试直接构造合成 `zone_contents`/`zone_content_segments` 行（不走真实分配器），精确
控制"哪份内容落在哪个 zone"，覆盖真实分配器用小文件永远凑不出来的跨 zone 场景。
`internal/httpapi/admin_handlers_test.go` 新增 3 个用例
（`TestHandleRunGCRequiresAdmin`、`TestHandleRunGCReclaimsAfterFileDeleted`——真实走
`POST /api/v1/files/upload → drainQueue → DELETE /api/v1/files/{id} → POST
/api/v1/admin/gc/run` 完整链路，含"回收过的内容不重复计入"回归、
`TestHandleRunGCNoWritableDevice`）。全部针对 `config.json` 配置的真实 MySQL、
`zvtest_` 前缀隔离表运行通过，物理 Reset 只作用于测试用的合成 `t.TempDir()` zonefs
挂载点（`newRegisterableDevice`），全程未接触真实 `/dev/sda` 或任何真实块设备。
`go vet ./...`、`env GOCACHE=/tmp/zonevault-go-build-cache go test ./...` 全量无回归
（11 个包全部通过）。

7、8 用真实构建产物验证：`npm --prefix web-ui run build` 产出真实
`internal/webui/dist`（已提交）；用一个临时的、不进入提交的 Go 程序（`cmd/uiverify13`，
已删除）起一个只服务真实构建产物的 HTTP 服务，`/api/v1/*` 全部是硬编码假响应（不连
MySQL、不碰任何真实/合成设备——这一步只验证前端渲染，后端行为已经被上面的 Go 测试
覆盖过），配合 `POST /api/v1/admin/gc/run` 故意 700ms 延迟制造可截图的"进行中"窗口；
用 Playwright(Chromium) 无头浏览器依次点击按钮走完全部五态，逐场景截图核对，和
`designs/zonevault/pages/admin-dashboard.html` 已确认的原型完全吻合（字节格式化用的
是真实 `formatBytes` 函数，"768 MiB" 无小数点是该函数既有的"去掉多余 .0"行为，不是
偏差）。验证完成后已删除临时程序 `cmd/uiverify13`、`build/uiverify13`、截图和一次性
`npm install playwright` 的临时目录。

**未覆盖**：黑盒验收标准 7、8 本身仍然是用户视角的最终确认——AI 的 UI 截图验证用的
是完全假响应的模拟后端，不是用户自己在真实浏览器里对着真实设备操作；真实 HM-SMR/ZBD
设备、`zonefs`、生产配置和 `config.json` 配置的正式数据库全程未被写入或执行任何
Reset/Truncate——AGENTS.md §6 明确禁止 AI 对真实设备执行这类操作，本切片"点一次按钮
真的从一个满 Zone 里收回 256 MiB 空间"这件事，必须由你在真实设备上亲自验证。
