# 切片 17：深 GC

状态：数据已确认，进入实现
分支：`feature/slice-17-deep-gc`

## 1. 可行性

**解决的问题。** 浅 GC（切片 [13-shallow-gc](13-shallow-gc.md)）只在一个 zone 涉及的
全部内容都已经没有存活引用时，才对整个 zone 执行 Reset——这是切片 13 §1 明确写下的
已知局限（"浅 GC 有一定卡住概率"）：只要 zone 里还剩一份存活文件，不管这个 zone 里
已经攒了多少死内容，这个 zone 永远回收不了。切片 [14-zone-usage](14-zone-usage.md)
把这个局限量化成了看板上的真实数字——`fullZones - reclaimableZones` 就是"已经写满、
但因为还有存活内容而卡住"的 zone 数。切片 13 §1 当时把深 GC 明确排除，理由是"要不要
做、阈值怎么定，应该等浅 GC 上线后用真实设备的占用数据判断，而不是现在凭空设计"——
浅 GC/Zone 用量都已经验收上线，本切片补上"把能收回的空间尽量收回"这一层。

**项目边界。** 复用既有 `zonewrite` 包的全局锁、顺序分配器（`alloc.go`
`AllocateSegments`/`writeSegments`）、`/api/v1/admin/*` 分组，不引入新技术栈、新管理
入口、新系统级运行时依赖，符合 CLAUDE.md 第 1 节。

**方案对比与决策（2026-09-01，用户通过 AskUserQuestion 确认）：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 交互流程 | **两步**：①管理员填一个存活率阈值（默认 50%，可改），查询有多少个已写满（`full`）的 zone 存活率低于这个阈值（候选数量）；②管理员再填"本次执行数量"（不超过候选数），点击执行，同步跑完、同步返回结果 | **一次只搬一个 zone**（单次耗时上限=一个 zone 的存活字节，最简单最可控，但每次只能收一点，管理员要点很多次）；**一次批量搬完所有候选**（回收彻底，但单次请求耗时随候选池大小/存活字节总量线性增长，不可预测，有 HTTP 超时风险，需要引入异步执行+前端轮询才安全）。两者各有明显缺点，"预览候选数 + 自己填执行数量"把"这次要花多久"的决定权交给管理员，不需要引入异步机制，也不会被锁定在"一次一个"这种可能显得琐碎的粒度 |
| 2 | 候选池范围 | 只从**已写满**（`full`）的 zone 里选 | 把 `partial`/`idle` zone 也纳入候选：这两类 zone 还可能被正常写入路径（`AllocateSegments` 优先复用还有剩余空间的 zone）继续追加新内容，深 GC 搬空一个还在被使用的 zone 没有意义，且会和正常写入路径抢空间 |
| 3 | 候选筛选与排序 | 先跑一遍浅 GC 第一步（[gc.go](../../internal/zonewrite/gc.go) `reclaimDeadContentLedger`，账本清理，删除死内容行），保证统计到的"存活字节"不含已死内容；再对每个 `full` zone 算存活率 = 该 zone 现存 `zone_content_segments` 的 `length` 总和 / `zone_size_bytes`，取存活率低于管理员填的阈值的 zone，按存活字节从少到多排序，取执行数量填的前 N 个（搬移成本最低的优先） | 不设阈值、只要有死内容就纳入候选：会把几乎全活（比如存活率 95%）的 zone 也搬一遍，为了回收 5% 的空间要真实读写 95% 的存活数据，成本收益比很差；固定阈值不给管理员改：用户明确要求自己能控制这个值 |
| 4 | 迁移执行 | 对选中 zone 现存的每个 `zone_content_segments` 行**逐段独立**搬：读出该段旧字节 → 用现有分配器在别处找一个能完整放下这段长度的位置写入（不允许把一个 segment 拆到多个 zone，保证 `segment_order` 不需要重新编号）→ 单条 SQL 原子 `UPDATE` 这一行的 `(zone, offset)` 指向新位置 → 全部段搬完后，若这个 zone 的 `zone_content_segments` 已经一行不剩，执行 Reset（复用 [gc.go](../../internal/zonewrite/gc.go) 已有的 `resetZone`） | 引入显式"迁移中"持久化状态字段 + 专属 `Reconcile` 恢复分支：更严谨但要新增一套状态机和崩溃恢复逻辑，工程量对标参考项目 `smr-manager` 的 `GCCompact`（400+ 行，历史上有过一次 `gc_redesign` 返工）；决策 5 说明了不需要它也能正确容错 |
| 5 | 崩溃/部分失败容错 | **不引入新持久化状态**：某个 segment 还没被 `UPDATE` 到新位置前崩溃或出错，这一行原样指向旧位置，读取不受影响，旧 zone 因为还有残留段不会被 Reset；已经成功 `UPDATE` 的段不受影响。中途失败的这一轮就"少搬几段"，下次深 GC 会重新把这个 zone（连同它没搬完的残留段）纳入候选——和浅 GC 决策 2"不做整体回滚"是同一条自然容错路径，不是新发明的机制 | （同决策 4，两者是同一个设计的两面） |
| 6 | 鉴权级别 | **浅 GC（`POST /api/v1/admin/gc/run`）和深 GC 一起提升到 `requireSuperAdmin`**（2026-09-01，用户确认，属于对已验收切片 13 行为的一次修订） | 只对深 GC 要求超级管理员、浅 GC 保留 `requireAdmin`：用户明确要求把两个真实设备写入/擦除类操作统一到同一档权限模型，不再区分"浅"和"深" |
| 7 | 并发 | 预览（①的候选数量查询）是纯只读扫描，**不获取** `Service.mu`——和 Zone 用量（切片 14 §5"并发决策"）同一个理由：读到写入/GC 进行中的中间值不影响正确性，下次查询自然纠正；执行（②）复用 `Service.mu` 全局锁，任意时刻最多一次真实 zone 操作（写入/浅 GC Reset/深 GC 搬移三者互斥） | 预览也加锁：候选数量只是给管理员做决策参考的展示型数据，不值得让它排队等一次可能耗时较长的真实写入 |
| 8 | UI 落点 | 留到原型阶段确定——这次需要阈值输入、候选数量展示、执行数量输入、执行按钮，比浅 GC 单按钮复杂，原型阶段再定是扩展切片 14 的"Zone 用量·手动回收空间"合并卡片还是拆开 | — |

**连带影响：浅 GC 鉴权级别变更（决策 6）。** `internal/httpapi` 里 `POST
/api/v1/admin/gc/run` 的 `requireAdmin` 需要改成 `requireSuperAdmin`；已有测试
`TestHandleRunGCRequiresAdmin`（[13-shallow-gc.md](13-shallow-gc.md) 验收记录提到的
用例）语义要跟着改成"要求超级管理员"，`docs/HTTP_API.md` §9 的鉴权说明和错误表同步
修正。这是本轮唯一改动已上线行为的地方，其余浅 GC 的算法/接口形状不变。

**本轮不做**：候选/执行自动化（定时任务、阈值触发）、执行进度条（单次执行仍是同步
返回，耗时由管理员自己通过"执行数量"控制，不做异步轮询）、多设备场景（沿用切片
10/13/14 已经定死的"系统里必须且只能有一个 `status=ok` 已登记设备"架构）。

**结论：做。**

## 2. 原型

在 `designs/zonevault/pages/admin-dashboard.html` 基础上增量修改（不新建页面），复用
已有的场景切换条机制（`.proto-bar`/`initScenarioBar`）。

**卡片落点（相对 §1 决策 8 的最终结论）。** 没有拆成独立卡片——2026-09-01 用户明确
要求合并进切片 14 已有的"Zone 用量·手动回收空间"卡片：同一张 `.panel-card` 里，浅
GC 结果条下方加一条分割线，接一个小图标 + "深度回收（压缩）"标题 + 说明，再是阈值
表单 → 候选区 → 执行结果。浅 GC 的头部（标题/hint/按钮）、Zone 用量子卡片、浅 GC
结果条位置不变。

**交互流程。** 两步，和 §1 决策 1 一致：

1. 填存活率阈值（默认 50%）→ 点"查询候选" → 候选区展示查询结果。
2. 候选区显示候选数量和预计释放空间后，填"本次执行数量"（默认取候选数与 20 的
   较小值）→ 点"执行深度回收" → 展示执行结果。

阈值输入变更会让候选区回到未查询状态（候选池随阈值变化，旧结果不再可信，需要重新
查询）。

**覆盖的九个状态（场景切换条按钮可逐个预览）：**

| 场景 | 表现 |
| :-- | :--- |
| 正常态（默认） | 阈值表单可编辑，候选区提示"填好阈值后点击…" |
| 深 GC·查询候选中 | 查询按钮转圈禁用，候选区骨架屏 |
| 深 GC·有候选 | 候选区展示候选数/预计释放字节 + 执行数量输入 + 执行按钮 |
| 深 GC·无候选 | 候选区 muted 提示"阈值 N% 下没有符合条件的 zone——不是错误" |
| 深 GC·查询失败 | 候选区替换为"重试"按钮 |
| 深 GC·执行中 | 执行按钮转圈禁用，候选区下方显示"正在搬移存活数据，请勿关闭页面…" |
| 深 GC·执行成功 | `.alert.success`："处理了 N 个候选，全部成功回收，释放约 X 空间" |
| 深 GC·部分失败 | `.alert.warning`："处理到第 K 个候选时失败，前面 N 个已成功回收…——已完成的部分不会回滚" |
| 深 GC·执行失败 | `.alert.danger`："深度回收失败，请检查网络后重试" |

**视觉语言。** 完全复用已有样式，不新起一套：`.panel-card`/`.btn-secondary`/`.alert`
（success/warning/danger）/`.skel`/`.spinner`/`.mono`；深 GC 小节头用 32px 图标框
（比卡片主图标 44px 小一档，呼应它是卡片内的二级小节而非独立卡片）；候选区用
`--bg-well` 底色做"卡片里的卡片"处理，和 Zone 用量子卡片同一个视觉语言。

**自查修正的两处：**

- 候选区加载骨架屏原先和它的容器同色（都是 `--bg-well`），几乎不可见——单独把骨架
  屏底色换成 `--surface`。
- 阈值字段（label 在上、input 在下）和"查询候选"按钮原本 `align-items: center`
  导致按钮和输入框不在同一水平线——改成 `align-items: flex-end`，内联提示文字挪到
  表单行下方单独一行；候选结果区原本用 `justify-content: space-between` 把候选数量
  和执行数量/按钮拉到卡片两端造成割裂，改成上下堆叠。

用户确认（"提交"），进入下一步（字段与状态）。

## 3. 字段与状态

**不新增任何表或字段**——和浅 GC/Zone 用量一样，只读写 `devices`/`files`/
`zone_contents`/`zone_content_segments`（[SCHEMA.md §3.4/3.6/3.7/3.8](../SCHEMA.md)）
四张表现有列，外加对真实 zone 文件的 `os.Stat`（判定"已写满"，复用
[usage.go](../../internal/zonewrite/usage.go) 已有技术）。

### 3.1 前端状态机

两条独立状态机，命名比照切片 13/14 已有的 `GcState`/`ZoneUsageState` 风格：

```ts
type DeepGcCandidateState = "idle" | "loading" | "content" | "empty" | "error";
type DeepGcRunState = "idle" | "running" | "success" | "partial" | "error";
```

| 状态 | 触发 | 表现（对齐 §2 已确认的九态） |
| :-- | :--- | :--- |
| `DeepGcCandidateState=idle` | 页面挂载 / 阈值输入变更 | 候选区提示"填好阈值后点击…" |
| `=loading` | 点击"查询候选" | 候选区骨架屏，查询按钮禁用+转圈 |
| `=content` | 查询成功且 `candidateZones>0` | 展示候选数/预计释放字节 + 执行数量输入 + 执行按钮 |
| `=empty` | 查询成功且 `candidateZones=0` | muted 提示，不是错误 |
| `=error` | 查询失败 | 候选区替换为"重试"按钮 |
| `DeepGcRunState=idle` | 初始 / 阈值变更 / 结果已清空 | 不显示执行结果条 |
| `=running` | 点击"执行深度回收" | 执行按钮禁用+转圈，显示"正在搬移存活数据，请勿关闭页面…" |
| `=success` | 执行成功且 `failed=false` | `.alert.success` |
| `=partial` | 执行成功但 `failed=true` 且 `reclaimed>0` | `.alert.warning` |
| `=error` | 执行成功但 `failed=true` 且 `reclaimed=0`，或请求本身失败（400/401/403/409/500） | `.alert.danger` |

阈值输入变更会把两条状态机都拨回 `idle`（§2 已确认的联动：候选池随阈值变化，旧
结果不再可信）。结果只存在当前页面会话内存，不跨刷新持久化，和 `gcResult`/
`zoneUsage` 一致。

### 3.2 存活率计算（只读；相对 §1 决策 3 的一处修正）

§1 决策 3 原本写"先跑一遍浅 GC 第一步（账本清理）再算存活率"，这一步其实不必要：
判断一份内容是否存活，直接用 `EXISTS(files 引用)` 过滤就够了，不需要先物理删除死
内容账本——这正是 [usage.go](../../internal/zonewrite/usage.go)
`reclaimableZoneCount` 已经在用的只读判断方式。改成纯只读之后，**查询候选阶段维持
零副作用、不获取 `Service.mu`**，和 §1 决策 7 一致；真正的账本清理挪到"执行"阶段
第一步（§3.4）。

```sql
SELECT s.zone, SUM(s.length) AS live_bytes
FROM zone_content_segments s
JOIN zone_contents c ON c.id = s.content_id
WHERE c.device_id = ? AND c.status = 'committed'
  AND EXISTS (SELECT 1 FROM files f WHERE f.content_id = c.id)
GROUP BY s.zone
```

候选 = 这个查询结果里，zone 属于"已写满"集合（真实文件大小 ≥
`zone_size_bytes`，复用 [usage.go](../../internal/zonewrite/usage.go)
`scanZoneWriteProgress` 同一个 `os.Stat` 判定）、且 `live_bytes / zoneSizeBytes <
threshold` 的行，按 `live_bytes` 升序排列（决策 3：搬移成本最低的优先）。

### 3.3 候选查询结果字段

| 字段 | 说明 |
| :--- | :--- |
| `available` | 复用 Zone 用量同一个"唯一 `status=ok` 设备"判定（[10-zone-write.md §1 决策 2](10-zone-write.md)）；`false` 时其余字段不下发 |
| `candidateZones` | §3.2 查询结果中满足阈值条件的行数 |
| `estimatedBytes` | `candidateZones × zoneSizeBytes`——和浅 GC `bytesReclaimed`/Zone 用量 `reclaimableBytes` 同一个口径：回收拿回的是整个 zone 的容量 |

### 3.4 执行算法（三步，同步执行完）

1. **账本清理。** 复用 `gc.go` 现成的 `reclaimDeadContentLedger`（浅 GC 第一步，
   [13-shallow-gc.md §3.2](13-shallow-gc.md)），对目标设备做一次全量死内容账本清理
   ——保证接下来选中的 zone 里现存的段都是确实存活的，不会把死内容的字节也当成
   "存活"一起搬走。
2. **重新计算候选池。** 复用 §3.2 同一条只读 SQL 重新计算（不复用查询候选阶段的旧
   结果——两次请求之间候选池可能已经变化），按 `live_bytes` 升序排列，取
   `min(count, 实际候选数)` 个。实际候选数为 0（阈值下已经没有候选，或候选在两次
   请求之间被处理/消失）不是错误，`reclaimed=0`、`failed=false`。
3. **逐个执行迁移。** 对选中的每个 zone，按 §1 决策 4 已确认的方式逐段搬迁：读旧
   字节 → 用现有分配器整段写入新位置（不跨 zone 拆分单段）→ 原子 `UPDATE`
   `zone_content_segments` 的 `(zone, offset)` → 全部段搬完后若这个 zone 已经没有
   剩余段，执行 Reset（复用 `gc.go` `resetZone`）。任一步失败即停止，不再处理后续
   候选；已经成功回收的 zone 保留，不回滚（§1 决策 5）。

### 3.5 执行结果字段（相对浅 GC §4 决策 2 的一处不同选择）

浅 GC 的先例是"失败就整体报 `500 GC_FAILED`，不下发中间数字"（[13-shallow-gc.md
§4 决策 2](13-shallow-gc.md)）。深 GC 不沿用这个先例：执行是管理员主动指定
`count` 的批量操作，他需要知道"这批任务进度如何"，所以**只要请求本身合法（鉴权
通过、有可写设备、参数合法），不管中途处理到第几个候选失败都返回 200**，用响应体
字段表达结果：

| 字段 | 说明 |
| :--- | :--- |
| `reclaimed` | 完整搬完 + 确认清空 + Reset 成功的 zone 数——一旦某个 zone 中途失败就停止，不存在"跳过失败的继续处理下一个"，所以不需要额外的 `attempted` 字段 |
| `bytesReclaimed` | `reclaimed × zoneSizeBytes` |
| `failed` | `true` 表示处理到某个候选时失败、未能处理完 `count` 个；`false` 表示 `count` 个（或实际候选数，取较小值）全部处理完 |
| `failedAtIndex` | 仅 `failed=true` 时有意义：候选池排序后第几个（1-based，不是 zone 编号） |
| `errorMessage` | 仅 `failed=true` 时有值，截断到 2000 字节，对齐 §6.7 格式化接口 `FORMAT_FAILED` 的先例 |

400/401/403/409/500 这类真正的 HTTP 错误，只用在"还没真正开始处理任何候选 zone"
之前的失败（参数校验、鉴权、无可写设备、候选查询阶段的数据库错误）——一旦进入
第 3 步的处理循环，不管处理了几个都是 200。

### 3.6 目标设备解析

候选查询和执行都复用 `findSingleActiveDevice`（[10-zone-write.md §1 决策
2](10-zone-write.md)），零个或多个 `status=ok` 设备时：候选查询按 Zone 用量的
"查看"语义返回 `available=false`（§3.3）；执行按浅 GC 的"动作"语义返回
`409 NO_WRITABLE_DEVICE`（§1 决策 7 已确认这处不对称，两者判定逻辑相同，只是
响应形状不同）。

用户确认（"可以"），进入下一步（接口）。

## 4. 接口

前缀延续 [HTTP_API.md §5](../HTTP_API.md) 的 `/api/v1/admin/` 分组，和已有的
`/api/v1/admin/gc/run`（浅 GC，[HTTP_API.md §9](../HTTP_API.md)）同一个 `/gc/`
命名空间下新增两个接口。**两者都要求 `requireSuperAdmin`**（`internal/httpapi`
已有的函数，[device_handlers.go](../../internal/httpapi/device_handlers.go) 的
格式化接口已经在用，403 消息统一为"只有超级管理员能执行此操作"，§1 决策 6）。

### 4.1 `GET /api/v1/admin/gc/deep/candidates?threshold=50`

只读查询：给定存活率阈值（百分比整数），返回符合条件的候选 zone 数量和预计释放
空间（§3.2/§3.3）。查询参数：`threshold`（必填，1–99 之间的整数）。

成功响应 `200`，两种形状：

```json
{ "available": true, "candidateZones": 340, "estimatedBytes": 91268055040 }
```

```json
{ "available": false }
```

`available=false` 对应零个或多个 `status=ok` 已登记设备，是正常空态（复用 Zone
用量 [HTTP_API.md §10](../HTTP_API.md) 同一个语义），不是错误，响应体只有这一个
字段。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_THRESHOLD` | `threshold` 缺失、不是整数，或不在 1–99 范围内 |
| 401 | `NOT_AUTHENTICATED` | 未登录/会话失效 |
| 403 | `FORBIDDEN` | 已登录但不是超级管理员 |
| 500 | `INTERNAL_ERROR` | 设备扫描（`os.Stat`）或数据库查询失败 |

### 4.2 `POST /api/v1/admin/gc/deep/run`

执行一次深度回收：给定存活率阈值和本次执行数量，同步跑完 §3.4 的三步算法，返回
执行结果。请求体：

```json
{ "threshold": 50, "count": 20 }
```

`threshold` 规则同 §4.1；`count` 必填，≥1 的整数，不设上限（§1 决策 1：耗时由管理员
自己通过这个数字控制）。`count` 超过实际候选数不是错误，按实际候选数处理（§3.4）。

成功响应 `200`：

```json
{ "reclaimed": 20, "bytesReclaimed": 5368709120, "failed": false }
```

中途失败（`reclaimed`/`bytesReclaimed` 是已经成功的部分，不整体回滚，§1 决策 5）：

```json
{ "reclaimed": 12, "bytesReclaimed": 3221225472, "failed": true, "failedAtIndex": 13, "errorMessage": "…" }
```

`failedAtIndex`/`errorMessage` 仅 `failed=true` 时下发（`omitempty`）；`errorMessage`
截断到 2000 字节，对齐 [HTTP_API.md §6.7](../HTTP_API.md) 格式化接口
`FORMAT_FAILED` 的先例。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_THRESHOLD` | 同 §4.1 |
| 400 | `INVALID_COUNT` | `count` 缺失、不是整数，或小于 1 |
| 401 | `NOT_AUTHENTICATED` | 未登录/会话失效 |
| 403 | `FORBIDDEN` | 已登录但不是超级管理员 |
| 409 | `NO_WRITABLE_DEVICE` | 零个或多个 `status=ok` 已登记设备——§3.4 第 1/2 步（还没开始处理任何候选 zone）之前的前置检查 |
| 500 | `INTERNAL_ERROR` | 账本清理（§3.4 第 1 步）或候选池计算（第 2 步）阶段的数据库错误，同样发生在真实处理任何候选 zone 之前 |

**一旦进入 §3.4 第 3 步的真实处理循环，不管处理了几个候选、成功还是失败，响应恒为
`200`**（§3.5 已确认，刻意不沿用浅 GC "失败报 500" 的先例）——只有在这之前的失败
才会体现为 400/401/403/409/500。

### 4.3 连带影响：浅 GC 接口鉴权提升（本节不改写 HTTP_API.md 正文）

`POST /api/v1/admin/gc/run` 的 `requireAdmin` 改成 `requireSuperAdmin`（§1 决策 6，
对已验收切片 13 行为的修订）。`HTTP_API.md` §9 的鉴权说明和错误表要同步更新，
按 CLAUDE.md §3 的约定，这处回写留到本切片验收通过时统一做，本节先记录结论。

用户确认（"可以"），进入下一步（数据）。

## 5. 数据

**零 schema 改动**，确认同 §3：复用 [SCHEMA.md §3.4/3.6/3.7/3.8](../SCHEMA.md)
`devices`/`files`/`zone_contents`/`zone_content_segments` 四张表现有列，不新增列、
不新增表、不写 migration 文件。

### 5.1 新增 `internal/zonewrite/deepgc.go`

和 `gc.go`（浅 GC）、`usage.go`（Zone 用量）平级的第三个文件，两个方法对应 §4 的
两个接口，共用同一个候选池计算，保证"查询候选"和"执行"口径一致：

```go
type DeepGCCandidatesResult struct {
    CandidateZones int
    EstimatedBytes uint64
}

func (s *Service) DeepGCCandidates(ctx context.Context, thresholdPercent int) (
    result DeepGCCandidatesResult, available bool, err error)

type DeepGCResult struct {
    Reclaimed      int
    BytesReclaimed uint64
    Failed         bool
    FailedAtIndex  int
    ErrorMessage   string
}

func (s *Service) RunDeepGC(ctx context.Context, thresholdPercent, count int) (DeepGCResult, error)

// deepGCCandidateZones 是 §3.2 候选池计算的唯一实现，DeepGCCandidates（只读）
// 和 RunDeepGC 第 2 步（执行时重新计算）都调用它，避免两处口径漂移。返回按
// 存活字节升序排列的 zone 编号和它们各自的存活字节数。
func (cfg *resolved) deepGCCandidateZones(ctx context.Context, deviceRowID uint64,
    fullZones map[uint64]struct{}, thresholdPercent int) (zones []uint64, liveBytes map[uint64]uint64, err error)
```

`DeepGCCandidates` 不获取 `s.mu`（§3.6 已确认的只读语义）；`RunDeepGC` 整个方法在
`s.mu` 里执行（和 `RunShallowGC`/`ConsumeOne` 共用同一把全局锁，§1 决策 7）。

`RunDeepGC` 内部三步（对应 §3.4）：

1. `cfg.reclaimDeadContentLedger(ctx, device.ID)`——直接复用 `gc.go` 已有方法，
   丢弃它返回的 `touched` 集合（深 GC 不需要，第 2 步会重新扫描）。
2. `cfg.deepGCCandidateZones(...)` 重新计算，取前 `min(count, len(zones))` 个。
3. 对选中的每个 zone 逐段搬迁（新增 `migrateZoneSegments` 私有方法，见 §5.2），
   失败即停止并返回 `Failed=true`/`FailedAtIndex`/`ErrorMessage`（截断到 2000
   字节）；成功则 `zoneIsEmpty` 复用 `gc.go` 已有方法确认清空后 `resetZone`
   （同样复用 `gc.go`），`Reclaimed++`。

### 5.2 新增 `internal/zonewrite/alloc.go` 里的迁移专用分配函数

`AllocateSegments` 允许把一份内容拆到多个 zone；深 GC 迁移单个已有 segment 时
**不允许**拆分（§1 决策 4：避免重新编号 `segment_order`），需要一个变体：

```go
// allocateContiguousSegment 和 AllocateSegments 同一套扫描逻辑，但只接受
// "被单个 zone 完整装下"的分配——深 GC 迁移一个已有 segment 时不能把它拆到
// 多个新 zone 里。找不到足够大的连续空间时返回 error（此时 RunDeepGC 视为
// 这个 zone 迁移失败，按 §3.4 第 3 步的失败语义处理，不重试）。
func allocateContiguousSegment(mountPoint string, length, zoneSize uint64) (Segment, error)
```

迁移单个段的完整步骤（`deepgc.go` 里的 `migrateOneSegment`，被 `migrateZoneSegments`
逐段调用）：`allocateContiguousSegment` 分配新位置 → `os.Open` 旧 zone 文件、
`io.NewSectionReader(f, offset, length)` 读旧字节（普通缓冲读即可，`alloc.go`
`writeOneSegment` 的 `O_DIRECT` 限制只对写生效，见该文件已有注释）→ 复用已有的
`writeOneSegment` 写入新位置 → 单条 `UPDATE zone_content_segments SET zone = ?,
offset = ? WHERE id = ?` 原子切换指向。任一步失败直接返回 error，不做部分回滚
（这一个 segment 还没切换成功，旧位置原样保留，读取不受影响，同 §1 决策 5）。

### 5.3 `internal/zonewrite/usage.go` 的一处小扩展（复用而非重复扫描）

`scanZoneWriteProgress` 目前只返回 `full int`（计数）；深 GC 候选计算需要知道
具体是**哪些** zone 编号已写满，才能和 §3.2 的存活字节查询结果做交集。改成返回
`fullZones []uint64`（实际编号），`ZoneUsage()` 唯一的调用点相应改成
`FullZones: len(fullZones)`——纯签名扩展，不改变 `GET /api/v1/admin/zones/usage`
的响应行为，避免为深 GC 再写一遍一模一样的 `os.ReadDir`/`os.Stat` 扫描循环。

### 5.4 HTTP 层

- `internal/httpapi/admin_handlers.go`：新增 `handleDeepGCCandidates`（解析
  `threshold` 查询参数，调 `s.ZoneWrite.DeepGCCandidates`，按 §4.1 编码响应/错误）
  和 `handleRunDeepGC`（解析请求体 `{threshold, count}`，调
  `s.ZoneWrite.RunDeepGC`，按 §4.2 编码响应/错误，`errors.Is(err,
  zonewrite.ErrNoWritableDevice)` 映射 `409`）。既有的 `handleRunGC`
  （浅 GC）鉴权从 `s.requireAdmin` 改成 `s.requireSuperAdmin`（§4.3 连带影响）。
- `internal/httpapi/server.go`：路由表新增 `GET /api/v1/admin/gc/deep/candidates`
  和 `POST /api/v1/admin/gc/deep/run`，均挂 `requireSuperAdmin`。

### 5.5 前端

- `web-ui/src/api.ts`：新增判别联合类型 `DeepGCCandidates = { available: false } |
  { available: true; candidateZones: number; estimatedBytes: number }` 和
  `DeepGCResult = { reclaimed: number; bytesReclaimed: number; failed: boolean;
  failedAtIndex?: number; errorMessage?: string }`；`getDeepGCCandidates(threshold:
  number): Promise<DeepGCCandidates>`、`runDeepGC(threshold: number, count:
  number): Promise<DeepGCResult>`。
- `web-ui/src/AdminDashboardPage.tsx`：按 §2/§3.1 已确认的原型和状态机接入真实
  数据——`DeepGcCandidateState`/`DeepGcRunState` 两个 `useState`，合并进已有的
  Zone 用量卡片（§2 已确认不单独成卡），阈值输入变更时把两条状态机都拨回
  `idle`。

### 5.6 测试

新增 `internal/zonewrite/deepgc_test.go`（直接构造合成 `zone_contents`/
`zone_content_segments` 行，和 `gc_test.go`/`usage_test.go` 同一个思路，覆盖候选
筛选边界、部分失败语义、"查询候选"和"执行"结果口径一致这几点）；
`internal/httpapi/admin_handlers_test.go` 新增鉴权（超级管理员 vs 普通管理员）和
端到端链路（upload → drainQueue → 深 GC 候选查询/执行）用例，含 `handleRunGC`
鉴权提升后的回归用例。

用户确认（"提交"），进入下一步（实现与验收）。

