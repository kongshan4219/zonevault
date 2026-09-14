# 切片 32：Zone 无效数据可见性

状态：验收通过，已合并 `main`（`6ff9f56`）；真实环境黑盒验收已由用户补确认（见 §6.4）。
分支：`feature/slice-32-zone-invalid-data-visibility`

## 当前状态

- 可行性与方案：已确认。用户于 2026-09-07 通过 AskUserQuestion 回复"做，用推荐方案"
  （并入 Zone 用量卡片、精确字节数、不设阈值）。
- 原型交互：已确认，分两轮。第一轮用户回复"确认，进入下一步"后，用户追加需求
  "还要增加一个存在无效数据的 zone 数量"；补充后第二轮用户再次回复"确认，进入
  下一步"。
- 字段、接口与数据：已确认，用户明确回复"确认"。用户随后先明确要求
  "你不要实现，你只写文档，执行我交给另外的 codex"（本文档 §1-5 在这一步产出），
  又改口"你直接实现吧"，本会话按本文档已确认的设计直接完成了实现。
- 实现：已完成，自验证通过（见 §6）。用户于 2026-09-14 补确认当时已完成真实环境
  黑盒验收，验收通过；已合并 `main`（见 §6.4）。

## 1. 可行性

### 用户问题

用户原话："当前后台看不到前台已经彻底删除，但是对应 zone 空间还没有回收的无效
数据大小。需要后台增加这个信息。"

**现状。** 现有"Zone 用量"卡片（[14-zone-usage](14-zone-usage.md)）的
`reclaimableBytes` 只在一个 zone 里涉及的**全部**内容都已经没有存活引用时才计入
（整 zone 粒度），按"回收 zone 数 × zone 大小"估算。一个 zone 只要还剩一份存活
文件，这个 zone 就完全不出现在这个数字里——但这个 zone 里可能已经积攒了大量真正
的死内容字节（前台已彻底删除、没有任何存活 `files` 引用），后台目前任何地方都
看不到这批字节的总量。深 GC（[17-deep-gc](17-deep-gc.md)/
[18-orphan-zone-reclaim](18-orphan-zone-reclaim.md)）的"候选查询"会间接处理到
这些字节，但需要管理员先手动填存活率阈值、点查询才会出现，且给出的是"候选 zone
数 × zone 大小"的动作导向预估值，不直接回答"现在到底有多少无效数据"这个问题。

**"彻底删除"的判定。** 复用现有 `internal/files.Service.ContentIDsInUse()`——
该方法明确把回收站（`trashed_files`，
[23-recycle-bin](23-recycle-bin.md)）
中的文件也算作"in use"（见 `internal/files/files_test.go`
`TestContentIDsInUseIncludesTrashedFiles`）。本切片的"无效数据"复用同一个判定，
严格等于"连回收站都没有、真正没有任何存活引用"的内容，不会把用户还能从回收站
恢复的文件误计入"无效数据"。

### 项目边界

只读现有三张表（`zone_contents`/`zone_content_segments`/`files`），扩展现有
`GET /api/v1/admin/zones/usage` 接口和现有"Zone 用量"卡片，不引入新技术栈、新
管理入口、新依赖，符合 CLAUDE.md §1。

### 方案对比与决策（2026-09-07，用户通过 AskUserQuestion 确认）

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 展示位置 | 并入现有"Zone 用量"卡片，复用同一个 `GET /api/v1/admin/zones/usage` 接口，页面一加载就能看到，不需要管理员先做任何操作 | 新开独立卡片：这本来就是同一件事（zone 用量）的另一个维度，和现有"可回收"行分开展示反而要来回对照，参考 [14-zone-usage §2](14-zone-usage.md) 当初把浅 GC 和 Zone 用量合并的同一条理由 |
| 2 | 计算口径 | 字节精确计算：对每个 zone，`zone_content_segments.length` 求和，条件是所属 `zone_contents.status='committed'` 且没有任何存活 `files` 引用——不管这个 zone 整体是否已写满、是否还混着其它存活内容，不设阈值 | 复用深 GC `estimatedBytes`（候选 zone 数 × zone 大小）顶替：要求管理员先设阈值、点查询才可见，且是 zone 粒度预估值，不满足"看不到"的诉求——这正是要补的缺口 |
| 3 | 是否额外展示"存在无效数据的 zone 数" | 是（2026-09-07 第二轮确认，用户明确要求补充）：新增 `invalidZones`（至少有一段死内容的 zone 数），和 `invalidBytes` 并列展示，格式对齐现有"可回收 N 个（约 X）"的"数量+字节"组合 | 只展示字节总量：用户明确要求同时看到涉及的 zone 数量 |

**`invalidZones`/`invalidBytes` 与既有 `reclaimableZones`/`reclaimableBytes` 的
关系。** `reclaimableZones` 是 `invalidZones` 的子集——一个整 zone 都死透的
zone，必然"至少有一段死内容"，所以也会被 `invalidZones`/`invalidBytes` 计入；
`invalidZones`/`invalidBytes` 额外覆盖的，是"zone 里还混着存活内容、浅 GC 收不
走，但已经有部分死内容"的情况，这正是当前后台完全看不到的部分。**`invalidBytes`
不代表"现在点一下就能拿回这么多物理空间"**——只有 `reclaimableZones` 对应的整
zone 部分可以立刻通过"手动回收空间"拿回；混在存活 zone 里的死字节要等深度回收
把存活内容搬走后才能真正回收物理空间。前端展示需要避免让管理员误解成两个数字
可以直接相加，或者都能立刻回收（§2 已经用配色和 hint 文案处理这一点）。

**结论：做。**

## 2. 原型

### 原型入口

在既有原型文件
[`designs/zonevault/pages/admin/dashboard.html`](../../designs/zonevault/pages/admin/dashboard.html)
上直接修改（不新建页面），复用已确认的"Zone 用量 · 手动回收空间"合并卡片
（[14-zone-usage §2](14-zone-usage.md)/[13-shallow-gc §2](13-shallow-gc.md)）。

### 已确认的改动

- 子卡片区（`.zone-usage-device-card`）在既有"可回收"行（`.zone-usage-reclaim`）
  下方新增一行"无效数据（待回收）"，格式对齐"可回收"行的"数量+字节"组合：
  `无效数据（待回收）<N> 个 zone · 约 <X>`。
- 新增 CSS 类 `.zone-usage-invalid`（`background: var(--warning-soft); color:
  var(--warning);`）/`.zone-usage-invalid.is-muted`（同
  `.zone-usage-reclaim.is-muted` 的灰底样式）——刻意用 warning 色区别于"可回收"
  行的 accent 色，避免管理员误以为这行数字也能立刻点一下就整段拿回（见 §1"关系"
  说明）。
- 卡片顶部 hint 文案（`zoneUsageHint`，`content` 态）从"该设备的 zone 写入进度
  与可回收情况一览"扩展为"该设备的 zone 写入进度、可回收与无效数据情况一览
  （无效数据已包含可整 zone 回收的部分）"，把"两个数字有重叠"这层关系放在这里
  说明一次，行内标签本身保持和"可回收"同等简洁度，不重复解释。
- `invalidZones === 0` 时该行显示灰底 muted 文案"当前没有待回收的无效数据"，和
  "可回收"行的空态处理方式一致。
- **不新增独立的加载/错误/空态**：这行数据和"可回收"来自同一次
  `GET /api/v1/admin/zones/usage` 请求、同一个 `zoneUsageState` 状态机
  （[14-zone-usage §3.1](14-zone-usage.md)），复用现有的加载中骨架屏/扫描失败
  重试/无可写设备空态，不新增状态分支。

### 新增/调整的场景切换条条目

- `zone-no-reclaim`：标签由"Zone 用量·无可回收"改为"Zone 用量·无可回收但有
  无效数据"，示例数据 `DEVICE_NO_RECLAIM` 从 `reclaimZones:0,
  reclaimBytes:"0 字节"` 补充 `invalidZones:"9", invalidBytes:"6.8 GiB"`——这个
  场景是本切片价值的直接展示：可回收=0 时后台原来完全没有信号，现在能看到"9 个
  zone、约 6.8 GiB"待回收无效数据。
- 新增 `zone-no-invalid`：标签"Zone 用量·全新系统（无无效数据）"，新增示例
  设备 `DEVICE_CLEAN`（`idle:52156, reclaimZones:0, invalidZones:0`），两行都是
  muted 态，覆盖真正干净系统的空态。
- `content`（默认）/`gc-success` 等既有场景对应的 `DEVICE_SAMPLE`/
  `DEVICE_AFTER_RECLAIM` 补充 `invalidZones`/`invalidBytes` 字段（分别为
  `163 个 · 约 45.6 GiB` 和 `160 个 · 约 44.9 GiB`，后者是浅 GC 回收 3 个 zone
  后的联动刷新结果，`invalidZones`/`invalidBytes` 同步减去这 3 个 zone 已清空
  账本的部分，约 768 MiB，对应浅 GC 结果 `bytesReclaimed`）。

原型改动已用无头 Chrome 逐场景截图自查（`content`/`zone-no-reclaim`/
`zone-no-invalid` 三态），渲染符合预期，无需二次修正。用户 2026-09-07 两轮
确认："确认，进入下一步"（第一轮，新增行本身）、"确认，进入下一步"（第二轮，
追加 `invalidZones` 后的最终形态）。

## 3. 字段与状态

不新增任何表或字段，也不新增前端状态机——`invalidZones`/`invalidBytes` 是
`zoneUsage`（`ZoneUsageState`，[14-zone-usage §3.1](14-zone-usage.md)）已有
`content` 态负载里追加的两个只读字段，和 `reclaimableZones`/`reclaimableBytes`
走同一条状态机、同一次请求、同一个 `loading`/`content`/`empty`/`error` 四态。

### 3.1 计算口径

对唯一可写设备（复用 `findSingleActiveDevice`，
[10-zone-write.md §1 决策 2](10-zone-write.md)）：

- `reclaimableZones`（不变）：现有口径，一个 zone 涉及的全部内容都已经没有存活
  `files` 引用（含回收站，§1 已说明），整 zone 计入。
- `invalidZones`（新增）：至少有一段 `zone_content_segments` 属于死内容
  （`zone_contents.status='committed'` 且对应 `content_id` 没有任何存活
  `files` 引用）的 zone 数——不要求整 zone 都死，`reclaimableZones` 是这个
  集合的子集。
- `invalidBytes`（新增）：所有死内容段的 `length` 总和，跨全部 zone，不区分该
  zone 是否整体已死。

### 3.2 与现有实现的关系（供实现参考，非契约的一部分）

现有私有函数 `reclaimableZoneCount`（`internal/zonewrite/usage.go`）已经执行了
这个计算需要的同一次查询（`zone_content_segments` JOIN `zone_contents`，按
`device_id`/`status='committed'` 过滤，取 `zone`/`content_id`），并已经用
`cfg.files.ContentIDsInUse()` 判定每一行是否存活。`invalidZones`/`invalidBytes`
只需要在这次查询里多选一列 `s.length`，遍历时按"存活/不存活"分桶累加，**不
需要新增数据库往返**。建议把 `reclaimableZoneCount` 扩展为一次返回三个值
（函数签名和命名由实现阶段决定，只要求语义正确、不重复查询）。

## 4. 接口

零新增端点。复用现有 `GET /api/v1/admin/zones/usage`
（[HTTP_API.md §10.1](../HTTP_API.md)，[14-zone-usage §4](14-zone-usage.md)），
鉴权（`requireAdmin`）、无请求体/参数、`available:false` 空态语义均不变。

`available:true` 成功响应新增两个字段（和其它字段一样，`available:true` 时
恒定下发，不是 `omitempty`）：

```json
{
  "available": true,
  "devicePath": "/dev/sda",
  "totalZones": 52156,
  "idleZones": 12000,
  "partialZones": 1,
  "fullZones": 40155,
  "reclaimableZones": 128,
  "reclaimableBytes": 34359738368,
  "invalidZones": 163,
  "invalidBytes": 48978542592
}
```

`available:false` 响应形状不变（`{ "available": false }`），新字段不下发。
错误表（500 `INTERNAL_ERROR`）不变。

`docs/HTTP_API.md` §10.1 需要在验收通过后补上这两个字段的说明，并加一句
"`invalidZones`/`invalidBytes` 覆盖范围包含 `reclaimableZones`/
`reclaimableBytes` 对应的整 zone 部分，两者不是可相加的独立数字"，按
CLAUDE.md §3 的约定留到验收通过时统一回写。

## 5. 数据

### 5.1 Schema

无变更。零 schema 改动，只读现有 `zone_contents`/`zone_content_segments`/
`files`（[SCHEMA.md §3.6/3.7/3.8](../SCHEMA.md)）已有列，不新增表、不新增列、
不写 migration 文件。

### 5.2 代码落点

- `internal/zonewrite/usage.go`：`ZoneUsageResult` 新增 `InvalidZones int`、
  `InvalidBytes uint64`；扩展现有 `reclaimableZoneCount`（§3.2），`ZoneUsage()`
  填充新字段。
- `internal/httpapi/admin_handlers.go`：`zoneUsageResponse` 新增
  `InvalidZones int \`json:"invalidZones"\``、
  `InvalidBytes uint64 \`json:"invalidBytes"\``，`handleZoneUsage` 透传。
- `web-ui/src/api/admin.ts`：`ZoneUsage` 判别类型的 `available:true` 分支新增
  `invalidZones: number`、`invalidBytes: number`。
- `web-ui/src/pages/admin/AdminDashboardPage.tsx`：在现有 `zone-usage-reclaim`
  渲染块（约 413-419 行）后追加对应渲染，复用 `formatBytes`，`invalidZones > 0`
  才渲染实数，否则 muted 文案，文案与 §2 原型一致。
- `web-ui/src/styles.css`：新增 `.zone-usage-invalid`/
  `.zone-usage-invalid.is-muted`，取值直接照抄原型
  `designs/zonevault/pages/admin/dashboard.html` 里已经加好的同名 CSS 规则。

### 5.3 测试范围

- `internal/zonewrite/usage_test.go`：新增用例覆盖 `invalidZones`/
  `invalidBytes`——纯字节精确统计（不要求整 zone 死）、`reclaimableZones` 是
  `invalidZones` 子集的边界（一个 zone 部分死部分活时只计入
  `invalidZones`/`invalidBytes`，不计入 `reclaimableZones`）、回收站文件对应
  内容不算无效数据（复用 `internal/files.ContentIDsInUse` 已有的"trashed 仍算
  in use"语义，构造一个仅存在于回收站的文件，断言其内容不计入
  `invalidBytes`）、零死内容时两个新字段均为 0。
- `internal/httpapi/admin_handlers_test.go`：现有
  `TestHandleZoneUsageReflectsRealZoneState` 一类端到端用例补充断言新字段；
  新增一个"zone 里既有存活内容又有死内容"的用例，断言该 zone 不计入
  `reclaimableZones` 但计入 `invalidZones`。
- 按 CLAUDE.md §7，Go 代码改动先跑 `internal/zonewrite`/`internal/httpapi`
  相关包测试，再执行 `make test`（`-p 1`，GOCACHE/GOTMPDIR 落在
  `/srv/cache`）。
- React 改动跑 `npm --prefix web-ui run build`，再构建 Go 二进制到 `build/`。

## 6. 实现与验收

用户明确要求"你不要实现，你只写文档，执行我交给另外的 codex"后，又改口"你直接
实现吧"；本会话在 §1-5 已确认设计的基础上直接完成实现，未改动设计本身。

### 6.1 实际代码落点

- `internal/zonewrite/usage.go`：`ZoneUsageResult` 新增 `InvalidZones int`、
  `InvalidBytes uint64`。原私有函数 `reclaimableZoneCount` 按 §3.2 的建议扩展并
  改名为 `zoneReclaimStats`（一次查询同时返回 `reclaimableZones, invalidZones
  int, invalidBytes uint64`），`SELECT` 语句多选一列 `s.length`；`ZoneUsage()`
  唯一调用点相应更新，没有新增数据库往返。
- `internal/httpapi/admin_handlers.go`：`zoneUsageResponse` 新增
  `InvalidZones int \`json:"invalidZones"\``、
  `InvalidBytes uint64 \`json:"invalidBytes"\``，`handleZoneUsage` 透传。
- `web-ui/src/api/admin.ts`：`ZoneUsage` 判别类型的 `available:true` 分支新增
  `invalidZones: number`、`invalidBytes: number`。
- `web-ui/src/pages/admin/AdminDashboardPage.tsx`：`zone-usage-reclaim` 渲染块
  后追加 `invalidZones > 0` 时渲染 `.zone-usage-invalid`（实数），否则渲染
  `.zone-usage-invalid.is-muted`（"当前没有待回收的无效数据"）；卡片 hint 文案
  按 §2 原型扩展为"…无效数据情况一览（无效数据已包含可整 zone 回收的部分）"。
- `web-ui/src/styles.css`：新增 `.zone-usage-invalid`/
  `.zone-usage-invalid.is-muted`，取值与原型
  `designs/zonevault/pages/admin/dashboard.html` 一致（`--warning-soft`/
  `--warning` 两个已有 token）。
- `docs/HTTP_API.md` §10.1：已回写 `invalidZones`/`invalidBytes` 字段说明和
  与 `reclaimableZones`/`reclaimableBytes` 的子集关系。

### 6.2 自验证记录（2026-09-07）

**Go 测试。** `internal/zonewrite/usage_test.go` 新增/扩展用例：

- `TestZoneUsageClassifiesWriteProgress` 扩展断言零账本时 `InvalidZones`/
  `InvalidBytes` 均为 0。
- `TestZoneUsageReclaimsableForFullyDeadZone` 扩展断言整 zone 都死透时
  `InvalidZones=1`、`InvalidBytes=4096`（段的真实字节数，不是整 zone 容量）——
  验证 `ReclaimableZones` 是 `InvalidZones` 子集这一关系。
- 新增 `TestZoneUsageInvalidDataForPartiallyDeadZone`：zone 里一半死一半活，
  断言 `ReclaimableZones=0`（浅 GC 收不走）但 `InvalidZones=1`、
  `InvalidBytes=4096`——这正是本切片要补的缺口。
- 新增 `TestZoneUsageInvalidDataExcludesTrashedFiles`：文件只 `Delete`（移入
  回收站）不 `PurgeDeleted`，断言 `InvalidZones=0`、`InvalidBytes=0`——复用
  `internal/files.ContentIDsInUse()` 既有的"回收站文件仍算存活引用"语义。

`internal/httpapi/admin_handlers_test.go` 扩展 `TestHandleZoneUsageReflectsRealZoneState`：
真实走 upload → drainQueue → delete → empty trash 全链路，删除前断言
`InvalidZones=0`/`InvalidBytes=0`，彻底删除后断言 `InvalidZones=1` 且
`0 < InvalidBytes < ReclaimableBytes`（真实内容字节数远小于整 zone 容量）。

命令与结果：

```sh
env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp \
  go test ./internal/zonewrite/... -run TestZoneUsage -v -timeout 300s
# ok  zonevault/internal/zonewrite  157.870s（8 个用例全部 PASS）

env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp \
  go test ./internal/httpapi/... -run TestHandleZoneUsage -v -timeout 900s
# ok  zonevault/internal/httpapi  52.112s（3 个用例全部 PASS）

env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp \
  go vet ./...
# 无输出,无问题

make test   # env GOCACHE=/srv/cache/... go test -p 1 ./... -timeout 3600s
# 全部 12 个有测试的包 PASS,无回归(zonewrite 834s、httpapi 1986s、s3api
# 428s,符合既有"迁移重放耗时长、不是卡死"的已知情况)
```

**前端与构建。** `npm --prefix web-ui run build` 通过（`tsc -b && vite build`，
零类型错误）；`make build`（含 `build-ui` + Go 构建到 `build/zonevaultd`）通过。

**真实构建产物截图自查。** 用一个临时的、不进入提交的 Go 程序（`cmd/uiverify32`，
已删除）起一个只服务真实 `internal/webui/dist` 构建产物的 HTTP 服务，
`/api/v1/*` 全部是硬编码假响应（不连 MySQL、不碰任何真实/合成设备）——刻意构造
`reclaimableZones=0, reclaimableBytes=0` 但 `invalidZones=9,
invalidBytes=7301444813` 的场景（正是"浅 GC 完全没有信号，但已经有无效数据"的
用户价值场景）。无头 Chrome 访问真实 `/admin` 页面截图，确认"Zone 用量"卡片
渲染"无效数据（待回收）9 个 zone · 约 6.8 GiB"（warning 配色）和"当前没有可
回收的 zone"（灰底 muted）两行同时正确显示，与 §2 原型设计一致。验证完成后已
删除临时程序 `cmd/uiverify32`、`build/uiverify32` 和截图。

### 6.3 验收标准

1. `GET /api/v1/admin/zones/usage` 在存在唯一 `status=ok` 设备时，响应新增
   `invalidZones`/`invalidBytes` 两个字段，其余字段不变。✅ Go 测试覆盖。
2. `invalidZones ≥ reclaimableZones` 恒成立；一个 zone 只要有任意一段死内容
   即计入 `invalidZones`/`invalidBytes`，不要求整 zone 都死。✅ Go 测试覆盖。
3. 仅存在于回收站（`trashed_files`）的文件，其对应内容不计入 `invalidBytes`
   ——回收站文件仍算"存活引用"（`ContentIDsInUse` 既有语义）。✅ Go 测试覆盖。
4. `GET /api/v1/admin/zones/usage` 本身保持只读：调用后账本、任何 zone 文件的
   物理大小都不变。✅ 沿用既有只读测试断言（`TestZoneUsageReclaimsableForFullyDeadZone`
   等用例本就验证这一点，新字段不改变这个性质）。
5. 零个或多个 `status=ok` 设备时仍返回 `200 {"available":false}`，不下发新
   字段。✅ `TestHandleZoneUsageUnavailableWhenNoWritableDevice` 精确匹配响应体
   字符串，未受影响（走的是完全不同的 `zoneUsageUnavailableResponse` 类型）。
6. 黑盒：后台"Zone 用量"卡片渲染"无效数据（待回收）"新行，可回收=0 但存在
   无效数据时也能正确显示；muted 空态、`.zone-usage-invalid` 配色与 §2 原型
   一致；点击"手动回收空间"后新行随既有联动一起刷新。✅ 已用真实构建产物截图
   自查（见 §6.2），联动刷新逻辑复用既有 `loadZoneUsage()` 调用路径未改动。
7. `npm --prefix web-ui run build` 通过；真实构建产物截图核对新行渲染与本文档
   §2 描述一致。✅ 已完成。

**AI 自验证范围：** 以上验证均为自动化测试和 AI 自建的合成/模拟环境，不是用户在真实
HM-SMR/ZBD 设备、真实 zonefs 挂载点上的黑盒操作——CLAUDE.md §6 明确禁止 AI
对真实设备执行写入类操作，本切片 AI 自验证全程未连接、未操作真实设备、生产配置、
`config.json` 配置的正式数据库（Go 测试仅操作各自 fixture 的 `zvtest_` 前缀
隔离表）或任何活动服务。

### 6.4 用户验收补确认记录（2026-09-14）

本次开发前整理中，用户针对“当时是否做过真实环境黑盒验收”明确回复“做过”，确认
真实环境黑盒验收已完成。2026-09-07 的合并提交 `6ff9f56` 已记载“用户黑盒验收通过”，
并已包含在 `main`；本次据此修正正文遗留的待验收状态。

2026-09-14 是补确认日期，用户未补充历史验收的确切日期或逐项日志，不推定其日期、
不增写未提供的操作细节。上述 AI 自验证的范围和限制保持不变，本次只整理文档，未重新
执行真实环境验收。
