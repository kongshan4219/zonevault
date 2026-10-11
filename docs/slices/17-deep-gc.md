# 切片 17：深 GC

状态：原切片验收通过，已合并 `main`；本轮安全修复完成云端模拟回归，待用户黑盒验收。

管理员按存活率筛选 zone，搬移存活内容后回收原 zone。

## 1. 设计依据

部分存活的 zone 无法直接 Reset；深 GC 将存活段迁走，才能释放原 zone。
管理员先按存活率阈值查询候选，再限制执行数量；默认阈值 50%。迁移段不再拆分，
避免改写 `segment_order`，迁移分配复用顺序扫描，跳过源区、满区和剩余空间不足的 zone。浅/深 GC 均要求超级管理员。
进度、断线与互斥遵守[切片 45](45-gc-execution-progress.md)。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/admin/dashboard.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

### 3.1 前端状态

查询候选与执行分开；改变阈值使旧候选结果失效。执行中通过 NDJSON 展示进度，见[切片 45](45-gc-execution-progress.md)。

### 3.2 存活率

以设备 `zoneSizeBytes` 为分母，存活段真实字节为分子；文件与回收站中的引用都算存活。
候选主要来自已满 zone，另包含[孤儿 zone](18-orphan-zone-reclaim.md)；纯只读查询不 Reset。

### 3.3 候选结果

阈值、候选数量与可迁移/回收量以[深 GC 接口](../http-api/11-deep-gc.md)为准。

### 3.4 执行顺序

先取得[内容读取独占保护](53-web-archive-download/technical-design.md#2-清单内容与并发)，再取全局写锁。
全局写锁内先清理死账本及已空 touched zone，再重算候选 → 为存活段寻找完整目标区间并写入 → 更新段的位置 →
确认原 zone 不再被段引用后 Reset。失败时保留可读取的既有位置，不能先 Reset 再提交位置。

### 3.5 结果与停止

流式终止事件报告实际搬移与回收量，空间不足等提前停止与错误不能冒充全部完成。

### 3.6 设备

执行重新解析唯一可写设备，不依赖候选查询时缓存的挂载状态。

## 4. 接口

当前接口契约：[11. 深 GC 接口(`/api/v1/admin/gc/deep/*`)](../http-api/11-deep-gc.md)。

原章节编号对应的内容统一在以上契约中维护：

- §4.1：`GET /api/v1/admin/gc/deep/candidates?threshold=50`
- §4.2：`POST /api/v1/admin/gc/deep/run`
- §4.3：连带影响：浅 GC 接口鉴权提升（本节不改写 HTTP_API.md 正文）

## 5. 数据

### 5.1 执行与一致性

实现位于 `internal/zonewrite/deepgc.go`，段表记录更新前，旧字节仍是恢复依据。物理写入与 SQL
不是一个可原子回滚的事务；未入账的物理占用由孤儿检测和后续手动 GC 处理。

### 5.2 迁移分配

`allocateContiguousSegment` 为一段寻找完整可用区间，不拆分段；显式排除当前迁移源，不依赖源已满的假设。满区、未对齐或剩余空间不足的 zone 也被跳过。
无外部目标时报告失败、保留旧段位置与源字节，不追加到源来掩盖孤儿尾部。

### 5.3 只读扫描

复用用量扫描获得 full/touched zone，取账本引用交集；详见[切片 14](14-zone-usage.md)、[18](18-orphan-zone-reclaim.md)。

### 5.4 HTTP

权限、候选与 NDJSON 事件见[深 GC 接口](../http-api/11-deep-gc.md)。

### 5.5 前端

状态与按钮互斥见[切片 45](45-gc-execution-progress.md)。

### 5.6 回归

覆盖候选重新计算、跨段内容读回、部分孤儿源的有/无外部目标、空间不足、Reset 失败、并发互斥和断线后的执行生命周期。
新增回归仅使用独立 SQLite 与合成 zone，未操作真实设备。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)

执行 GC 前先检查全库存活内容的账本及设备身份，缺失或查询失败均拒绝清账、迁移和 Reset；历史断链库的人工核对边界见[设备 schema](../schema/devices.md)。候选查询同样拒绝不完整身份，执行时重新校验。
