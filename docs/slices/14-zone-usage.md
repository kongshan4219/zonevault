# 切片 14：Zone 用量卡片

状态：可行性与技术方案已确认，进入原型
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
