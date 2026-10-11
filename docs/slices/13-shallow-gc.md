# 切片 13：浅 GC

状态：验收通过，已合并 `main`。

管理员手动清理死内容账本，再回收已无存活引用的整 zone。

## 1. 设计依据

| 原决策号 | 当前约束与理由 |
| :--- | :--- |
| 1 | 浅 GC 只回收无存活引用的整 zone；部分存活的压缩搬移交给[深 GC](17-deep-gc.md) |
| 2 | 先删除死内容账本，再检查并 Reset 不再被引用的 zone；不让已删除内容重新复活 |
| 3 | 只由管理员手动触发，不加自动或定时 GC；真实空间抹除由人决定 |
| 4–5 | 复用唯一可写设备检查及全局写锁，和分配/写入串行 |
| 6 | 操作放在管理员看板；当前由超级管理员执行，和深 GC 权限一致 |

存活引用包括文件树和回收站；孤儿 zone 见[切片 18](18-orphan-zone-reclaim.md)，进度与互斥见[切片 45](45-gc-execution-progress.md)。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/admin/dashboard.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

### 3.1 前端状态

页面结果保存在当前会话中，不跨刷新持久化。正常、执行中、成功、无可回收、错误与断线未知态
统一见[GC 进度与互斥](45-gc-execution-progress.md#3-字段与状态)。

### 3.2 执行状态

保持同一请求执行，先删除死内容账本，再回收没有任何段引用的 touched zone。单 zone Reset
失败立即停止，已经完成的回收不整体回滚；当前响应为 NDJSON 进度流，终止事件携带实际回收量。
执行开始后浏览器断线不会取消设备操作，浅/深 GC 同时只允许一个。
清账本前先取得[内容读取独占保护](53-web-archive-download/technical-design.md#2-清单内容与并发)，
再取得全局写锁；等待读取结束期间不占用写入锁，仍计入 GC 执行中。

## 4. 接口

当前接口契约：[9. 浅 GC 接口(`/api/v1/admin/gc/run`)](../http-api/09-shallow-gc.md)。

## 5. 数据

当前表结构：[`zone_contents`](../schema/zone_contents.md)、[`zone_content_segments`](../schema/zone_content_segments.md)。迁移约定见[结构变更](../schema/changes.md)。

## 6. 验收标准

回归覆盖引用仍存活、不含文件但仍在回收站、孤儿 zone、部分 Reset 失败、权限和并发互斥。
真实 Reset 与合成目录测试分别说明验证范围。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)

清账及 Reset 前检查全库存活引用的账本与设备身份，缺失或数据库查询失败均拒绝执行；旧版本删除身份的人工核对边界见[设备 schema](../schema/devices.md)。
