# 10. Zone 用量接口(`/api/v1/admin/zones/usage`)

切片 [14-zone-usage](../slices/14-zone-usage.md)。前缀延续 §5 的 `/api/v1/admin/` 分组,
鉴权 `requireAdmin`(401 `NOT_AUTHENTICATED`/403 `ACCOUNT_DISABLED`/403 `FORBIDDEN`)
——纯只读展示接口,风险低于浅 GC,不要求超级管理员。

### 10.1 `GET /api/v1/admin/zones/usage`

唯一可写设备当前的 zone 用量只读快照:现场扫描 `<mountPoint>/seq/`(不含
`<mountPoint>/cnv/`)每个 zone 文件的真实大小算出写入进度三分类,外加一条纯 SQL 查询
预测"如果现在跑一次浅 GC 会回收哪些 zone"。不做任何设备 I/O 之外的写操作,不获取写入/
GC 用的全局锁。无请求体,无查询参数。

成功响应 `200`,两种形状:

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
  "invalidBytes": 48978542592,
  "gcInProgress": false
}
```

```json
{ "available": false, "gcInProgress": false }
```

`gcInProgress`(切片 [45-gc-execution-progress](../slices/45-gc-execution-progress.md)
2026-09-13 补充)是"现在有没有一个浅/深 GC 在执行中",和 `available` 是两件独立的事,
两种响应形状都带这一个字段——直接读进程内存里的原子标记,不做设备/数据库 I/O,不受
`available=false` 影响。前端据此把 §9.1/§11.2 的两个执行按钮都禁用,防止在另一个页面
发起的 GC 还没跑完时重复发起(§9.1/§11.2 的 `409 GC_ALREADY_RUNNING` 是服务端兜底)。

`available=false` 对应零个或多个 `status=ok` 已登记设备,是正常空态,不是错误,`200`
状态码,除 `gcInProgress` 外不下发其它字段(不是全零)。`available=true` 时:
`idleZones + partialZones + fullZones = totalZones`,`totalZones` 只统计
`<mountPoint>/seq/` 下的 zone 文件,比设备登记时的 `devices.nr_zones` 通常少 1(`mkzonefs`
默认排除末尾不完整的 runt zone)且不含 `cnv/` 目录的 conventional zone。`devicePath` 是
`storage.CheckDeviceStatus` 现场探测出的当前路径,和 §6.3 `GET /admin/devices` 的既有
惯例一致。`reclaimableBytes = reclaimableZones × devices.zone_size_bytes`,和 §9.1
`bytesReclaimed` 同一个口径。

`invalidZones`/`invalidBytes`(切片
[32-zone-invalid-data-visibility](../slices/32-zone-invalid-data-visibility.md))是字节
精确统计的无效数据:`invalidZones` 是至少存在一段死内容(`zone_content_segments` 对应
的 `zone_contents` 已经没有任何存活 `files` 引用,不含回收站中的文件)的 zone 数,不要求
整 zone 都死;`invalidBytes` 是这些死内容段的 `length` 总和。`reclaimableZones` 是
`invalidZones` 的子集——一个整 zone 都死透的 zone 必然也计入 `invalidZones`/
`invalidBytes`,**两者不可相加**。`invalidBytes` 不代表"现在能立刻收回多少物理空间":
只有 `reclaimableZones` 对应的整 zone 部分可以通过 §9.1 手动回收拿回;混在存活 zone
里的死字节要等深 GC(§11)把存活内容搬走后才能真正回收物理空间。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 500 | `INTERNAL_ERROR` | `<mountPoint>/seq/` 扫描失败(设备在两次检查之间被拔出/卸载等竞态)、数据库查询失败等服务端内部错误 |

[返回HTTP API 目录](../HTTP_API.md)
