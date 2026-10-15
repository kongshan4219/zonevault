# 切片 45：GC 执行进度条

状态：原切片验收通过，已合并 `main`；前端安全修复的 [AI 浏览器复验](../engineering/browser-verification.md#文件列表分享与-gc-回归)已完成，用户已接受本轮验证结果并批准合并。

手动 GC 通过当前 HTTP 请求流式报告阶段进度，浅 GC 与深 GC 互斥。

## 1. 设计依据

浅 GC 和深 GC 使用 NDJSON 响应流，按处理完的 zone 报告进度；不维护异步任务表、任务 ID
或前端轮询。仅改等待动画无法表达真实进度，异步任务方案则会增加调度、持久状态和重连复杂度，
因此未采用。

进度跟随当前响应流。开始设备操作后，浏览器断线不会取消执行；前端只能进入结果未知态，
不能把断线显示为失败或已停止。重新连接只通过用量接口判断是否仍有 GC 在执行，不恢复历史进度。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/admin/dashboard.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

**前端状态（`web-ui/src/pages/admin/AdminDashboardPage.tsx`）：**

浅 GC：沿用现有 `GcState`（`"idle"|"running"|"success"|"empty"|"error"`），新增一个值
`"unknown"`（连接中断，无法确认结果，和"error"区分开）。新增：

| 状态 | 类型 | 说明 |
| :--- | :--- | :--- |
| `gcProgress` | `{ phase: "scanning"\|"progress"\|"stopped"; done: number; total: number } \| null` | `running` 期间：先 `scanning`（总数未知），拿到 `touched` zone 总数后切到 `progress`；中途失败定格为 `stopped`（不清空 done/total）；成功/无可回收/断线时清空为 `null` |

深 GC：沿用现有 `DeepGcRunState`（`"idle"|"running"|"success"|"partial"|"error"`），同样
新增 `"unknown"`。新增：

| 状态 | 类型 | 说明 |
| :--- | :--- | :--- |
| `deepGcProgress` | `{ done: number; total: number; stopped: boolean } \| null` | `total` 来自执行流的第一条 `progress` 事件（服务端算出的实际候选数，可能比管理员填的"本次执行数量"小），不是提前从请求参数假设；`running` 一开始是 `null`，第一条事件到达才出现；`partial` 定格为 `stopped:true`；`success`/前置失败/断线时清空为 `null` |

**后端状态（`internal/zonewrite`）：**`RunShallowGC`/`RunDeepGC` 各新增一个进度回调参数
`onProgress func(done, total int)`，nil 安全（不关心进度的调用方——现有全部测试——传
`nil` 即可）。触发时机见 §4。循环本身逻辑不变，不引入任何新的持久化状态。

**并发约束。** 浅 GC 与深 GC 共用执行标记，第二个请求立即返回冲突；不能只依赖会排队等待的全局写锁。

用户明确的取舍：不需要重新连接后看到具体进度（"不需要具体的进度，只要知道有 GC 正在
进行，禁止再次发起执行请求"），只需要一个轻量的"是否已经有一个在跑"标记，用来阻止重复
点击，不引入完整的任务状态查询/进度重连机制。

新增：

| 状态 | 位置 | 说明 |
| :--- | :--- | :--- |
| `gcRunning` | `internal/zonewrite.Service`（`atomic.Bool`） | 浅/深 GC 共用同一个标记，不区分种类；`RunShallowGC`/`RunDeepGC` 在抢 `s.mu` **之前**先做一次 `CompareAndSwap(false,true)`，抢不到立刻返回 `ErrGCAlreadyRunning`，不会挂起等锁 |
| `otherGcRunning` | `AdminDashboardPage.tsx`（派生值，非独立 state） | 由最近一次 `getZoneUsage()` 快照的 `gcInProgress` 字段推出；和这个标签页自己的 `gcState`/`deepGcRunState === "running"` 是两回事，两个执行按钮的 `disabled` 是两者的"或" |

## 4. 接口

当前接口契约：[9. 浅 GC 接口(`/api/v1/admin/gc/run`)](../http-api/09-shallow-gc.md)、[10. Zone 用量接口(`/api/v1/admin/zones/usage`)](../http-api/10-zone-usage.md)、[11. 深 GC 接口(`/api/v1/admin/gc/deep/*`)](../http-api/11-deep-gc.md)。

## 5. 数据

当前表结构：[`zone_contents`](../schema/zone_contents.md)。迁移约定见[结构变更](../schema/changes.md)。

## 6. 维护约束与验证边界

- 终止事件中的合法零值（例如 `zonesReclaimed: 0`、`failed: false`）必须显式序列化。
- 开始设备操作后不因浏览器断线取消执行；响应头丢失、提前 EOF、读取异常或不可解析的响应内容都表示前端未知，不能假定 GC 已停止。
- 收到明确终止事件后立即采用该结果，不继续等待 EOF；最后一行无换行也能识别。浅 GC 的错误终止事件和深 GC 的失败结果保持失败分类，不被转换为未知。
- 执行结束或断流后重新查询用量；用量仍在加载、查询失败或服务端报告 GC 正在执行时禁止再次执行。浅、深 GC 共用前端同步提交锁，旧用量响应和卸载后的回调不能解除保护。
- 浅/深 GC 共享并发标记，冲突立即 `409 GC_ALREADY_RUNNING`，所有退出路径都必须释放标记。
- [切片 53](53-web-archive-download/technical-design.md#2-清单内容与并发)加入打包读取保护：
  GC 等待当前文件读取时已经计入 `gcRunning`，继续沿用总数未知的等待态；获得读取独占保护后
  再取全局写锁，等待读取期间不占住写入锁。不增加自动 GC 或新的进度接口。
- 当前安全修复的自动化与合成 API 浏览器证据覆盖断流未知态、用量加载/失败/旧响应保护及禁止重复执行；
  这些证据不代替用户黑盒验收，也不证明真实设备 GC 全程经过网络流到浏览器。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
