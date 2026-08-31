# 切片 14：Zone 用量卡片

状态：验收通过
分支：`feature/slice-14-zone-usage`

## 1. 可行性

**解决的问题。** 看板（切片 [11-admin-dashboard](11-admin-dashboard.md)）目前只有文件/
设备/用户/存储去重四张聚合 KPI 卡片，没有 zone 级别的空间使用视图——管理员看不出这块
SMR 盘的 zone 处于什么状态：完全没写过、写了一半还能继续写、已经写满，以及写满的
zone 里有多少其实已经没有存活引用、点一下浅 GC（切片 [13-shallow-gc](13-shallow-gc.md)）
就能收回。缺了这张视图，"要不要跑浅 GC"只能凭感觉判断。

**项目边界。** 只在既有管理员看板新增一张展示卡片，不引入新技术栈、新管理入口，
数据全部来自现有表和现有设备探测机制，符合 CLAUDE.md 第 1 节。

**现有数据能否支撑，不需要新表：**

- `devices.nr_zones`/`zone_size_bytes`（[SCHEMA.md §3.4](../SCHEMA.md)）已有,真实设备
  是 14TB、256MB zone、**52156 个 zone**（[06-device-discovery.md](06-device-discovery.md)
  登记时探测到的真实值）。
- 一个 zone 是否还有存活引用：`zone_content_segments` join `zone_contents
  (status=committed)` join `files(status=committed)`，和 `gc.go` 判断"死内容"用的是
  同一套 JOIN，只是反过来统计"整个 zone 涉及的内容是否全死"，不是逐条删除
  （[SCHEMA.md §3.7/3.8](../SCHEMA.md)）。
- 唯一可写设备的判定复用 `findSingleActiveDevice`（[10-zone-write.md §1 决策
  2](10-zone-write.md)）——和浅 GC、Zone 写入用同一套"零个或多个 `status=ok` 设备是
  配置错误"的判定，不另开一套。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 展示粒度 | **只做一张汇总卡片**：zone 总数 + 分类计数 tag，和现有"已登记设备"/"文件对象"卡片同一个信息密度，不做明细表、不新开页面（2026-08-31，用户确认） | 汇总卡片 + 每 zone 明细表（参考项目 `smr-manager` 的 `DeviceDetail.tsx`：分页表格 + LIVE/写入中/GARBAGE 字节 + 单 zone 手动回收按钮）：工作量高出一个量级，且需要新建一个"设备详情页"承载，ZoneVault 现在没有这个页面；用户原话是"加一个卡片"，明确范围就是汇总 |
| 2 | 分类维度 | 写入进度三分类（互斥，相加=zone 总数）：**空闲**（zone 文件真实大小 = 0）/ **部分写入**（0 < 真实大小 < `zone_size_bytes`，仍可继续写）/ **已写满**（真实大小 ≥ `zone_size_bytes`）；外加**可回收**单独一个计数——zone 里有落盘记录、但这些记录对应的内容全部已经没有存活 `files` 引用（下次点"手动回收空间"会被浅 GC 处理掉的 zone），是前三类的子集，不参与相加 | 只按"写满/未写满"二分：丢失"完全写满但其实是垃圾"这个用户明确要看的信息，起不到判断"要不要跑浅 GC"的作用 |
| 3 | "已写满"判定的数据来源 | **实时扫描真实 zone 文件大小**：复用 `AllocateSegments`（[alloc.go](../../internal/zonewrite/alloc.go)）已有的 `os.Stat` 技术，对目标设备 `<mountPoint>/seq/` 下每个 zone 文件现场读真实大小（2026-08-31，用户确认） | 纯数据库估算：用 `zone_content_segments` 的 `offset+length` 求和近似，零设备 I/O、速度快，但对齐补零会让"其实已经写满"的 zone 被算成"部分写入"（写入时的对齐补零不计入 `length`，[SCHEMA.md §3.8](../SCHEMA.md)），"已写满"这个分类本身要求精确，不能接受这个偏差 |
| 4 | 目标设备解析 | 复用 §1 第三条描述的 `findSingleActiveDevice`；零个或多个 `status=ok` 设备时卡片显示空态（"暂无可用于统计的设备"，muted，不是错误） | 单独发明一套"多设备/无设备"错误码：和浅 GC 的 `NO_WRITABLE_DEVICE` 语义重复，卡片是展示型而非操作型，用错误态渲染不如空态自然 |
| 5 | 接口设计（独立端点还是塞进现有 `GET /api/v1/admin/overview`） | 留到下一步"接口"环节倒推，本节不下定论——52156 次 `os.Stat` 的耗时可能明显长于 `/overview` 现有的纯 DB 聚合查询，不该让这张新卡片拖慢已经在用的其它四张 KPI 卡片的加载速度，具体怎么隔离等接口设计阶段结合实测耗时再定 | — |

**本切片不做**（明确排除）：

- 每 zone 明细表格、单 zone 手动回收入口（决策 1）——沿用切片 13 已有的"整体手动触发"
  浅 GC 按钮，不新增更细粒度的操作面。
- 深 GC 相关的任何展示（跨 zone 搬迁），仍然是切片 13 §1 明确留给未来的范围。
- 历史趋势/变化曲线：只展示当前一次快照,不做时间序列存储。

**结论：做。**

## 2. 原型

在 `designs/zonevault/pages/admin-dashboard.html` 直接修改：**把切片 13 的"浅 GC · 手动
回收空间"卡片和本切片的 Zone 用量并成一张卡片**（2026-08-31，用户确认，原因是两者本来
就是同一件事的"看数据"和"做动作"两面，分成两张卡片反而要来回对照）。合并后不再单独
保留切片 13 那张 `.gc-card`。

**结构（自上而下）：**

- 顶栏：图标（四方格，取代切片 13 原来的对勾图标，因为卡片主体已经是 Zone 用量而不是
  单纯的 GC 入口）+ 标题"Zone 用量 · 手动回收空间" + 一句随状态变化的 hint + 右侧"手动
  回收空间"按钮（原样保留切片 13 的按钮逻辑，位置从独立卡片挪到这张合并卡片的顶栏）。
- 下方是一张**更窄的子卡片**（不是通栏铺满），带浅色背景（`var(--bg-well)`）区别于外层
  卡片，视觉上是"卡片里的卡片"：设备路径标签（如 `/dev/sda`）+ 总 zone 数 + 三个分类
  tag（空闲/部分写入/已写满）+ 可回收行。
- 最下方是浅 GC 操作结果条（成功/无可回收/失败），逻辑与切片 13 完全一致，未改动。

**关于设备数量（2026-08-31，用户澄清）：** 原型讨论中一度按"多设备并排显示、每个设备
一张子卡片"的方向做过一版（每张子卡片带"当前可写"标签，不可用设备显示占位文案），
后经用户澄清那只是描述"子卡片视觉效果"时用词不准确造成的误解，**实际仍然遵守切片
10/[13](13-shallow-gc.md) 已经定死的"系统里必须且只能有一个 `status=ok` 已登记设备"
架构**，不引入多设备展示或多设备回收。子卡片窄、带设备路径标签这两点视觉结论保留，
但卡片区域永远只渲染那唯一一台设备，不做列表/网格。此后不再重复讨论这一点。

**状态表：**

| 区域 | 状态 | 表现 |
| :-- | :--- | :--- |
| 子卡片区 | 加载中 | 两个骨架占位块，hint 变为"正在扫描该设备的 zone 使用情况…" |
| 子卡片区 | 扫描失败 | 子卡片区替换为一个独立"重试"按钮，hint 变为"扫描失败，请检查网络后重试"；不影响顶栏的"手动回收空间"按钮，两者互相独立 |
| 子卡片区 | 空态（零个或多个 `status=ok` 设备） | 不渲染子卡片，hint 变为"暂无可用于统计的设备"（判定逻辑与浅 GC 的 `NO_WRITABLE_DEVICE` 复用同一个 `findSingleActiveDevice`，见 §1 决策 4） |
| 子卡片区 | 正常·有可回收 | 子卡片渲染设备路径 + 总数 + 三个分类 tag + 高亮色可回收行（"可回收 N 个（约 X）"） |
| 子卡片区 | 正常·无可回收 | 可回收行文字改为灰底"当前没有可回收的 zone"，不是错误 |
| 顶栏按钮 | `idle`/`running`/`success`/`empty`/`error` | 与切片 13 §3.1 五态完全一致，未改动 |

**回收后的联动（2026-08-31，用户确认）：** 点击"手动回收空间"成功后，**子卡片区自动
重新进入一次"加载中"再刷新为最新扫描结果**（不是复用回收接口返回的数字，是重新触发
一次和 §2 子卡片区加载路径相同的扫描），这样"可回收 N 个"这一行不会在回收成功提示
旁边继续显示回收前的旧数字。用无头 Chrome 走完"点击→回收中→成功提示出现、子卡片同时
进入加载态→子卡片刷新为回收后的新数字"整条链路，截图确认符合预期。

以上设计和状态表用户已确认（"可以"），进入下一步（字段与状态）。

## 3. 字段与状态

**不新增任何表或字段**——和浅 GC 一样，只读 `devices`/`zone_contents`/
`zone_content_segments`/`files`（[SCHEMA.md §3.4/3.6/3.7/3.8](../SCHEMA.md)）已有列，
外加一次对真实 zone 文件的只读 `os.Stat`，不写数据库、不碰任何真实设备字节。

### 3.1 前端状态机

子卡片区状态（`zoneUsageState`）和顶栏按钮状态（`gcState`，[13-shallow-gc.md
§3.1](13-shallow-gc.md) 原样复用未改动）是两条独立状态机，互不阻塞：

| `zoneUsageState` | 触发 | 子卡片区表现 |
| :-- | :--- | :--- |
| `loading` | 页面首次挂载 / 点击顶栏"刷新" / 点击子卡片区自己的"重试" / `gcState` 变成 `success` 之后自动触发的重新扫描 | 两个骨架占位块 |
| `content` | 请求成功且存在唯一 `status=ok` 设备 | 渲染设备路径 + 总数 + 三个分类 tag + 可回收行 |
| `empty` | 请求成功但零个或多个 `status=ok` 设备（判定见 §3.4） | 不渲染子卡片，只有 hint 文案 |
| `error` | 请求失败（网络/服务端错误） | 子卡片区替换为一个"重试"按钮 |

结果只存在当前页面会话内存，不跨刷新持久化（和 `gcResult` 一致）。`gcState` 五态定义
完全复用切片 13，未新增任何分支。

### 3.2 服务端计算（三步，只读）

**第一步·设备解析。** 复用 `findSingleActiveDevice`（[10-zone-write.md §1 决策
2](10-zone-write.md)），零个或多个 `status=ok` 设备时返回和浅 GC 同一个
`ErrNoWritableDevice` 哨兵错误——接口把它映射成空态而不是错误（§3.1 `empty`），因为
"当前没有唯一可写设备"是这个系统的一种正常配置状态，不是故障。

**第二步·写入进度实时扫描。** 对 `<mountPoint>/seq/` 目录 `os.ReadDir`，对每个文件名是
数字的条目 `os.Stat` 取真实文件大小——和 `AllocateSegments`（[alloc.go](../../internal/zonewrite/alloc.go)）同一个"不信任任何持久化字段，只信真实文件大小"的原则（[§1 决策
3](#1-可行性)）。按大小分三类：

- `size == 0` → 空闲
- `0 < size < zoneSizeBytes` → 部分写入
- `size >= zoneSizeBytes` → 已写满

`totalZones` = 这一步实际扫描到的 zone 文件数（三类计数之和），**不直接读
`devices.nr_zones`**——如果真实目录里的文件数和登记时探测到的 `nr_zones` 因为某种原因
不一致，三个分类 tag 和总数之间不应该出现对不上的情况，扫描到多少就是多少。

**真机验收确认的两个差值（2026-08-31，真实设备 `/mnt/smr/sda`）：**

- `totalZones` 只扫 `<mountPoint>/seq/`，不含 `<mountPoint>/cnv/`（conventional zone）——
  和 `AllocateSegments` 从一开始就只处理 `seq/` 是同一个范围，conventional zone 本来就
  不在 ZoneVault 的写入/回收范围内。真机上 `cnv/` 有 523 个文件。
- `totalZones` 比登记时的 `nr_zones` 少 1（真机：`nr_zones=52156`，`cnv` 523 +
  `totalZones` 51632 = 52155）：这是 `mkzonefs` 的既定行为——设备容量不是 zone 大小的
  整数倍时，最后一个 zone（"runt zone"）比标称大小小，`mkzonefs` 默认把它排除在
  `seq/`/`cnv/` 之外，不生成对应文件；`nr_zones` 是探测自 sysfs 的设备原始 zone 总数，
  这个"少 1"的差值会一直存在，不是 bug。

**第三步·可回收计算（纯 DB 查询，不做任何设备 I/O，也不修改任何数据）。** 一个 zone
"可回收"，定义为：它涉及的每一个 `zone_content_segments` 行，对应的 `zone_contents`
都已经没有任何存活 `files` 引用。这是浅 GC（[gc.go](../../internal/zonewrite/gc.go)）
两步算法"如果现在跑一次"会产生的最终效果的只读预测——不需要真的执行删除/Reset 就能
算出来：

```sql
SELECT s.zone
FROM zone_content_segments s
JOIN zone_contents c ON c.id = s.content_id
WHERE c.device_id = ? AND c.status = 'committed'
GROUP BY s.zone
HAVING SUM(
  CASE WHEN EXISTS (
    SELECT 1 FROM files f WHERE f.content_id = c.id AND f.status = 'committed'
  ) THEN 1 ELSE 0 END
) = 0
```

`reclaimableZones` = 这个查询返回的行数；`reclaimableBytes = reclaimableZones ×
zoneSizeBytes`，和浅 GC `bytesReclaimed` 的口径（[13-shallow-gc.md
§3.3](13-shallow-gc.md)）完全一致——回收拿回的是整个 zone 的容量。

### 3.3 结果字段定义

| 字段 | 说明 |
| :-- | :--- |
| `devicePath` | 唯一可写设备的实时探测路径（`storage.CheckDeviceStatus` 返回值，不是注册时的路径），展示用，对齐 [SCHEMA.md §3.4](../SCHEMA.md)"还能定位到就展示实时探测出的当前路径"的既有约定 |
| `totalZones` / `idleZones` / `partialZones` / `fullZones` | §3.2 第二步的扫描结果，后三者之和恒等于 `totalZones` |
| `reclaimableZones` / `reclaimableBytes` | §3.2 第三步的查询结果 |

### 3.4 目标设备解析的一处小扩展

`zonewrite.activeDevice`（[zonewrite.go](../../internal/zonewrite/zonewrite.go)）目前
只有 `ID`/`ZoneSizeBytes` 两个字段，浅 GC 用不到设备路径。本切片给它加一个
`DevicePath string` 字段，取自 `findSingleActiveDevice` 内部已经在调用的
`storage.CheckDeviceStatus(...).DevicePath`（这行代码已经跑了，之前只是把返回值丢掉，
现在存下来）——不新增查询、不新增设备 I/O。

## 4. 接口

### `GET /api/v1/admin/zones/usage`

鉴权：`requireAdmin`（普通管理员即可）——比浅 GC 的 `POST /api/v1/admin/gc/run`
风险更低（纯只读，不产生任何真实设备变更），没有理由要求比它更高的权限级别。请求：
无请求体，无查询参数（对应 §1 决策 5，本节给出最终结论：不塞进
`GET /api/v1/admin/overview`，见下方决策表）。

成功响应 `200`，两种形状：

**存在唯一可写设备：**

```json
{
  "available": true,
  "devicePath": "/dev/sda",
  "totalZones": 52156,
  "idleZones": 12000,
  "partialZones": 1,
  "fullZones": 40155,
  "reclaimableZones": 128,
  "reclaimableBytes": 34359738368
}
```

**零个或多个 `status=ok` 设备（§3.1 `empty` 态，不是错误）：**

```json
{ "available": false }
```

`available=false` 时其余字段不下发（不是"全零"，零个 zone 和"没有设备可统计"是两件
不该混淆的事）。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未登录/会话失效（通用） |
| 403 | `FORBIDDEN` | 已登录但不是管理员（通用） |
| 500 | `INTERNAL_ERROR` | `<mountPoint>/seq/` 扫描失败（设备在两次检查之间被拔出/卸载等竞态）、数据库查询失败等服务端内部错误 |

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 独立端点还是塞进 `/overview` | **独立端点**：`GET /api/v1/admin/zones/usage`，前端单独发起、单独管理 `zoneUsageState`（§3.1），不阻塞看板其它四张 KPI 卡片的加载 | 塞进 `GET /api/v1/admin/overview`：52156 次 `os.Stat` 的耗时明显长于 `/overview` 现有的纯 DB 聚合查询（§1 决策 5 已经预告的顾虑），合并后每次看板加载/刷新都会被这一步拖慢，且 `/overview` 目前是"失败了保留旧数据"的语义（[11-admin-dashboard.md §3.1](11-admin-dashboard.md)"刷新中"一行），和这里"零个可写设备是正常空态、不是错误"的语义不一致，混在一个响应里要引入额外的字段来区分这两种"没数据" |
| 2 | "没有可写设备"算不算错误 | **200 OK + `available:false`**，不是 HTTP 错误码 | 复用浅 GC 的 `409 NO_WRITABLE_DEVICE`：浅 GC 是一次"动作"，没有可写设备确实是它没法执行的原因，属于错误；这里是一次"查看"，没有可写设备是系统当前可能出现的正常配置状态（比如设备还没登记），用错误码表达会让前端要在"业务错误"和"正常空态"之间做一次没有必要的翻译 |
| 3 | 鉴权级别 | `requireAdmin`，和浅 GC 同一档 | 要求 `requireSuperAdmin`：这是纯展示接口，风险层级低于浅 GC 本身，没有理由更严格 |

## 5. 数据

**零 schema 改动**，复用 [SCHEMA.md §3.4/3.6/3.7/3.8](../SCHEMA.md) 已确认的
`devices`/`files`/`zone_contents`/`zone_content_segments` 四张表现有列，外加对真实 zone
文件的只读 `os.Stat`，不新增列、不新增表、不写 migration 文件。

**并发决策（不复用 §1 决策 4/切片 10 决策 7 的全局锁 `Service.mu`）：** `ZoneUsage` 是一次
纯只读快照，不获取 `s.mu`。理由：这把锁存在的目的是防止两次真实字节级变更（写入或
Reset）互相踩踏；只读 `os.Stat` 不写任何字节，即便和一次正在进行的写入并发发生，最坏
结果是读到某个 zone 写到一半的中间大小，下一次刷新（用户随时可以点"刷新"）就会自然
纠正，不是数据损坏或误判可回收，不值得让这张展示卡片的加载去排队等一次可能耗时较长的
真实写入完成。

**第一步·设备解析**：复用 `findSingleActiveDevice`；给 `zonewrite.activeDevice`
（[zonewrite.go](../../internal/zonewrite/zonewrite.go)）加一个 `DevicePath string`
字段，`findSingleActiveDevice` 内部已经在调用
`cfg.storage.CheckDeviceStatus(r.deviceID, r.devicePath)`（第 279 行），现在把它的
`.DevicePath` 一并存进 `chosen`，不新增查询。

**第二步·写入进度扫描**（对应 §3.2）：

```go
entries, _ := os.ReadDir(filepath.Join(mountPoint, "seq"))
for _, e := range entries {
    if _, err := strconv.ParseUint(e.Name(), 10, 64); err != nil {
        continue // 非数字文件名不是 zone 文件，和 alloc.go numericZoneName 同一个过滤
    }
    info, _ := e.Info()
    switch size := uint64(info.Size()); {
    case size == 0:
        idleZones++
    case size < zoneSizeBytes:
        partialZones++
    default:
        fullZones++
    }
}
```

**第三步·可回收计算**（对应 §3.2 的 SQL，按 `device_id` 限定、只统计 `status='committed'`
的内容账本）：

```sql
SELECT s.zone
FROM zone_content_segments s
JOIN zone_contents c ON c.id = s.content_id
WHERE c.device_id = ? AND c.status = 'committed'
GROUP BY s.zone
HAVING SUM(
  CASE WHEN EXISTS (
    SELECT 1 FROM files f WHERE f.content_id = c.id AND f.status = 'committed'
  ) THEN 1 ELSE 0 END
) = 0
```

`reclaimableZones` 取返回行数，`reclaimableBytes = reclaimableZones × device.ZoneSizeBytes`。

**代码落点：**

- `internal/zonewrite/zonewrite.go`：`activeDevice` 加 `DevicePath` 字段（如上）。
- 新增 `internal/zonewrite/usage.go`：`type ZoneUsageResult struct { DevicePath string;
  TotalZones, IdleZones, PartialZones, FullZones, ReclaimableZones int; ReclaimableBytes
  uint64 }`；`func (s *Service) ZoneUsage(ctx context.Context) (result ZoneUsageResult,
  available bool, err error)`，内部依次调用第一/二/三步，`available=false` 对应
  `findSingleActiveDevice` 返回 `ok=false`（这种情况不是 error，err 为 nil）。
- 新增 `internal/zonewrite/usage_test.go`：直接构造合成 `zone_contents`/
  `zone_content_segments` 行（和 `gc_test.go` 同一个思路），覆盖三类写入进度分类边界
  （0 字节/未写满/写满）和可回收判定（含"内容跨多个 zone、部分 zone 已死部分未死"这个
  和浅 GC 共享的边界场景）。
- `internal/httpapi/admin_handlers.go`：新增 `handleZoneUsage`，调用
  `s.ZoneWrite.ZoneUsage(ctx)`；`available=false` 时只编码 `{"available":false}`
  （单独一个匿名 struct，不是把 `zoneUsageResponse` 其它字段留空——对应 §4 决策 2
  "不是全零"），`available=true` 时编码完整 `zoneUsageResponse`。
- `internal/httpapi/server.go`：路由表新增 `GET /api/v1/admin/zones/usage`。
- 前端 `web-ui/src/api.ts`：新增判别联合类型 `ZoneUsage = { available: false } | {
  available: true; devicePath: string; totalZones: number; idleZones: number;
  partialZones: number; fullZones: number; reclaimableZones: number; reclaimableBytes:
  number }` 和 `getZoneUsage(): Promise<ZoneUsage>`。
- `web-ui/src/AdminDashboardPage.tsx`：按 §2/§3.1 已确认的原型接入真实数据——挂载和
  点击顶栏"刷新"时都并发触发 `loadZoneUsage()`（和 `load()` 互不等待，对应 §4 决策 1
  "不阻塞其它 KPI 卡片"）；`gcState` 变成 `success` 后再触发一次 `loadZoneUsage()`
  （对应 §2"回收后的联动"）。

## 6. 验收标准

1. `GET /api/v1/admin/zones/usage` 对存在唯一 `status=ok` 设备时返回该设备当前真实的
   zone 写入进度三分类（空闲/部分写入/已写满，三者之和等于总数）和可回收 zone 数/字节。
2. 零个或多个 `status=ok` 设备时返回 `200 {"available":false}`，不是 HTTP 错误。
3. 一个 zone 只要还有存活内容，就不计入可回收；一份内容跨多个 zone 时，只有真正没有
   剩余存活分段的 zone 才计入可回收——和浅 GC（切片 13）实际会回收的结果一致。
4. `GET /api/v1/admin/zones/usage` 本身是只读的：调用后账本没有变化、任何 zone 文件的
   物理大小都不会改变，之后真的跑一次浅 GC 仍然能正常回收。
5. `GET /api/v1/admin/zones/usage` 普通管理员权限即可，非管理员 `403`，未登录 `401`。
6. 黑盒：看板"Zone 用量 · 手动回收空间"合并卡片的四个子卡片区状态（加载中/扫描失败·
   可重试/暂无可用设备/正常展示）、点击"手动回收空间"后子卡片区自动重新扫描并刷新数字
   这条联动，都和 §2 已确认的原型一致。
7. `npm --prefix web-ui run build` 通过；真实构建产物截图确认渲染与本文档 §2 描述一致。

**自验证记录（2026-08-31）：**

1–5 由 Go 测试覆盖：`internal/zonewrite/usage_test.go` 新增 6 个用例
（`TestZoneUsageClassifiesWriteProgress`——验证三分类边界、
`TestZoneUsageReclaimsableForFullyDeadZone`、
`TestZoneUsageNotReclaimableWhenZoneHasLiveContent`、
`TestZoneUsageReclaimablePredictionMatchesGCAcrossZones`——复用切片 13 那个"内容跨
zone、其中一个 zone 因共享存活内容不能回收"的核心场景，额外断言预测结果和真正跑一次
`RunShallowGC` 的结果完全一致、`TestZoneUsageUnavailableWhenZeroActiveDevices`、
`TestZoneUsageUnavailableWhenMultipleActiveDevices`）；`internal/httpapi/
admin_handlers_test.go` 新增 3 个用例（`TestHandleZoneUsageRequiresAdmin`、
`TestHandleZoneUsageReflectsRealZoneState`——真实走 upload → drainQueue → delete →
GET zones/usage 全链路，含"GET 请求本身不触发回收，之后真的跑 GC 仍能回收到 1 个 zone"
的只读性回归、`TestHandleZoneUsageUnavailableWhenNoWritableDevice`——额外断言响应体
逐字节是 `{"available":false}`，不带其它字段）。全部针对 `config.json` 配置的真实
MySQL、`zvtest_` 前缀隔离表运行通过，物理操作只作用于测试用的合成 `t.TempDir()`
zonefs 挂载点，全程未接触真实 `/dev/sda` 或任何真实块设备。`go vet ./...`、
`env GOCACHE=/tmp/zonevault-go-build-cache go test ./...` 全量无回归（11 个包全部
通过）。

6、7 用真实构建产物验证：`npm --prefix web-ui run build` 产出真实 `internal/webui/dist`
（已提交）；用一个临时的、不进入提交的 Go 程序（`cmd/uiverify14`，已删除）起一个只服务
真实构建产物的 HTTP 服务，`/api/v1/*` 全部是硬编码假响应（不连 MySQL、不碰任何真实/
合成设备），`zones/usage`/`gc/run` 都故意加了几百毫秒延迟制造可截图的"加载中"/"回收中"
窗口，且 `gc/run` 调用后 `zones/usage` 的假数据会切换成"回收后"的数字（125/12003/
40152），验证前端真的用了回收后重新拉取的新数据而不是旧数字。用 Playwright(Chromium)
无头浏览器走完"初始加载→内容→点击回收→回收中→成功+子卡片重新加载中→数字刷新为回收后
新值→点顶部刷新联动重新加载"整条链路，逐步截图核对，和 `designs/zonevault/pages/
admin-dashboard.html` 已确认的原型完全吻合。验证完成后已删除临时程序
`cmd/uiverify14`、`build/uiverify14` 和截图。

**未覆盖**：黑盒验收标准 6、7 本身仍然是用户视角的最终确认——AI 的 UI 截图验证用的是
完全假响应的模拟后端，不是用户自己在真实浏览器里对着真实设备操作；真实 HM-SMR/ZBD
设备、`zonefs`、生产配置和 `config.json` 配置的正式数据库全程未被写入或执行任何
Reset/Truncate（`ZoneUsage` 本身设计上就是纯只读，见 §5）——CLAUDE.md §6 明确禁止 AI
对真实设备执行写入类操作，本切片"看板上显示的 zone 数字是否和真实设备状态吻合"这件
事，必须由你在真实设备上亲自验证。
