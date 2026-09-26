# 切片 32：Zone 无效数据可见性

状态：验收通过，已合并 `main`。

区分整 zone 可回收容量与 zone 内的无效内容字节数。

## 1. 设计依据

Zone 用量同时展示无效字节及涉及的 zone 数，帮助管理员识别仍混有存活内容、尚不能整区
回收的空间。统计直接出现在既有用量卡片中，不要求先查询深 GC 候选。

无效内容按 `ContentIDsInUse()` 判断，存活文件和回收站均算引用。`invalidBytes` 是已提交
死内容的段长度之和；`reclaimableBytes` 则按可整区回收的 zone 数乘 zone 大小估算。
两者不能相加，也不能把无效字节理解为立即可用空间。混合 zone 要先搬走活段才能 Reset。

没有采用深 GC 候选估算代替无效统计：前者受阈值和候选条件影响，且是整区容量，不能表达
当前全部死内容的精确字节数。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/admin/dashboard.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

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

### 3.2 计算实现

`internal/zonewrite/usage.go` 的 `zoneReclaimStats` 在同一次内容与分段查询中计算
`reclaimableZones`、`invalidZones`、`invalidBytes`，结合文件树与回收站引用判定存活性，
不为三个指标分别重复查询。

## 4. 接口

当前接口契约：[10. Zone 用量接口(`/api/v1/admin/zones/usage`)](../http-api/10-zone-usage.md)。

## 5. 数据

当前表结构：[`zone_content_segments`](../schema/zone_content_segments.md)。迁移约定见[结构变更](../schema/changes.md)。

原章节编号对应的内容统一在以上契约中维护：

- §5.1：Schema
- §5.2：代码落点
- §5.3：测试范围

## 6. 维护约束与验证边界

回收站仍持有内容引用，不能把“已移入回收站”统计为可回收死内容。真实环境黑盒验收已由用户确认。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
