# 切片 50：解绑存储桶时联动删除同步目标

状态：可行性、原型已确认；字段与状态、接口、数据待用户确认。
分支：`feature/slice-50-bucket-unbind-sync-cascade`

## 1. 可行性

**解决的问题。** `buckets` 行有两条删除入口——Web 解绑 `DELETE /api/v1/s3/buckets/{id}`
（[切片 25](25-s3-endpoint-and-buckets.md) §4.1，`internal/httpapi/s3_handlers.go`）和原生 S3 协议
`DELETE /{bucket}`（切片 25 §4.2，`internal/s3api/handlers.go`）——两者都只删 `buckets` 行，不碰
[切片 36](36-s3-bucket-sync.md) 的 `s3_sync_targets`/`s3_sync_baseline_entries`。遗留下来的同步
目标：

- 在"S3 同步"页显示为桶名一栏空白的一行（`BucketName` 是联查 `buckets` 拼出来的，行没了就是
  空串）；
- 开着定时同步时每个同步间隔推一条失败消息，永远不停（[切片 37 §7](37-s3-scheduled-sync.md)
  修复之前是每 60 秒一条）；
- 点"立即同步"报 `BUCKET_NOT_FOUND`。

这一行永远不可能恢复可用：重新绑定同名桶会生成新的桶 id，旧目标指向的 id 不会复用。用户现在
唯一能做的是在同步页手动点"删除"，但得先认出那行空白的是什么。切片 36 §6、切片 37 §6 都把它
记为"跨切片联动缺口，不在本切片修复范围内"。

**项目边界。** 仍在第 1 节范围内，不新增依赖、不新增管理入口。改变切片 25/36 已确认的用户
可见行为（解绑的后果、解绑弹窗的内容），按 AGENTS.md §4 新开切片；解绑弹窗要多一段提示，有
新的视觉内容，不跳过原型。

**方案对比。**

| 方案 | 做法 | 取舍 |
| :--- | :--- | :--- |
| **A. 解绑时级联删除（采纳）** | 两条入口删除桶时一并删掉该桶的同步目标和基线行；Web 解绑弹窗检测到有同步目标时多一段提示 | 孤儿从源头消失；与"删除同步目标"弹窗现有口径一致（"只删同步关系和基线，重新添加视为首次同步"，首次同步是零删除并集，重新配置是安全的）。代价：外部端点和密钥配置随之丢失，重新绑定后要重新填；原生 S3 入口没有 UI，是静默删除（但它本来就要求桶为空） |
| B. 有同步目标时拒绝解绑 | Web 解绑返回 `409`，提示先去同步页删除目标 | 不会意外丢配置。但多一步操作；原生 S3 入口也得拒绝，S3 标准错误码里没有对应项，只能借用 `BucketNotEmpty` 这类会误导客户端的错误码 |
| C. 保留为"桶已解绑"失效态 | 同步页那一行标记"桶已解绑"，禁用同步，后台跳过、不推消息，只留"删除" | 不丢配置。但这一行永远不能恢复可用，保留的价值只剩"看一眼旧配置"；桶行删除后桶名查不到，要在 `s3_sync_targets` 冗余存一份桶名（改表结构），前后端改动最多 |

**存量孤儿行。** 不管选哪个方案，生产库里可能已经有孤儿行（按 AGENTS.md §6 不直接查正式表，
所以不确定有没有）。

**用户决策（2026-09-19）：**

1. 采用方案 A，Web 解绑和原生 S3 `DeleteBucket` 两条入口都级联。
2. 存量孤儿行在 `zonevaultd` 启动时自动清理：删除 `bucket_id` 已不存在的同步目标及其基线行。
   部署新版本后首次启动会在生产库上实际删除这些行，只限孤儿行。

**技术形状（细节留到"接口""数据"步骤定）。** `internal/s3` 不能反向依赖 `internal/s3sync`
（`s3sync.Service` 已经持有 `*s3.Service`，反过来会成环），沿用切片 25 在
`cmd/zonevaultd/main.go` 里用函数值钩子接 `files.BucketRootFileIDs` 的组装层做法，把"删除该桶的
同步目标"接进 `s3.Service` 的两个删除函数。钩子放在删桶的同一个事务里还是提交之后，届时再定。

## 2. 原型

原地修订 `designs/zonevault/pages/front/s3-buckets.html` 和
`designs/zonevault/pages/front/s3-buckets-public-read.html` 两份存储桶原型。两份是同一条路由的
切片 25 基础稿和切片 31 公开读确认稿（`designs/zonevault/README.md` 记录的历史例外），解绑弹窗
在两份里逐字相同，这次同步修改、保持一致，不新增并行稿。查看入口：
`pages/front/index.html?view=s3-buckets`（基础稿）、
`pages/front/index.html?view=s3-buckets&prototype=bucket-public-read`（公开读稿）；也可以带
`?scenario=<key>` 直接打开下面的场景。

**交互：** 打开解绑弹窗时查询这个桶有没有配置同步目标。

- **检查中**：弹窗末尾一行"正在检查该桶是否配置了同步目标…"，"确认解绑"不可点——同步目标会被
  一并删除，这个后果必须在确认之前摆出来。
- **有同步目标**：弹窗末尾一段警示色提示，写明同步目标"`桶名 ↔ 外部桶名`"、解绑会一并删除这个
  同步目标和已记录的同步基线、外部桶里的文件不受影响、重新绑定后要重新填写端点和密钥且第一次
  同步按首次同步处理（只互相补齐，不删除任何内容）。口径和同步页"删除同步目标"弹窗一致。
- **没有同步目标**：弹窗和现在完全一样。
- **查询失败**：不阻断解绑，退化成一段通用提示"暂时无法确认该桶是否配置了同步目标。如果配置了，
  解绑会一并删除……"——和弹窗里文件数拿不到时退化成不展示数量是同一个思路。
- **解绑成功**：查到过同步目标时，页面提示变为"已解绑存储桶 X，同步目标 X ↔ Y 已一并删除；
  目录和其中的文件仍然保留。"，否则沿用现有文案。

提示放在弹窗正文最后、紧挨按钮，确认前一定会读到。"S3 同步"页不改：级联之后不会再产生桶名空白的
孤儿行，启动时的清理负责已有的孤儿。原生 S3 协议的 `DeleteBucket` 没有 UI，不在原型范围内。

**新增场景（两份稿相同）：** `dialog-unbind-sync`（有同步目标）、`dialog-unbind-sync-checking`
（检查中）、`dialog-unbind-sync-failed`（查询失败）、`unbind-sync-done`（解绑成功·含同步目标）。
原有的 `dialog-unbind-nonempty`（非空目录）改用没有配置同步目标的 `docs-sync` 演示，保留"无同步
目标"这一态；演示数据里 `backup-nas` 配了同步目标 `backup-nas ↔ my-offsite-backup`，和
`s3-sync.html` 的演示数据同一对。

原型假定前端在打开弹窗时调用已有的 `GET /api/v1/s3-sync/targets`，按 `bucketId` 找目标，不新增
接口；这一点在"接口"步骤最终确定，若改为桶列表接口直接带回同步目标信息，"检查中""查询失败"
两态会随之消失。

**AI 自验证（原型）：** 两份稿的新旧场景均用无头 Chrome 截图核对；行内"解绑"按钮用 CDP 真实鼠标
事件驱动一遍完整流程——点击后 120ms 处于检查中（按钮禁用，`document.elementFromPoint` 取样确认
弹窗是最上层），820ms 落到"有同步目标"提示并解禁按钮，确认后弹窗关闭、成功提示带上同步目标、
列表剩两行；对没有同步目标的桶，查询结束后不出现提示。自验证中发现并修正了一处原型自身的间距
问题（弹窗末尾常驻的隐藏节点让 `p:last-child` 失效、底部多出 14px 空白）。

**用户确认（2026-09-19）：** 原型没问题，包括"复用已有的 `GET /api/v1/s3-sync/targets`、不新增
接口"这一点。

## 3. 字段与状态

**前端（`web-ui/src/pages/front/S3BucketsPage.tsx`）** 新增一个状态：

| 状态 | 类型 | 说明 |
| :--- | :--- | :--- |
| `unbindSync` | `{ kind: "checking" } \| { kind: "none" } \| { kind: "has-target"; label: string } \| { kind: "unknown" }` | 解绑弹窗里同步目标的查询结果。`label` 是 `"<桶名> ↔ <外部桶名>"`，和同步页 `targetLabel` 同一格式 |

- 打开解绑弹窗时置 `checking`，调用 `listS3SyncTargets()`，按 `bucketId` 找目标：找到 →
  `has-target`，找不到 → `none`，请求失败 → `unknown`；`NOT_AUTHENTICATED` 走页面既有的
  `onLoggedOut()`。和现有的文件数查询并行发出，互不等待。
- 用一个 ref 记住这次查询属于哪个桶，结果回来时弹窗已关闭或已换成别的桶就丢弃，避免把上一个桶的
  结果显示到下一个桶的弹窗里。
- "确认解绑"在 `unbindSubmitting` 或 `unbindSync.kind === "checking"` 时禁用。
- 解绑成功的页面提示：`has-target` 时为"已解绑存储桶 "X"，同步目标 "X ↔ Y" 已一并删除；目录和
  其中的文件仍然保留。"，其它情况沿用现有文案。

**后端**：不新增任何持久状态。桶被删除时，它的同步目标和基线行随之删除；启动时的清理只删已经
没有对应桶的目标、已经没有对应目标的基线行。

## 4. 接口

不新增接口，不改任何请求和响应的形状，只改两个删除接口的行为：

- **`DELETE /api/v1/s3/buckets/{id}`**（[HTTP_API.md](../HTTP_API.md) §14.6，Web 解绑）：在删除
  `buckets` 行的**同一个事务**里删除该桶的同步目标（唯一索引保证至多一个）及其全部基线行。成功
  仍是 `204`，错误码表不变：级联删除失败时整个事务回滚，按既有 `500 INTERNAL_ERROR` 返回，桶也
  不会被解绑，不会出现"桶没了、同步目标还在"的中间态。
- **原生 S3 `DELETE /{bucket}`**（HTTP_API.md §15）：同样在同一个事务里级联，响应不变（`204` /
  `BucketNotEmpty` / `NoSuchBucket` / `InternalError`）。
- **`GET /api/v1/s3-sync/targets`**（HTTP_API.md §17.1）：前端解绑弹窗复用，不改。

## 5. 数据

不新增表、列或索引，不写迁移。用到的都是切片 36 建表时已有的索引：
`uq_s3_sync_targets_bucket_id`、`idx_s3_sync_baseline_target_id`。

**级联（同一事务）。** `internal/s3` 不能依赖 `internal/s3sync`，`s3.Service` 新增一个函数值字段
`OnDeleteBucket func(ctx context.Context, tx *sql.Tx, bucketID uuid.UUID) error`；`DeleteBucket` 和
`DeleteBucketRequireEmpty` 的删除改为在事务里执行——删 `buckets` 行 → 调用钩子 → 提交。字段为
`nil` 时跳过（`internal/s3` 自己的测试不接 `s3sync`）。`cmd/zonevaultd/main.go` 把它接到新增的
`s3sync.Service.DeleteForBucketTx`：按 `bucket_id` 查出目标 id，在同一个 `tx` 里先删基线行、再删
目标行。两个服务在生产环境共用同一个 `*sql.DB`，同一个事务可以跨两个包的表。

**启动清理。** `cmd/zonevaultd` 在 `ResetAllMultipartUploads` 之后、开始监听之前调用新增的
`s3sync.Service.PurgeOrphans`，失败即中止启动（和紧挨着的 `ResetAllMultipartUploads` 同一个做法）：

1. 通过 `s3.Service` 新增的 `BucketIDs`（系统级全部桶 id，和已有的 `BucketRootFileIDs` 同一写法）
   拿到桶 id 集合，读出全部同步目标的 `(id, bucket_id)`，`bucket_id` 不在集合里的逐个按 id 删除
   目标及其基线。不直接写一条联表 `DELETE`：`s3sync` 不知道 `buckets` 的表名和列名，保持模块
   边界；同步目标数量很少，在 Go 里比对足够。
2. 再删 `target_id` 已经没有对应目标的基线行（两张都是 `s3sync` 自己的表，一条 `DELETE … WHERE
   target_id NOT IN (SELECT id FROM …)`）。
3. 删到了行时，启动输出一行 `removed N orphaned s3 sync target(s)`，方便部署后确认；没有就不输出。

**已知竞态（不处理，如实记录）。** 解绑时该目标恰好有一次同步在跑：`Run` 结束时 `commitRun` 的
`INSERT … ON DUPLICATE KEY UPDATE` 会把基线行写回一个已不存在的 `target_id`（在同步页删除一个
正在同步的目标，现在就已经是这样）。这些行不可见、不参与任何判断，下次启动由第 2 步删掉。解绑与
"为同一个桶新建同步目标"并发交错也可能留下一个孤儿目标，同样由启动清理兜底。拦截"同步进行中不
许解绑"需要新增一个错误态，原型里没有，不在本切片范围。

## 6. 验收标准

1. 有同步目标的桶：Web 解绑弹窗先短暂显示"正在检查…"，随后出现同步目标提示；确认解绑后页面
   提示带上被删除的同步目标，"S3 同步"页里那一行消失；本地目录、目录里的文件、外部桶里的文件
   都不受影响。
2. 没有同步目标的桶：解绑弹窗和成功提示与之前一致。
3. 用 S3 客户端删除一个配了同步目标的空桶：成功后"S3 同步"页里那一行消失。
4. 部署新版本后首次启动：若生产库里有孤儿同步目标，启动输出一行清理计数；"S3 同步"页不再有桶名
   空白的行，也不再收到对应的同步失败消息。
5. 重新绑定同名桶并重新添加同步目标：第一次同步按首次同步处理（只互相补齐，不删除任何内容）。
