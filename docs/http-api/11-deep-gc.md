# 11. 深 GC 接口(`/api/v1/admin/gc/deep/*`)

切片 [17-deep-gc](../slices/17-deep-gc.md)。前缀延续 §5 的 `/api/v1/admin/` 分组,和 §9
浅 GC 同一个 `/gc/` 命名空间下新增两个接口。**两者都要求 `requireSuperAdmin`**(401
`NOT_AUTHENTICATED`/403 `ACCOUNT_DISABLED`/403 `FORBIDDEN`,后者消息统一为"只有超级
管理员能执行此操作")。

深 GC 弥补浅 GC"zone 里只要还剩一份存活内容就永远回收不了"的局限:管理员先按存活率
阈值查询有多少个已写满(`full`)的 zone 低于这个阈值(候选),再指定本次执行数量,同步
把选中 zone 里仍然存活的段搬到别处腾空后 Reset。切片
[18-orphan-zone-reclaim](../slices/18-orphan-zone-reclaim.md)起,候选池还包含任何存在
"孤儿字节"(zone 真实物理大小超过 DB 已知最高水位,不管是否已写满)的 zone,不受
`threshold` 限制、无条件候选——管理员对此无感,查询/执行接口的请求响应形状不变。

### 11.1 `GET /api/v1/admin/gc/deep/candidates`

只读查询:给定存活率阈值,返回符合条件的候选 zone 数量和预计释放空间。不获取写入/GC
用的全局锁(和 §10 Zone 用量同一个"纯展示,不值得排队等一次真实写入"的理由)。

查询参数:

| 参数 | 说明 |
| :--- | :--- |
| `threshold` | 必填,1–99 之间的整数百分比。候选 = 已写满且"现存存活字节 ÷ zone 容量"严格低于这个阈值的 zone,**并集**任何存在孤儿字节的 zone(不受这个阈值限制,见 [18-orphan-zone-reclaim](../slices/18-orphan-zone-reclaim.md)) |

成功响应 `200`,两种形状:

```json
{ "available": true, "candidateZones": 340, "estimatedBytes": 91268055040 }
```

```json
{ "available": false }
```

`available=false` 对应零个或多个 `status=ok` 已登记设备,是正常空态(和 §10 同一个语义),
不是错误,响应体只有这一个字段。`estimatedBytes = candidateZones × devices.zone_size_bytes`,
和 §9.1 `bytesReclaimed`/§10.1 `reclaimableBytes` 同一个口径:回收拿回的是整个 zone 的
容量。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_THRESHOLD` | `threshold` 缺失、不是整数,或不在 1–99 范围内 |
| 401 | `NOT_AUTHENTICATED` | 未登录/会话失效 |
| 403 | `FORBIDDEN` | 已登录但不是超级管理员 |
| 500 | `INTERNAL_ERROR` | 设备扫描或数据库查询失败 |

### 11.2 `POST /api/v1/admin/gc/deep/run`

执行一次深度回收:给定存活率阈值和本次执行数量,同步跑完账本清理→重新计算候选池→
逐个迁移的三步算法,返回执行结果。响应体自切片
[45-gc-execution-progress](../slices/45-gc-execution-progress.md)起从一次性 JSON 改成
分块 NDJSON 流,边执行边下发进度,和 §9.1 浅 GC 同一套机制。

请求体:

```json
{ "threshold": 50, "count": 20 }
```

`threshold` 规则同 §11.1;`count` 必填,≥1 的整数,不设上限——耗时由管理员通过这个数字
自己控制,超过实际候选数不是错误,按实际候选数处理。

**本次实际要处理的候选数量为 0 时**(候选池为空,或还没进入第 3 步就已经确定没有候选
需要处理),走一次性 JSON,响应形状和切片 45 之前完全一样,`Content-Type:
application/json`:

```json
{ "reclaimed": 0, "bytesReclaimed": 0, "failed": false }
```

**实际要处理的数量大于 0 时**,响应变成 `200` + `Content-Type: application/x-ndjson`
的分块流,每行一个 JSON 对象、`\n` 分隔:

- `{ "type": "progress", "done": 0, "total": 20 }` —— `total` 是服务端算出的实际处理
  数量(`min(count, 候选池大小)`,可能比请求里的 `count` 小,调用方要以这里报的
  `total` 为准),第一条 `done:0` 建立分母之后每处理完一个候选 zone(不管是否真的被
  物理 Reset)再来一条,`done` 递增。深 GC 不需要浅 GC 那种"scanning"不确定态——
  `count` 是管理员自己填的,一开始就知道分母。
- 终止行,只出现一次,永远是最后一行,字段和上面的一次性 JSON 形状完全一样:
  - 成功:`{ "type": "result", "reclaimed": 20, "bytesReclaimed": 5368709120, "failed": false }`
  - 中途失败(`reclaimed`/`bytesReclaimed` 是已经成功的部分,不整体回滚):
    `{ "type": "result", "reclaimed": 12, "bytesReclaimed": 3221225472, "failed": true, "failedAtIndex": 13, "errorMessage": "…" }`

`failedAtIndex`(候选池排序后第几个,1-based——孤儿 zone 分组排最前面,组内以及非孤儿候选
内部都按存活字节升序,见 [18-orphan-zone-reclaim](../slices/18-orphan-zone-reclaim.md)
§3.1)/`errorMessage` 只在
`failed=true` 时下发(`omitempty`);`errorMessage` 截断到 2000 字节,和 §6.7 格式化接口
`FORMAT_FAILED` 同一个先例。深 GC 一旦进入第 3 步的处理循环,中途失败也只通过终止行的
`failed`/`failedAtIndex`/`errorMessage` 表达,不需要单独的 `"error"` type(和 §9.1
浅 GC 的区别——deep GC 从切片 17 起就没有"失败整体报 500"这条先例)。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_THRESHOLD` | 同 §11.1 |
| 400 | `INVALID_COUNT` | `count` 缺失、不是整数,或小于 1 |
| 401 | `NOT_AUTHENTICATED` | 未登录/会话失效 |
| 403 | `FORBIDDEN` | 已登录但不是超级管理员 |
| 409 | `NO_WRITABLE_DEVICE` | 零个或多个 `status=ok` 已登记设备——这一步之前(还没开始处理任何候选 zone)的前置检查 |
| 409 | `GC_ALREADY_RUNNING` | 已经有一个浅/深 GC 在执行中,同 §9.1(2026-09-13 补充) |
| 500 | `INTERNAL_ERROR` | 账本清理或候选池计算阶段的数据库错误,同样发生在真实处理任何候选 zone 之前 |

**一旦流式响应已经开始(已经写出过第一行进度),响应恒为 `200`**——只有在这之前的
失败才会体现为 400/401/403/409/500。

[返回HTTP API 目录](../HTTP_API.md)

GC 在开始流式响应或修改存储前检查全库存活引用（活动文件、回收站、跨用户引用）。缺少账本或设备身份返回 HTTP 409 `GC_UNSAFE_CONTENT_IDENTITY`，需先人工核对历史映射；数据库校验失败返回 HTTP 500 `GC_INTEGRITY_CHECK_FAILED`。深 GC 候选查询也使用上述错误。两种失败均不清账、不迁移、不 Reset，不自动猜测或修复历史设备归属。
