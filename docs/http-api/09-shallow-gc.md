# 9. 浅 GC 接口(`/api/v1/admin/gc/run`)

切片 [13-shallow-gc](../slices/13-shallow-gc.md)。前缀延续 §5 的 `/api/v1/admin/` 分组,
鉴权是 `requireSuperAdmin`(401 `NOT_AUTHENTICATED`/403 `ACCOUNT_DISABLED`/403
`FORBIDDEN`)——切片
[17-deep-gc](../slices/17-deep-gc.md) §1 决策 6 把浅 GC 和深 GC 统一收紧到唯一超级管理员
才能执行:两者都是真实设备写入/擦除类操作,不再按"浅 GC 只处理已确认没有存活引用的内容,
风险更低"区分鉴权档位。

### 9.1 `POST /api/v1/admin/gc/run`

管理员手动触发一次浅 GC:一个 zone 里涉及的全部内容都已经没有任何存活 `files` 引用时,
才对整个 zone 执行 Reset(物理 `truncate` 到 0);只要 zone 里还有一份存活内容,这个
zone 本轮不被回收。无请求体,执行仍是一次同步阻塞调用,但响应体自切片
[45-gc-execution-progress](../slices/45-gc-execution-progress.md)起从一次性 JSON 改成
分块 NDJSON 流，边执行边下发进度。执行仍在当前 handler 内完成，不创建可查询的
异步任务或任务 ID；但 handler 使用 `context.WithoutCancel`，客户端断线或取消请求不会中止
已经开始的 GC。未收到终止事件时只能认定结果未知，应通过 Zone 用量接口确认运行状态；
用量查询不能恢复历史进度，也不能据此确定本次 GC 的最终结果；不能把连接结束视为设备操作结束。

**没有 zone 需要处理时**(死内容清理完之后没有触及任何 zone),走一次性 JSON,响应形状
和切片 45 之前完全一样,`Content-Type: application/json`:

```json
{ "zonesReclaimed": 0, "bytesReclaimed": 0 }
```

**有 zone 需要处理时**,响应变成 `200` + `Content-Type: application/x-ndjson` 的分块
流,每行一个 JSON 对象、`\n` 分隔,依次是:

- `{ "type": "scanning" }` —— 清理死内容阶段,touched zone 总数还未知,只出现一次,
  最先。
- `{ "type": "progress", "done": 0, "total": 3 }` —— touched zone 总数确定后的第一条
  (`done` 从 0 开始建立分母),之后每处理完一个 zone(不管是否真的被物理 Reset)再来
  一条,`done` 递增。
- 终止行,只出现一次,永远是最后一行:
  - 成功:`{ "type": "result", "zonesReclaimed": 3, "bytesReclaimed": 805306368 }`
    (字段含义同上面的一次性 JSON 形状)。
  - 中途失败:`{ "type": "error", "code": "GC_FAILED", "message": "…", "zonesReclaimed": 1, "bytesReclaimed": 268435456 }`
    —— `zonesReclaimed`/`bytesReclaimed` 是失败前已经真实回收的部分,不整体回滚;
    `message` 截断到 2000 字节的错误原文。

**一旦流式响应已经开始(已经写出过第一行),HTTP 状态码就锁定在 200**,下表的
409/500 只会出现在流式模式开始之前(等价于走上面"没有 zone 需要处理"一次性 JSON
路径之前的同一批前置检查):

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 409 | `NO_WRITABLE_DEVICE` | 零个或多个 `status=ok` 已登记设备,不区分具体是哪种 |
| 409 | `GC_ALREADY_RUNNING` | 已经有一个浅/深 GC 在执行中(不区分种类),2026-09-13 补充:进程内一个 `atomic.Bool` 标记,抢不到立刻返回,不会排队等锁 |
| 500 | `INTERNAL_ERROR` | 账本清理阶段的数据库错误,发生在真实处理任何 zone 之前 |

物理 Reset 某个 zone 失败(真实设备 I/O 错误等)不再体现为 HTTP 500——这一步已经在
流式模式里,通过上面终止行的 `{ "type": "error", "code": "GC_FAILED", … }` 表达。

[返回HTTP API 目录](../HTTP_API.md)

GC 在开始流式响应或修改存储前检查全库存活引用（活动文件、回收站、跨用户引用）。缺少账本或设备身份返回 HTTP 409 `GC_UNSAFE_CONTENT_IDENTITY`，需先人工核对历史映射；数据库校验失败返回 HTTP 500 `GC_INTEGRITY_CHECK_FAILED`。深 GC 候选查询也使用上述错误。两种失败均不清账、不迁移、不 Reset，不自动猜测或修复历史设备归属。
