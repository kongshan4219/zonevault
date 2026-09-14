# 切片 45：GC 执行进度条

状态：验收通过，已合并 `main`（`992862d`）。全量 `internal/httpapi` 包测试受宿主机
内存压力影响两次未能跑完（非代码问题，窄范围测试全绿），用户在知悉这一点后确认验收，
详见 §6。
分支：`feature/slice-45-gc-execution-progress`（已删除；提交 `28b1bf7` 实现、`0742a95`
修复断线取消 context 导致执行提前中断、`4ee5a4c` 禁止并发发起 GC）

## 1. 可行性

**解决的问题。** 浅 GC（[13-shallow-gc](13-shallow-gc.md)）和深 GC（[17-deep-gc](17-deep-gc.md)）
的执行按钮点下去之后，管理员只能看到一个转圈的按钮和一行不会变化的静态提示（深 GC 是
"正在搬移存活数据，请勿关闭页面…"），完全不知道这次执行处理到第几个 zone、还要多久。
用户直接要求做"GC 执行进度条"。

**这直接重新拿出切片 17 的一个决策讨论。** [17-deep-gc](17-deep-gc.md) §1 决策 1 当时
明确否掉了"执行进度条"：候选池/存活字节总量不可预测，批量迁移单次请求耗时不可控，
"需要引入异步执行+前端轮询才安全"，而管理员可以通过自己填的"执行数量"控制单次请求的
耗时，选择了同步返回、不做进度条。同一份文档"本轮不做"一节也明确写了"执行进度条…不做
异步轮询"。这次请求的关键不在于"是否要进度条"，而在于能不能不引入异步任务/轮询就做到
真实进度——如果能，原来否掉"执行进度条"的理由（不想要异步轮询的复杂度和真实设备操作的
不确定中断态）并不构成阻碍。

**技术方案对比：**

- **方案 A（选定）：把两个执行接口的响应从一次性 JSON 改成分块 NDJSON 流**，复用
  `RunShallowGC`/`RunDeepGC` 内部已经存在的逐 zone 循环（`gc.go` 的 `touched` zone 复位
  循环、`deepgc.go` 第 3 步的候选迁移循环），每处理完一个 zone 就往响应流写一行进度。
  不新增任何持久化状态、任务表或后台协程——请求的生命周期就是这次 GC 执行的生命周期，
  和切片 17 当时"不想要异步执行+轮询"的顾虑不冲突：没有轮询，也没有独立于请求之外的
  任务状态需要管理。
- **方案 B：异步任务 + 轮询**——`POST` 立即返回 `jobId`，前端定时 `GET /status` 查询。
  这正是切片 17 当时明确否掉的方案：需要新增任务注册表/状态管理，还要处理"页面关闭/
  管理员重复点击"等新边界情况，在"Zone Reset 是真实抹除设备数据"这个安全敏感操作上
  引入更大的状态面，风险更高。
- **方案 C：保持同步返回，只优化前端等待体验**（不确定态动画/计时文案，纯前端改动）。
  零风险零改动，但不是真的进度条，只是更好看的等待提示，达不到"进度条"的本意。

选了方案 A。

**项目边界。** 仍在第 1 节"本地 Web 存储管理系统"边界内，不引入新依赖、不新增管理入口，
不新增数据库表。

**结论：做，走方案 A。** 字段/接口/数据设计见 §3～§5，已经过用户确认，进入实现。

## 2. 原型

沿用 `designs/zonevault/pages/admin/dashboard.html`（已同步到 Claude Design 项目），
在浅 GC/深 GC 现有卡片基础上新增以下场景，均已用户确认（"没问题"）：

- **浅 GC·清理死内容中**：不确定态进度条（条纹动画），文案"正在清理死内容…"——总数
  还未知的阶段。
- **浅 GC·回收进度中**：确定态进度条，"正在回收 Zone（1 / 3）"，随每个 zone 完成实时
  推进。
- **浅 GC·回收中断**：进度条定格在失败位置（"在第 3 个 / 共 5 个 Zone 处停止"，红色
  填充），下面照常跟着失败提示——这是浅 GC 之前完全没有的"失败前已经处理到第几个"
  可见性。
- **深 GC·执行进度中**：因为执行数量是管理员自己填的，进度条从一开始就是确定态，
  "正在搬移候选 Zone（8 / 20）· 请勿关闭页面…"，取代原来那行不会变化的静态提示文案。
  不需要浅 GC 那种"scanning"不确定态。
- **深 GC·部分失败**：进度条同样定格在"在第 13 个 / 共 20 个候选处停止"，和已有的
  `partial` 结果提示对得上。

原有的空态/加载态/成功态场景不变，只是补上了进度条在这些状态下应为隐藏（`hidden`）。

**一个原型阶段之外、字段与状态环节确认的关键设计取舍：客户端断线不中止服务端执行**——
一旦真实的 Zone Reset/存活数据搬移已经开始，服务端就跑完这一批，不因为浏览器关闭页面/
断网而中途取消，和现有格式化/重置密码等同步管理员操作的行为一致，避免真实设备操作停在
不确定的中断态。这个决策直接影响了前端必须新增一种"连接中断，无法确认结果"的状态
（不能等同于"失败"）。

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

**补充（2026-09-13，用户黑盒验收期间确认）：禁止并发发起 GC。** 验收期间发现一个原设计
没覆盖的场景：页面在深 GC 还没跑完时被关闭/刷新，服务端那次执行会照常跑完（§2 已确认的
"断线不中止"），但重新打开的页面完全不知道这件事——`gcState`/`deepGcRunState` 是每次
挂载都重新初始化的纯前端状态，不会去问服务端"现在是不是已经有一个在跑"。这时候如果又点
一次执行按钮，第二个请求会在 `s.mu.Lock()` 上卡住干等（连响应头都不会返回，因为
`onProgress` 从没被调用过、流还没开始），直到前一个真正跑完才会开始执行——不会有真实
设备并发写入的风险（`s.mu` 保证任意时刻只有一个在跑），但会看起来像卡死，而且这段等待期
间连正常的上传消费（`ConsumeOne`/`zoneWrite.Run`，共用同一把 `s.mu`）也会一起停摆。

用户明确的取舍：不需要重新连接后看到具体进度（"不需要具体的进度，只要知道有 GC 正在
进行，禁止再次发起执行请求"），只需要一个轻量的"是否已经有一个在跑"标记，用来阻止重复
点击，不引入完整的任务状态查询/进度重连机制。

新增：

| 状态 | 位置 | 说明 |
| :--- | :--- | :--- |
| `gcRunning` | `internal/zonewrite.Service`（`atomic.Bool`） | 浅/深 GC 共用同一个标记，不区分种类；`RunShallowGC`/`RunDeepGC` 在抢 `s.mu` **之前**先做一次 `CompareAndSwap(false,true)`，抢不到立刻返回 `ErrGCAlreadyRunning`，不会挂起等锁 |
| `otherGcRunning` | `AdminDashboardPage.tsx`（派生值，非独立 state） | 由最近一次 `getZoneUsage()` 快照的 `gcInProgress` 字段推出；和这个标签页自己的 `gcState`/`deepGcRunState === "running"` 是两回事，两个执行按钮的 `disabled` 是两者的"或" |

## 4. 接口

沿用现有两个端点、现有鉴权（`requireSuperAdmin`）、现有请求体（浅 GC 无请求体，深 GC
`{threshold, count}`），改动只在响应上。完整契约见 [HTTP_API.md](../HTTP_API.md) §9.1/
§11.2，这里摘要设计要点：

**流式触发边界。** 所有"循环开始前"的校验维持现状、完全不变（浅 GC 的
`ErrNoWritableDevice` 409；深 GC 的请求体解析/阈值/数量校验 400、`ErrNoWritableDevice`
409）——这些都还没碰任何真实 zone，失败照旧直接返回对应的 HTTP 错误状态码，不进入
流式模式。一旦真正开始处理（`onProgress` 第一次被调用），响应就切换成 `200` +
`Content-Type: application/x-ndjson` 的分块流，之后不能再改状态码——所有"循环中途
失败"都只能通过流的最后一行表达。**没有 zone/候选需要处理时**（总数为 0），
`onProgress` 从不被调用，完全走原来的一次性 JSON 路径，行为和切片 45 之前一致。

**NDJSON 行形状**（每行一个 JSON 对象，`\n` 分隔）：

- `{"type":"scanning"}` —— 仅浅 GC，清理死内容阶段，总数未知时的第一行。
- `{"type":"progress","done":D,"total":N}` —— 两个端点通用；total 确定后先发一次
  `done:0`，之后每处理完一个 zone/候选发一次。
- 终止行（只出现一次，最后一行）：
  - 浅 GC 成功：`{"type":"result","zonesReclaimed":N,"bytesReclaimed":B}`。
  - 浅 GC 中途失败：`{"type":"error","code":"GC_FAILED","message":"…","zonesReclaimed":D,"bytesReclaimed":B}`
    —— `zonesReclaimed`/`bytesReclaimed` 是失败前已经真实回收的部分。
  - 深 GC（成功或部分失败都是这一种）：
    `{"type":"result","reclaimed":N,"bytesReclaimed":B,"failed":bool,"failedAtIndex":i,"errorMessage":"…"}`
    —— 深 GC 内部失败本来就走 `fail(i, err)` 落进 result 里，不需要单独的 `error` 行。

**前端读取。** `web-ui/src/api/admin.ts` 用 `Response.body.getReader()` + `TextDecoder`
逐行解析（按 Content-Type 是否 `application/x-ndjson` 区分是流式响应还是原来的一次性
JSON）。流在收到终止行之前就断开（网络中断，不是服务端主动关闭）时，抛
`GCStreamDisconnected`，调用方据此展示"连接中断，无法确认执行结果，请刷新查看 Zone
用量确认实际情况"，不能当成失败处理（对应 §2 确认的"客户端断线不中止服务端执行"）。

**补充（2026-09-13）：禁止并发发起 GC 的接口改动。**

- `POST /api/v1/admin/gc/run`、`POST /api/v1/admin/gc/deep/run` 各新增一种"循环开始前"
  的失败：`ErrGCAlreadyRunning` → `409 GC_ALREADY_RUNNING`，和现有的 `NO_WRITABLE_DEVICE`
  409 走同一个分支（还没进入流式模式，状态码可以正常返回，不用等锁）。
- `GET /api/v1/admin/zones/usage` 响应新增一个字段 `gcInProgress: boolean`——直接读
  `ZoneWrite.GCInProgress()`（纯原子读，不经过 `s.mu`，GC 跑着的时候也能立刻返回），
  `available:true`/`available:false` 两种响应形状都带这个字段，因为"是否有 GC 在跑"和
  "是否存在可写设备"是两件独立的事。完整字段见 [HTTP_API.md](../HTTP_API.md) §9/§10/§11.2
  的更新。

## 5. 数据

**不涉及任何数据库表/字段的新增或变更**——进度回调是纯内存态的函数参数，流式响应也
只是 HTTP 层的传输格式变化，读写的还是原来那些表（`zone_content_segments`、`files`
等），逻辑完全不变。`docs/SCHEMA.md` 不需要改动。2026-09-13 补充的"禁止并发发起 GC"
同样不涉及数据库——`gcRunning` 是进程内存里的一个 `atomic.Bool`，进程重启后天然复位，
不需要也不应该持久化（这本来就只是当前这个进程实例内"是否有一个 GC 在跑"的事实）。

## 6. 实现与验收

**实现范围。** 后端：`internal/zonewrite/gc.go`（`RunShallowGC` 新增 `onProgress` 参数）、
`internal/zonewrite/deepgc.go`（`RunDeepGC` 同上）、`internal/httpapi/admin_handlers.go`
（`gcStream` NDJSON 写入辅助 + `gcProgressEvent`/`gcResultEvent`/`gcErrorEvent`/
`deepGCProgressEvent`/`deepGCResultEvent` 五个事件类型 + 两个 handler 的流式改写）。前端：
`web-ui/src/api/admin.ts`（`readGCStream`/`GCStreamDisconnected`/`ShallowGCFailedError`/
`runShallowGC`/`runDeepGC` 改写）、`web-ui/src/pages/admin/AdminDashboardPage.tsx`（进度
状态、`"unknown"` 态、进度条 JSX）、`web-ui/src/styles.css`（进度条样式，来自已确认原型）。
测试：`internal/zonewrite/{gc,deepgc,usage}_test.go` 新增/更新、
`internal/httpapi/admin_handlers_test.go` 新增/更新。文档：本文件、`docs/HTTP_API.md`
§9.1/§11.2 同步改写。原型 `designs/zonevault/pages/admin/dashboard.html` 随附（属于此前
原型确认环节的产物，非本环节新改）。

**已运行并通过的验证：**

- `go build ./...`、`go vet ./...`：干净。
- `go test -p 1 ./... -timeout 3600s`（`make test`，`GOCACHE`/`GOTMPDIR` 落在
  `/srv/cache`）：全量通过，`internal/httpapi`、`internal/zonewrite` 等长耗时包本次都是
  真跑（未命中缓存），历时约 1 小时 39 分钟，期间用 `free -h` 多次确认可用内存维持在
  9～11Gi，没有触发本机此前几次遇到的 OOM。新增的 6 个进度回调测试
  （`TestRunShallowGCProgressCallback`、`TestRunShallowGCProgressCallbackNotCalledWhenNothingDead`、
  `TestRunShallowGCProgressCallbackStopsAtFailure` 及深 GC 对应的三个）和 httpapi 包新增/
  改写的流式响应测试（含 `TestHandleRunGCStreamsProgressLines`、
  `TestGCStreamEventsSerializeZeroFieldsExplicitly`）全部包含在这次全量跑之内。
- `make build`（`build-ui` + Go 二进制）：成功，产物哈希
  `index-CkGaoTqx.css`/`index-BfkcaD-l.js` 和已提交的 `internal/webui/dist/assets/*` 一致，
  没有漂移。
- `npm --prefix web-ui run lint`（oxlint）：干净，仅剩 3 条本切片未触碰的文件里的既有警告
  （`App.tsx`、`S3CredentialsPage.tsx`、`S3BucketsPage.tsx`），与本切片无关，未处理。

**前端黑盒验证（CDP + mocked `window.fetch`）。** 用真实登录、真实加载的已构建前端页面
（管理员账号，通过 `zonevaultd set-admin-password` 设置已知密码），只在浏览器里覆写
`window.fetch` 返回预置的 NDJSON `ReadableStream`，让真实打包的 JS 走真实的流解析和 React
渲染逻辑，读 DOM 验证结果——这样不需要真实可写设备也能验证前端对流式响应的处理是否正确。
覆盖场景：

- 浅 GC：清理死内容不确定态（条纹动画，文案"正在清理死内容…"）→ 进度条随
  `progress` 事件从 0/N 推进到 N/N（宽度百分比正确）→ 成功终止；中途失败定格在失败
  位置（`is-stopped` 红色态，`done`/`total` 保留不清零）；流在终止行之前断开→ 展示
  "连接中断，无法确认执行结果…" 提示（`"unknown"` 态，不是"失败"）；`touched` 总数为零
  时走一次性 JSON（无进度条），和切片 13 原行为一致。
- 深 GC：`total` 以流里第一条 `progress` 事件报的服务端实际候选数为准（验证了服务端候选
  数 5 < 请求 `count` 8 的情况，前端确实用了 5 而不是 8）；成功推进到底；部分失败定格在
  失败位置并展示 `partial` 提示；断线展示"连接中断"提示（`"unknown"` 态）；候选数为零时
  走一次性 JSON。

验证过程中自查自修了两处问题（均在交付前修复，未进入提交历史前的中间状态）：进度/终止
事件结构体最初共用一套 `omitempty`，会把 `zonesReclaimed:0`/`failed:false` 这类"合法零值
但有意义"的字段从终止行里静默丢掉——拆成 `gcProgressEvent`/`gcResultEvent`/`gcErrorEvent`
（深 GC 同理）后修复，并补了 `TestGCStreamEventsSerializeZeroFieldsExplicitly` 作为回归
测试；以及一版 CDP 验证脚本本身的截图时序 bug（在整个流处理完之后才补拍"scanning 阶段"
快照，而不是在每个事件之间拍），改成逐事件间插入快照后重跑确认正确。

**明确未覆盖、需要用户知晓的验证缺口：真实设备黑盒执行验证未做。** 读
`internal/devices/registry.go` 的 `ActiveWritable` 和 `internal/storage/status.go` 的
`CheckDeviceStatus`/`locateByDeviceID` 确认：设备"可写"状态不是数据库里缓存的标志位，
而是每次调用都要在 `/sys/class/block` 下做一次真实、即时的块设备匹配。这意味着任何一次性
起停的 `zonevaultd` 实例，都不可能在不做真实主机块设备/挂载操作的前提下被"喂"出一个
`status=ok` 的可写设备——这类操作超出第 6 节对本次这个 UI/流式响应改造切片的安全范围，
因此本次没有尝试对真实 zonefs 设备触发一次真正的浅/深 GC 并观察进度条。替代验证策略是
上面两项：（a）Go 单元测试复用生产代码自己现有的合成 zonefs 测试夹具（`internal/storage`
的临时目录文件而非真实挂载），走真实的循环和进度回调逻辑；（b）CDP mocked-fetch 验证真实
前端代码对流式响应的解析、状态机和渲染。这两项合起来验证了"进度回调何时触发、触发几次、
参数是什么"（后端）和"NDJSON 每一行如何变成 UI"（前端），但没有验证"一次真实设备上的
GC 执行全程通过真实网络流到浏览器"这个端到端组合，需要用户自己在真实环境里做黑盒验收时
补上。

**用户黑盒验收期间发现并修复的问题：** 用户提出疑问"深度回收是异步执行的吗，执行中
web UI 能不能关闭"，复核代码时发现 `handleRunGC`/`handleRunDeepGC` 把 `r.Context()`
原样传给 `RunShallowGC`/`RunDeepGC`——net/http 在客户端连接断开时会取消这个
context，而循环内部的 DB 查询（`zoneIsEmpty`/`migrateOneSegment` 等）用的是同一个
ctx，取消后查询报错、导致回收循环提前中断退出，和 §2/§3 已确认的"客户端断线不中止
服务端执行"这个决策直接矛盾。修复：两处调用改用 `context.WithoutCancel(r.Context())`
摘掉取消信号（保留 ctx 里可能带的值），已重跑 `internal/httpapi`、`internal/zonewrite`
两个包里全部 GC 相关测试（含新增的三个进度回调测试）确认修复未引入回归，全部
PASS；未重新跑全量 `go test ./...`（这处改动只影响这两个 handler 传入的 context 对象，
不涉及其它包，判断没有必要为此重跑全量门禁）。

**2026-09-13 补充：禁止并发发起 GC。** 实现范围：`internal/zonewrite/zonewrite.go`
（新增 `gcRunning atomic.Bool` + `ErrGCAlreadyRunning` + `beginGC`/`endGC`/`GCInProgress`
四个新符号）、`gc.go`/`deepgc.go`（`RunShallowGC`/`RunDeepGC` 头部各加一次
`beginGC()`/`defer endGC()`）、`internal/httpapi/admin_handlers.go`（`codeGCAlreadyRunning`
常量、两个 handler 的 409 分支、`handleZoneUsage`/`zoneUsageResponse`/
`zoneUsageUnavailableResponse` 新增 `gcInProgress`）、`web-ui/src/api/admin.ts`
（`ZoneUsage` 类型新增 `gcInProgress`）、`web-ui/src/pages/admin/AdminDashboardPage.tsx`
（新增派生值 `otherGcRunning`，两个执行按钮的 `disabled`/文案据此调整）。

验证：

- `internal/zonewrite`：新增 `TestGCInProgressReflectsBeginEndGC`（直接测
  `beginGC`/`endGC`/`GCInProgress` 原语，不依赖 DB/zonefs 夹具）、
  `TestRunShallowGCReturnsErrGCAlreadyRunningWhenAnotherGCIsInProgress`、
  `TestRunDeepGCReturnsErrGCAlreadyRunningWhenAnotherGCIsInProgress`（用
  `fx.svc.beginGC()` 模拟"已经有一个在跑"，断言立刻返回
  `ErrGCAlreadyRunning`、`endGC()` 后恢复正常）；给两个 GC 各自已有的
  `...ErrNoWritableDeviceWhenZeroActiveDevices` 测试追加了
  `GCInProgress()` 断言，验证 `defer endGC()` 在最早的前置检查失败时也照常
  释放，不会永久卡死后续调用。全部 PASS。
- `internal/httpapi`：新增 `TestHandleRunGCAlreadyRunning`/
  `TestHandleRunDeepGCAlreadyRunning`——复用各自已有端到端测试的"制造一个
  真实候选/touched zone"设置，在 goroutine 里用 `s.ZoneWrite.RunShallowGC`/
  `RunDeepGC` 真实执行一次，靠 `onProgress` 第一次被调用（此刻 `beginGC()`
  必然已经抢到）作同步点，确认这时候通过 HTTP 再发一次请求会立刻收到
  `409 GC_ALREADY_RUNNING`，不会挂起等锁；修正了因响应体多出 `gcInProgress`
  字段而过期的 `TestHandleZoneUsageUnavailableWhenNoWritableDevice` 精确
  body 断言，给 `TestHandleZoneUsageReflectsRealZoneState` 补了一条
  `gcInProgress=false` 的断言。全部 PASS。
- 前端：`npx tsc -b && vite build` 编译/构建通过，`internal/webui/dist` 已
  同步重新生成。另外用这次会话已经验证过的"真实构建产物 + mocked
  `window.fetch`"技术做了一次针对性检查（不是完整黑盒环境）：起一个
  `vite preview` 服务真实产物、mock `/api/v1/auth/session`/
  `/api/v1/admin/overview`/`/api/v1/admin/zones/usage`/
  `/api/v1/admin/gc/deep/candidates` 四个接口，`gcInProgress:false` 时两个
  执行按钮正常可点、文案不变；`gcInProgress:true` 时两个按钮（浅 GC 按钮和
  点过"查询候选"之后才会出现的深 GC 执行按钮）都变成禁用态、文案变成
  "已有 GC 在执行中"——用的是真实打包出来的 JS,不是重新实现一份逻辑去验证。
  验证完毕后已清理临时 Chrome 进程和 `vite preview` 服务，`ps aux`/端口检查
  确认未残留。

**已知验证缺口：全量 `internal/httpapi` 包测试没有跑完。** 上面列的
`TestHandleRunGCAlreadyRunning`/`TestHandleRunDeepGCAlreadyRunning`/
`TestHandleZoneUsage*` 等具体测试都用窄范围(`-run` 过滤)单独跑过并
PASS,包含了这次改动新增/修改的每一个测试;但完整跑一遍
`go test ./internal/httpapi/...`(不加过滤,连带这个包里其它 400+ 个和本次
改动无关的既有测试)尝试了两次,都被宿主机 OOM 杀掉——用 `free -h`/
`ps aux --sort=-%mem` 确认两次可用内存都停在约 5.8Gi、swap 已用 4.6/21Gi,
内存压力来自用户自己同时开着的 ChatGPT/Codex 桌面应用、大量 Chrome
标签页等进程,不是这次测试或代码本身的问题(和切片 44 验收时遇到的情况
是同一类原因)。按这次会话已经确认过的处理方式,两次失败后没有再重试,
如实记录这个证据缺口:窄范围测试全绿 + `go build`/`go vet` 全仓库干净 +
`internal/zonewrite` 全量包测试单独跑通过(1058s,无 OOM)+ 这次改动之前
`internal/httpapi` 全量包测试本身在这个分支上是跑通过的(见上面切片 45
主体部分的验收记录)——缺的只是"这次追加的改动之后,`internal/httpapi`
包里那些和 GC 无关的测试有没有被间接连累"这一点,窄范围测试的结果已经
从改动范围上说明了这一点不太可能发生(这次改动只在已有的 GC 相关代码路径
和 `handleZoneUsage` 里新增/修改了逻辑,其它 handler 完全没有触碰)。

**验收与合并状态：** 用户在知悉上述全量测试验证缺口后确认验收；分支
`feature/slice-45-gc-execution-progress` 已于 2026-09-13 合并到 `main`（`992862d`），
本地源分支已删除。
未操作任何真实 HM-SMR/ZBD 设备、真实挂载点、生产配置、生产数据库或用户的活动
`zonevaultd` 实例（黑盒验证全程在独立于用户实例的临时进程 + 临时 MySQL 容器 +
独立端口上进行，验证完毕后已完全清理，用 `ps aux`/`docker ps` 确认未残留）。
