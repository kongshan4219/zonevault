# 切片 18：孤儿 zone 回收

状态：验收通过，已合并 `main`。

把存在物理占用、却没有内容账本记录的孤儿 zone 纳入手动回收。

## 1. 设计依据

账本先于物理空间清理、崩溃或写入失败会留下数据库不再认识的尾部字节。逐 zone 比较物理大小与
账本高水位，才能把对齐填充和真正孤儿区分开；聚合逻辑文件大小无法完成这个判断。

孤儿 zone 进入既有深 GC 候选，不新增管理入口。它们不受存活率阈值限制，并排在普通低存活率
候选之前；各组按存活字节升序、zone 编号稳定排序。混合活段与孤儿尾部时，先迁活段再 Reset。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/admin/dashboard.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。


## 3. 字段与状态

不新增前端状态、不新增状态机，沿用切片 17 §3.1 的 `DeepGcCandidateState`/`DeepGcRunState`
原样。

### 3.1 候选池计算（相对切片 17 §3.2 的扩展，替换而非新增查询）

查询内容与分段账本后，在 Go 中结合 `files.ContentIDsInUse()`（文件树与回收站引用）聚合：

- `live_bytes`：已 committed 且仍被引用的段长度之和。
- `high_water`：所有段的 `MAX(offset + length)`，不按状态或存活性过滤。

`live_bytes` 口径不变（只数已提交且仍有存活引用的段），驱动原有"已写满、低存活率"候选；
`high_water` 刻意不加 `status`/存活性过滤——只要 DB 里存在任何一行 segment 落在这个偏移
范围，这段物理空间就"被认领过"，不算孤儿：哪怕内容已逻辑死亡但账本还没清理（那是"低存活率"
概念在管，不是"孤儿"概念），哪怕是正在写入中途的 `pending` 行（候选查询接口不加锁，可能
撞上正在写的 zone，这样处理不会把"正常写入中"误判成孤儿，和只读快照的容忍边界一致）。

对设备上每个非空闲 zone（`scanZoneWriteProgress` 扫出的 `partialZones ∪ fullZones`，见
§5.1）：

```
expected  = alignUp(high_water[zone], alignment)   // zone 没有任何 segment 行时 high_water=0
hasOrphan = physicalSize[zone] > expected
isFullLow = zone ∈ fullZones && live_bytes[zone]*100 < threshold*zoneSizeBytes
候选      = hasOrphan || isFullLow
```

排序：`hasOrphan` 分组在前（决策 5），组内按 `live_bytes` 升序；`hasOrphan=false` 的候选
（即原有"已写满低存活率"）排在后面，同样按 `live_bytes` 升序；存活字节相同时按 zone 编号
稳定排序（沿用切片 17 既有 tie-break）。

`estimatedBytes` 口径不变：候选数 × `zoneSizeBytes`（回收拿回的是整个 zone 的容量，和之前
一致，与候选是不是孤儿无关）。

### 3.2 执行阶段

`RunDeepGC` 第 3 步的 `migrateZoneSegments`（搬走 DB 认识的活段）+ `zoneIsEmpty` +
`resetZone` 组合不需要任何代码改动就能正确处理孤儿候选：孤儿 zone 要么零活段（直接判定
已空、Reset），要么有活段但同时有孤儿尾部（活段搬完之后，不管物理上还剩多少孤儿字节，
Reset 时一并清零）。第 1 步的账本清理（`reclaimDeadContentLedger`）和随后的
`touched`→`zoneIsEmpty`→`resetZone` 收尾逻辑（切片 17 验收后修复的那部分）原样保留。


## 4. 接口

当前接口契约：[9. 浅 GC 接口(`/api/v1/admin/gc/run`)](../http-api/09-shallow-gc.md)、[11. 深 GC 接口(`/api/v1/admin/gc/deep/*`)](../http-api/11-deep-gc.md)。


## 5. 数据

**零 schema 改动**，复用 [SCHEMA.md §3.4/3.6/3.7/3.8](../SCHEMA.md)
`devices`/`files`/`zone_contents`/`zone_content_segments` 四张表现有列，不新增列、不新增
表、不写 migration 文件。

### 5.1 `internal/zonewrite/usage.go`

`scanZoneWriteProgress` 返回完整和部分写入的 zone 编号；用量显示取集合长度，孤儿检测
遍历两个集合，不能只看已写满 zone。

### 5.2 `internal/zonewrite/deepgc.go`

`deepGCCandidateZones` 在 Go 中聚合账本高水位和存活字节，候选规则及排序见 §3.1。
对齐边界复用 `seqWriteAlignment()` / `alignUp`，不另设常量。

### 5.3 测试

回归覆盖部分写入的零存活孤儿、活段与孤儿尾部混合、孤儿不受阈值限制、候选分组和稳定排序。
测试使用合成设备；真实环境操作按 [AGENTS.md §6](../../AGENTS.md#6-真实环境安全)的设备授权与边界执行。

## 6. 维护约束与验证边界

孤儿 zone 的识别依赖实时物理占用与账本差异。管理员从既有浅/深 GC 面板回收，不能让后台自动触发 Reset。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
