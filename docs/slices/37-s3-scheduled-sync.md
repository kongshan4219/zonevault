# 切片 37：S3 定时同步

状态：验收通过，已合并 `main`（`df511e7`）。

分支：`feature/slice-37-s3-scheduled-sync`。

## 0. 背景

延续 [36-s3-bucket-sync.md](36-s3-bucket-sync.md)（已验收合并）确立的双向镜像同步能力。
切片 36 §1.3 的决策表当时明确否决了"定时/后台持续同步"，理由是"需要新增后台调度机制，
资源占用和复杂度显著更高，且双向镜像语义还没验证过，不适合一开始就常驻自动跑"——现在
手动同步已经过用户黑盒验收（含真实 Cloudflare R2 端点的实测），这条当时被搁置的方向可以
重新评估。本切片就是把"立即同步"之外补上"按周期自动同步"。

## 1. 可行性

### 1.1 解决的问题

当前每个同步目标只能靠用户在"同步"页面手动点"立即同步"触发。用户现在想要的是:已配置好
的同步目标可以按设定的周期自动执行,不需要用户每次都手动点。

### 1.2 项目边界

- 后端仍是 Go、元数据仍是 MySQL,不引入新的元数据后端、不新开管理入口。
- 复用切片 36 已实现的 `internal/s3sync.Run`(§1.4 双向镜像删除算法、基线快照、冲突处理
  全部不变)——本切片只解决"谁来在什么时候调用它",不改动同步本身的比对/传输逻辑。
- 是否需要新增运行时依赖,取决于 §1.4 的技术方案选择,按 AGENTS.md §1 需要用户明确同意。
- 不引入外部调度程序(如宿主机 `cron`/`systemd timer`):那样需要用户在 ZoneVault 之外
  再维护一份触发配置,和"Web UI 是唯一管理入口"的约束冲突,也不是本切片"不依赖第三方
  程序"精神的例外。

### 1.3 关键决策点(已确认)

| 决策点 | 已否决方案 | 已否决理由 | **本轮选定** |
| :--- | :--- | :--- | :--- |
| 定时形式 | 精确时间点(cron 表达式,如"每天 03:00") | 需要引入新的运行时依赖(见 §1.4),对"定时同步"这个诉求是功能溢出 | **固定间隔**(如"每隔 2 小时"),标准库定时器实现,不支持"每天固定几点"这类日历语义 |
| 失败如何让用户知道 | 不新增通知,只更新 `last_sync_failed`,用户自己去同步页面看 | 定时同步是无人值守,如果用户很久不去访问,可能长期不知道已经连续失败(如密钥过期) | **复用消息通知机制**(切片 [24-write-failure-notifications](24-write-failure-notifications.md)的铃铛+面板),失败时主动推送一条 |
| 默认状态 | 一旦配置了同步目标就默认开启定时 | 用户配置目标的本意可能只是想手动同步,默认开启是行为的意外改变,风险更高(会自动执行真删除) | **默认关闭**,需要用户在编辑弹窗里显式打开"定时同步"开关并设置间隔 |

### 1.4 技术方案:调度器怎么实现(已确认)

选定标准库定时器方案,**零新增运行时依赖**:每个目标配置"每隔 N 分钟/小时/天",
`zonevaultd` 启动一个后台协程(和 `internal/zonewrite` 现有的后台 worker 同一种模式),
定期(如每分钟)扫一遍开启了定时同步的目标,`now - lastSyncAt >= interval` 就触发一次,
复用已有的 `tryAcquire` 并发锁——到期时如果这个目标已经在跑(不管是手动触发的还是上一轮
定时触发的),直接跳过这一轮,不排队、不重试,等下一次到期再看。`zonevaultd` 重启期间
错过的检查窗口,下次扫描循环里立刻能追上(不会永久错过)。

已否决 `robfig/cron`(需要新依赖,支持精确日历定时):对齐 §1.3"定时形式"选定固定间隔,
不需要这份精细度。

### 1.5 明确的风险取舍(告知性质,不是选择题)

定时同步一旦为某个目标开启,后续每一轮自动执行**都不会有人工预览/确认这道关卡**——切片
36 手动流程里"同步预览"弹窗(列出即将上传/下载/删除/冲突的具体数字和 key)、"首次同步
确认"弹窗,都只存在于用户主动点"立即同步"这条路径,定时触发直接执行、不弹出任何东西。
双向镜像删除本身是会真删数据的操作(任一侧删除,下次同步另一侧镜像删除),开启定时同步
等于用户对这个目标未来所有自动执行的镜像删除结果做了预先授权。这是产品语义决定的必然
结果,不是本切片能规避的实现细节,只是需要用户明确知悉。

### 1.6 留到后续步骤的问题

以下问题本轮不展开,按第 4 节顺序留到对应步骤:

- 定时同步的开关/间隔配置在新建/编辑弹窗里具体怎么摆放,"同步"列表页怎么展示"下次预计
  执行时间"——留到"原型"步骤。
- 间隔的具体取值范围和最小间隔下限(防止用户配置过短导致资源占用或把外部端点打出限流)
  ——留到"字段与状态"步骤。
- 是否需要一个"暂停全部定时同步"的全局开关(不用逐个目标关)——本轮不做,如果用户后续
  觉得需要再单独评估,不预先设计。
- 定时触发和手动触发的失败通知文案是否需要区分——留到"接口"/"数据"步骤,大方向已经在
  §1.3 定案(复用消息通知机制)。

## 2. 原型

已确认(用户明确回复"没问题")。在切片 36 已确认的原型
`designs/zonevault/pages/front/s3-sync.html` 基础上增量修改(不是新开页面),在线镜像同一
个地址 <https://claude.ai/design/p/9bbd3324-a129-441f-bfeb-9faf911cece3>("S3 同步"卡片,
已更新)。

新增的交互:

- 目标列表新增一列"定时同步":未开启显示灰色"未开启";已开启显示间隔文案(如"每 2
  小时")+ 次行灰色小字"下次约 <时间>"。
- "新建/编辑同步目标"弹窗底部新增"定时同步"开关(默认关闭,和切片 31 桶级公开读同一套
  视觉的开关组件)。开启后展开"同步间隔"下拉(30 分钟/1/2/6/12 小时/1/3/7 天,默认
  "每 2 小时"),下方提示明确写出 §1.5 的风险取舍原文精简版:"开启后,到点会自动执行
  同步,不会再弹出同步预览或首次同步确认——包括镜像删除在内的变更都会自动生效。执行
  失败会通过消息通知提醒。"
- 新增两个场景演示:"弹窗·新建目标·开启定时同步""弹窗·编辑已开启定时同步的目标"。

未变的部分:首次同步确认、同步预览、同步中、同步结果、同步未能开始等弹窗,以及双向镜像
删除的产品语义,全部沿用切片 36 已确认的原型,不重新设计。

## 3. 字段与状态

### 3.1 表单字段扩展

在切片 36 §3.3 已确认的新建/编辑表单字段基础上新增两个字段(不改动切片 36 文档本身,
新字段只记录在这里):

| 字段 | 规则 |
| :--- | :--- |
| `scheduleEnabled` | 布尔,默认 `false`(§1.3 已确认的默认关闭) |
| `scheduleIntervalMinutes` | `scheduleEnabled=true` 时必填,整数,取值范围 30~10080(30 分钟~7 天)。编辑弹窗仍然呈现成原型确认的 8 档预设下拉(30 分钟/1/2/6/12 小时/1/3/7 天),但接口和数据库只做范围校验、不强制离散枚举——以后前端想加/改档位不需要动接口契约 |

### 3.2 状态推导(扩展切片 36 §3.2)

不新增"下次执行时间"持久字段。列表/详情接口在已有字段基础上新增 `scheduleEnabled`/
`scheduleIntervalMinutes`,前端结合已有的 `lastSyncAt` 自己算出"下次预计"展示文案,不需要
后端每次计算:

- `scheduleEnabled=false` → 显示"未开启"
- `scheduleEnabled=true` 且 `lastSyncAt IS NULL`(从未同步过)→ 显示"开启后将尽快执行
  首次同步"——后台扫描协程(§1.4,扫描周期定为 1 分钟)下一轮就会发现"从未同步过"直接
  触发,不需要先等满一个 `interval`
- `scheduleEnabled=true` 且 `lastSyncAt` 非空 → 显示"下次约 `lastSyncAt + interval`",
  允许有最多 1 分钟量级的误差(由后台扫描周期决定,原型 UI 上已经用"约"字体现这一点)

后台调度判断复用已有的 `lastSyncAt`,不新增单独的"上次定时执行时间"字段:不管上一次是
手动点的"立即同步"还是定时触发的,只要 `now - lastSyncAt >= interval` 就判定到期;上次
执行即使有失败项(`lastSyncFailed=true`),`lastSyncAt` 仍然会被刷新(切片 36 `commitRun`
的既有行为不变),下一次判断照样按新的 `lastSyncAt` 重新计时——不会对一个持续失败的目标
(比如密钥已经过期)无限高频重试、反复打外部端点或本地资源。

`scheduleEnabled=true` 但目标当前实际执行失败(网络/认证/桶已解绑等,同切片 36 §4.4
错误码分类)时,和手动触发失败走同一条路径:失败进 `Failed` 列表、`lastSyncFailed=true`、
列表页"上次失败"标签置位——不单独区分"这次失败是手动触发还是定时触发导致的"。

### 3.3 失败通知的状态呈现

定时触发的失败不会有人守着页面看,因此按 §1.3 已确认的方向,失败时通过消息通知机制(铃铛
+面板,切片 24)主动推送一条,具体文案和 `failure_messages` 表是否需要扩展字段留到"接口"/
"数据"步骤设计。列表页"上次失败"标签统一反映最近一次执行结果,不区分触发来源(见 §3.2)。

## 4. 接口

### 4.1 调度触发本身不是 HTTP 接口

后台扫描协程(§1.4/§3.2)在 `zonevaultd` 进程内部直接调用 `internal/s3sync.Service.Run`,
不经过 HTTP 层——本切片不新增任何"触发同步"相关的接口,只需要扩展已有的同步目标接口的
请求/响应字段,以及消息通知接口的响应字段。

### 4.2 同步目标接口字段扩展(`/api/v1/s3-sync/targets*`,[HTTP_API.md §17](../HTTP_API.md))

- `POST /api/v1/s3-sync/targets`、`PATCH /api/v1/s3-sync/targets/{id}` 请求体新增
  `scheduleEnabled`(选填,缺省 `false`)、`scheduleIntervalMinutes`(`scheduleEnabled=true`
  时必填,30~10080 之间的整数,校验规则见 §3.1)。
- 列表/创建/编辑响应体(三者共用同一个形状,同 HTTP_API.md §17 开头的约定)新增这两个
  字段回显。
- 校验失败沿用现有 `INVALID_REQUEST`,不新增专门错误码——和 `endpoint`/`remoteBucket`
  等字段校验失败是同一个错误码,只是消息文案不同,对齐切片 36 §4.4 已确认的"不逐字段区分
  错误码"惯例。

### 4.3 消息通知接口字段扩展(`/api/v1/messages/*`,[HTTP_API.md §13](../HTTP_API.md))

切片 24 的 `failure_messages` 目前只覆盖"上传/落地静默失败"一种消息,响应体只有 `path`,
前端固定拼"文件 `<path>` 上传失败，请重新上传"。定时同步失败是第二种消息来源,语义不是
"文件路径",不能直接塞进 `path` 复用同一句模板,需要一个类型区分:

- `GET /api/v1/messages` 响应的每一项新增 `kind` 字段,取值 `"write_failure"`(既有的
  上传/落地失败,原有行为不变)或 `"sync_failure"`(本切片新增)。
- `sync_failure` 类型的消息新增 `detail` 字段(取值"本地桶名 ↔ 外部桶名",如
  "backup-nas ↔ my-offsite-backup"),`path` 字段在这种消息里省略(`omitempty`)。
  `write_failure` 类型的消息行为不变,继续用 `path`,不返回 `detail`。
- 前端按 `kind` 选择渲染哪句模板:`write_failure` 沿用"文件 `<path>` 上传失败，请重新
  上传";`sync_failure` 新增"同步目标 `<detail>` 自动同步失败，请前往'同步'页面查看
  详情"。
- `POST /api/v1/messages/read-all`、`DELETE /api/v1/messages` 两个接口不区分 `kind`,
  行为不变(标记已读/清空作用于当前用户的全部消息)。

### 4.4 错误码

沿用切片 36 [HTTP_API.md §17.9](../HTTP_API.md) 的错误码表,不新增。

## 5. 数据

### 5.1 `s3_sync_targets` 新增列(ALTER,新迁移 `0039_s3_sync_targets_add_schedule.up.sql`)

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `schedule_enabled` | `TINYINT(1) NOT NULL DEFAULT 0` | 是否开启定时同步(§1.3/§3.1),既有行迁移后默认关闭 |
| `schedule_interval_minutes` | `INT UNSIGNED NOT NULL DEFAULT 120` | 定时间隔(分钟),30~10080 由应用层校验(§3.1);`schedule_enabled=0` 时这个值不参与任何判断,允许保留上一次配置的数字,不用 `NULL` 表达"未启用"——调度协程只在 `schedule_enabled=1` 的行上才会读取这一列,不需要额外一层 NULL 判断 |

不新增索引:后台扫描协程(§5.3)按 `schedule_enabled = 1` 全表扫描既有的
`s3_sync_targets`,这张表的行数上限是"用户绑定的桶数量",量级和 `buckets`/`s3_credentials`
一致,不值得为一个新增布尔列建索引。

### 5.2 `failure_messages` 新增列(ALTER,新迁移 `0040_failure_messages_add_kind.up.sql`)

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `kind` | `VARCHAR(32) NOT NULL DEFAULT 'write_failure'` | 消息类型,既有行(切片 24 的上传/落地失败)迁移后统一回填成 `'write_failure'`,本切片新增 `'sync_failure'` |
| `detail` | `VARCHAR(255) NULL` | `kind='sync_failure'` 时的目标描述("本地桶名 ↔ 外部桶名");`kind='write_failure'` 时为 `NULL`,继续用既有的 `path` 列 |

同一个迁移文件里把 `path` 列从 `NOT NULL` 改成 `NULL`(`sync_failure` 类型的消息没有
"文件路径"可存)。应用层保证两者互斥:`write_failure` 行 `path` 非空、`detail` 为
`NULL`;`sync_failure` 行 `path` 为 `NULL`、`detail` 非空。

### 5.3 后台调度协程(不是新表,记录扫描/写入行为)

`zonevaultd` 启动时起一个后台协程(生命周期和 `internal/zonewrite` 的消费协程一样,随
`ctx` 取消退出),固定每 60 秒扫描一次 `s3_sync_targets` 里 `schedule_enabled = 1` 的行:

- `last_sync_at IS NULL` 或 `now - last_sync_at >= schedule_interval_minutes 分钟` 的目标
  判定到期。
- 到期的目标逐个调用 `internal/s3sync.Service.Run`(和 `POST .../run` 走同一个函数,复用
  同一把 `tryAcquire` 并发锁——如果这个目标当前已经在跑,`tryAcquire` 拿不到锁,直接跳过,
  等下一轮 60 秒再看,不重试、不排队)。
- `Run` 返回后如果 `len(result.Failed) > 0` 或者 `Run` 本身直接报错(连接/认证/桶不存在等,
  同 [HTTP_API.md §17.9](../HTTP_API.md) 错误码分类),调用 `internal/messages.Service` 插入
  一条 `kind='sync_failure'`、`detail='<bucketName> ↔ <remoteBucket>'` 的消息(§4.3)。
  成功(即使有部分冲突,冲突不算失败)不产生任何消息,和手动触发成功后只是刷新列表页是
  同一个"安静成功"的既有习惯。
- 扫描本身只读 `s3_sync_targets`,不持有任何全局锁;单个目标的 `Run` 执行期间的行为
  (是否占用 [10-zone-write](10-zone-write.md) 决策 7 的全局写锁等)和手动触发完全一致,
  见切片 36 §3.2,本切片不改变。

## 6. 实现与验收

实现已完成(分支 `feature/slice-37-s3-scheduled-sync`):`internal/s3sync` 新增
`scheduler.go`(`RunScheduler`/`scanOnce`/`isDue`/`listScheduleEnabled`/`runScheduledOnce`/
`notifyScheduleFailure`),`targets.go`/`s3sync.go` 按 §3.1/§5.1 加上 `ScheduleEnabled`/
`ScheduleIntervalMinutes` 字段和校验;`internal/messages` 按 §4.3/§5.2 加上
`Kind`/`Detail`、`RecordSyncFailure`;`internal/httpapi` 的 `s3sync_handlers.go`/
`message_handlers.go` 接上新字段;`cmd/zonevaultd/main.go` 用
`go s3SyncService.RunScheduler(context.Background(), time.Minute)` 启动后台协程(和既有
`zoneWrite.Run` 同一种方式);前端 `S3SyncPage.tsx` 接上定时同步开关/间隔下拉/列表新列,
`FailureMessages.tsx` 按 `kind` 区分渲染两种消息文案。均已实现,和 §3–§5 的设计没有出入。

验证结果(均实际跑过,不是声称):

- `go build ./...`、`go vet ./...`:通过,无输出。
- `go test ./internal/s3sync/... -timeout 1200s`:全部通过(`ok`,1093.556s),含新增的
  `TestIsDue`、`TestScanOnceTriggersDueScheduledTarget`、`TestScanOnceSkipsDisabledTarget`、
  `TestScanOnceSkipsAlreadyRunningTarget`、`TestScanOnceNotifiesOnFailure`、
  `TestCreateTargetScheduleIntervalValidation`(29/30/10080/10081 分钟边界)、
  `TestCreateAndUpdateTargetSchedule`。
- `go test ./internal/messages/... -timeout 300s`:全部通过(`ok`,17.357s)。
- `go test ./internal/httpapi/... -run "S3Sync|Message" -timeout 1800s`:全部通过
  (`ok`,208.705s),含新增的 `TestHandleCreateAndUpdateS3SyncTargetSchedule`、
  `TestHandleListMessagesKindAndDetail`。
- 全量 `make test`(`-p 1`,真实 `config.json` MySQL,`zvtest_` 前缀隔离):全部通过——
  `cmd/zonevaultd`、`internal/{auth,config,devices,files,httpapi,messages,migrate,s3,
  s3api,s3sync,storage,uploadcache,webui,zonewrite}` 均为 `ok`。
- `npm --prefix web-ui run build`:通过,产物哈希
  (`index-B9_pQsgo.css`/`index-CmTtpMR8.js`)和已提交的 `internal/webui/dist` 一致
  (确定性构建,重跑无需重新提交)。
- `make build`:通过,生成 `build/zonevaultd`。

**尚未经用户黑盒验收**。已知边界(非缺陷,记录留档):

- 定时同步的"下次预计执行时间"是前端按 `lastSyncAt + scheduleIntervalMinutes` 现算的展示
  文案,和后台协程真实扫描时刻允许有最多 60 秒(扫描周期)的误差,§3.2 设计阶段已经确认
  这个取舍,原型 UI 上也用"约"字体现。
- 和切片 36 §6 记录的同一个已知缺口一样:如果用户在"S3 桶"页面解绑了桶,但没有同步删除
  这个同步目标,后台协程扫描到这个目标时 `Run` 会返回 `BUCKET_NOT_FOUND`,按失败处理推送
  一条 `sync_failure` 消息——这是跨切片联动缺口,不是本切片引入的新问题,不在本切片修复
  范围内。

## 7. 修复记录

### 2026-09-19：前置失败不落库导致每 60 秒重试并推一条消息

**原因。** §3.2 确认过两条行为：失败的目标"下一次判断照样按新的 `lastSyncAt` 重新计时——
不会对一个持续失败的目标（比如密钥已经过期）无限高频重试、反复打外部端点或本地资源"，
以及失败时"`lastSyncFailed=true`、列表页'上次失败'标签置位"。实现没有达到这两条：
`internal/s3sync.Service.Run` 在 `gatherSyncContext` 阶段失败（桶已解绑
`resolveBucketRoot`、端点不可达或密钥失效 `listRemoteObjects`、本地遍历失败）时直接返回，
走不到 `commitRun`，因此 `last_sync_at`/`last_sync_failed` 都不落库。后果是
`scheduler.go` 的 `isDue` 永远按旧值（或从未同步时的 `NULL`）判定到期——后台扫描**每 60
秒**重试一次并推一条 `sync_failure` 消息，列表页也不会显示"上次失败"。上一轮记录在 §6
"已知边界"里的"解绑桶后仍推消息"只是这个缺陷的一个触发场景，真正的影响面覆盖所有
前置失败。

修复前已用新增的回归测试实证复现：同一把固定时钟连扫两轮，消息数为 2（期望 1）；桶被解绑
后 `Run` 返回 `BUCKET_NOT_FOUND` 但 `last_sync_at` 仍为 `NULL`。

**改动。** `internal/s3sync/run.go` 新增 `markRunFailed`（把这次尝试的时间写进
`last_sync_at`、`last_sync_failed` 置 1，不碰基线，尽力而为、写失败不改变返回给调用方的
原始错误），在 `Run` 的 `gatherSyncContext` 失败分支和 `commitRun` 失败分支各调用一次。
`SYNC_ALREADY_RUNNING` 在这两个分支之前就返回，不受影响——"另一次执行正在跑"不是这个
目标的一次失败。手动"立即同步"和定时触发走同一条 `Run`，因此两者的失败都会记账、都会置
"上次失败"标签、都会把下一次定时执行按 §3.2 的语义顺延一个 interval。

新增回归测试：`TestScanOnceFailureRecordsAttemptAndStopsRetryingEveryScan`（连扫两轮只推
一条消息，且 `last_sync_at`/`last_sync_failed` 都已落库）、`TestRunOnUnboundBucketMarksFailure`
（桶解绑后手动 `Run` 同样记账）。

**一处可见的连带变化（非缺陷，记录留档）。** `Target.IsFirstSync()` 的判据是
`last_sync_at IS NULL`，所以首次尝试就失败的目标，之后那次真正成功的同步在结果弹窗里不再
显示"已删除 0 个（首次同步不删除任何内容）"，而是显示"已删除本地 0 / 已删除远端 0"两行。
两种展示的数字都正确——首次同步的"零删除并集"来自空基线，不来自这个字段
（`run.go` 包头注释："`isFirstSync` 字段只在结果里报告用，不参与决策"），失败尝试不写
基线，所以同步语义没有任何变化，变的只是这一句解释性文案。

**仍未覆盖、需要独立切片的部分。** 解绑桶时对遗留同步目标的联动处理（同步页那一行的桶名列
为空白、点"立即同步"报 `BUCKET_NOT_FOUND`）没有在本次修复范围内：那会改变已确认的用户
可见行为，按 AGENTS.md §4 须新开切片。修复后这类孤儿目标的失败消息频率从每 60 秒一条降到
每个同步间隔一条。

**对应提交。** `185d9e5`，用户黑盒验收通过后已合并 `main`（`fc73705`）；分支
`fix/s3sync-scheduled-failure-timing` 已删除。
