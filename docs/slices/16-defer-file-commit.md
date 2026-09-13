# 切片 16：文件延迟落库（推翻切片 10 的 pending 节点设计）

状态：验收通过（原始设计）；2026-09-14 生产问题修复轮（§6）验收通过，含用户在真实
`/dev/sda` 设备上的黑盒复测，已合并 `main`（`f5fb232`）。
分支：`feature/slice-16-defer-file-commit`（原始实现，已删除）；本轮修复分支
`fix/zone-write-empty-file-and-rollback-cleanup`（已删除；提交 `c064778` 实现）

## 1. 可行性

**解决的问题。** 切片 10（[10-zone-write.md](10-zone-write.md)）把上传做成了两段式：
上传请求同步插入一行 `status=pending` 的 `files` 节点，后台 worker 异步把字节写进真实
zone 后再原地改成 `status=committed`。用户 2026-08-31 明确要求推翻这个设计：**在字节
真正写进 zone 之前，缓存文件不进 `files` 表**，相应地 `files.status` 这个字段也不再
需要，直接删除。

`pending` 节点带来的复杂度，本轮一并收掉：

- `files` 表要用一个只在"内容还没写完"这段窗口里有意义的字段（`status`）表达一个本该
  由"这一行是否存在"就能表达的状态。
- 下载 `pending` 文件需要专门的 `409 CONTENT_NOT_READY` 分支和前端拦截。
- worker 需要把"内容写入失败"和"pending 节点要不要跟着删"两件事耦合在一起
  （`MarkCommitted`/`Discard` 两个方法、`upload_tasks.target_file_id` 精确关联）。
- 后台看板的"文件对象"KPI 卡片要维护一个 `pending`/`committed` 分布，但 `upload_tasks`
  队列卡片本来就已经是"还有多少在途"的权威展示，两者语义重叠。

**项目边界。** 在 CLAUDE.md §1 边界内，不引入新技术栈、不换元数据后端、不新增管理入口。
纯粹是对切片 09/10 已确认设计的一次简化修订，HTTP 路由、鉴权方式、zone 分配/去重/崩溃
恢复算法（决策 3-7，[10-zone-write.md §1](10-zone-write.md)）都不变。

**决策记录（用户 2026-08-31 通过 AskUserQuestion 确认）：**

| # | 决策点 | 选定方案 | 理由 |
| :-- | :--- | :--- | :--- |
| 1 | 上传接口的同步响应 | `POST /api/v1/files/upload`/`.../upload/commit` 改回 `202 Accepted`，只回显请求参数（`name`/`parentId`/`sizeBytes`），不含 `id`/`status` | 这个节点这一刻还不存在，`201 Created` 语义不对；`202` 回显的 `name` 被前端拿来做落地轮询的匹配键（§3.6），不是只用来判断请求成功 |
| 2 | worker 落地时才发现目标目录已被删除/同目录下已有同名节点（原来在上传请求同步阶段就查过） | **不再靠 `target_file_id` 精确关联**，`upload_tasks.path` 恢复成消费时真正读取的字段：worker 按 `path` 切分成文件夹名序列，沿用户的节点树往下找，找不到某一级就是"目标目录已失效"；最终一段是文件名，交给 `Files.CreateFile` 走一次和当年"同步上传"完全一样的 `PARENT_NOT_FOUND`/`DUPLICATE_NAME` 校验。上传请求阶段仍然按 `path` 做一次前置校验（парent 是否存在、是否已有同名节点、`upload_tasks` 里是否已有其他人排队去同一个 `path`），把绝大多数冲突挡在入队之前；worker 阶段这两种校验失败按已有的"写入失败静默丢弃"路径处理（记日志、不重试、不通知用户）——复用决策 4/8 崩溃回滚的既有精神，不新增状态机 |
| 3 | 后台看板"文件对象"KPI 卡片 | 去掉 `committed`/`pending` 拆分，只保留 `total` 一个数字；"还有多少在途"继续由旁边独立的"上传队列"卡片（`taskCount`/`pendingBytes`，读 `upload_tasks`）承担 | `files` 表不再有非 committed 的行，拆分字段恒为"全部 committed"，是个没有信息量的展示；两张卡片本来就是切片 11 刻意分开的两个概念（[11-admin-dashboard.md §1](11-admin-dashboard.md)），不需要在"文件对象"卡片里重复表达 |

**本轮不做：**

- 不改变 zone 分配、跨用户去重、崩溃恢复的算法本身（[10-zone-write.md §1 决策 3-7](10-zone-write.md)
  原样保留）。
- 不改变浅 GC（切片 13）的两步算法，只修正它引用 `files.status` 的那一处查询条件
  （因为 `status` 列没了）。
- 不引入文件名/路径里 `/` 字符的显式禁止或转义——`Files.VirtualPath`/新方法
  `Files.ResolvePath` 沿用同一套"用 `/` 拼接和切分虚拟路径"的既有假设（切片 10 就是这么
  拼 `upload_tasks.path` 的，`validateName` 从未限制过这个字符），本轮不额外收紧。

**结论：做。** 本轮是对已验收切片的一次机械简化修订，UI 变化是**纯减法**（去掉切片 10
新增的"处理中"标签/脉动点/下载拦截，视觉回到切片 09 `upload-cache.html` 已确认过的状态），
不新增任何交互，跳过独立的原型阶段（见第 2 节）。字段/接口/数据的设计决策已经通过
`AskUserQuestion` 确认（2026-08-31），直接进入实现。

## 2. 原型

不新增原型页面。第一轮实现里唯一的可见变化是删除切片 10 在 `zone-write.html` 上新增的
"处理中"标签/脉动点、下载 pending 文件的 `.alert.warning` 提示——这些场景删除后，
`file-browser` 页面的视觉状态回退到切片 09 `upload-cache.html` 已经确认过的样子
（[09-upload-cache.md §2](09-upload-cache.md)）。

**2026-08-31 补充（用户直接指出的交互缺口）：** 上传接口改成 `202 Accepted` 之后，
悬浮上传面板原本"HTTP 请求一返回就标完成、关闭倒计时"的逻辑变得不诚实——这一刻文件
其实还没写进 zone，节点也还不存在。用户要求：拿到 202 之后面板不能立刻显示"已完成"，
要有一个新状态说明"正在写入 zone"，等 worker 真正把节点写出来才算完成、才刷新文件树。
这是对 202 语义的补完，不是新页面/新交互面，复用 `upload-cache.html` 已确认的悬浮面板
布局和状态条样式（`is-hashing` 的不确定进度条视觉），不单独走 `/design`。新增两个前端
状态见 §3.6。

## 3. 字段与状态

### 3.1 `files` 表：删除 `status` 列

`type=file` 的节点从"先 `pending` 再 `MarkCommitted`"改成"创建时就已知
`content_id`"——`internal/files.Service.CreateFile` 签名追加 `contentID uint64` 参数，
不再有中间态。`Node` 结构体删除 `Status` 字段和 `NodeStatus`/`StatusPending`/
`StatusCommitted` 类型；`MarkCommitted`/`Discard` 两个方法一并删除（没有 pending 节点，
也就没有"标记完成"或"丢弃"的对象）。`content_id` 列继续保持 `NULL`able（文件夹恒
`NULL`），不新增 `NOT NULL`/`CHECK` 约束——应用层保证文件行创建时 `content_id` 必然有值，
不为这条不变式新增数据库层面的强制。

### 3.2 `upload_tasks` 表：删除 `target_file_id` 列，`path` 恢复为消费时的权威字段

切片 10 引入 `target_file_id` 是因为要精确关联一个已经存在的 pending 节点；本轮节点在
worker 完成前根本不存在，这个关联失去意义。`path` 列（切片 09 建表时就有，切片 10 决定
"仅供展示，不参与消费逻辑"）现在重新成为消费时的权威字段：

- **上传阶段（同步）**：`Files.VirtualPath` 解析 `parentId` 得到虚拟路径字符串（复用切片
  10 已有方法，找不到父目录返回 `PARENT_NOT_FOUND`）；新增前置查重——按当前节点树查
  `(parentId, name)` 是否已有同名节点（`DUPLICATE_NAME`），再按 `(userID, path)` 查
  `upload_tasks` 里是否已有其它排队中的任务指向同一个虚拟路径（同样报 `DUPLICATE_NAME`，
  防止两个并发上传各自通过校验、最终在 worker 阶段才互相冲突）。两项检查都通过才插入
  `upload_tasks` 行。
- **worker 消费阶段（异步）**：按 `id` 取到最老的一行后，先解析 `(sha256, size)` 是否命中
  已有 `zone_contents`，未命中则真实分配/写入 zone（决策 3/4，逻辑不变）；拿到
  `contentID` 后，新增 `Files.ResolvePath(ctx, userID, path)` 把 `path` 按 `/` 切分、
  沿用户节点树逐级找到父目录 id（某一级找不到就是 `PARENT_NOT_FOUND`），再调用
  `Files.CreateFile(ctx, userID, parentID, name, sizeBytes, contentID)` 真正创建节点
  （这一步的 `DUPLICATE_NAME`/`PARENT_NOT_FOUND` 是上传之后、worker 处理之前发生的
  真实竞态，走下面 §3.3 的失败路径）。

### 3.3 worker 失败路径：新增"内容写完但落地失败"分支

原有失败路径只有一种（真实写入 I/O 失败，静默丢弃，见 [10-zone-write.md §1 决策 8](10-zone-write.md)
末尾一段）。本轮新增一种：**内容已经确定（去重命中或写入成功），但 `ResolvePath`/
`CreateFile` 失败**（目标目录被删除，或者同名节点在排队期间被创建）。处理方式延续同一个
"静默丢弃、记日志、不重试"精神：

- 如果这份内容是本次真实新写入的（不是去重命中）：按崩溃回滚的同一套逻辑
  `truncate` 对应 zone 段、删除刚插入的 `zone_contents` 行（+ 段），不留物理垃圾。
- 如果是去重命中的已有内容：不动 `zone_contents`（可能还有其它用户的节点引用着它）。
- 两种情况都释放缓存配额、删缓存文件、删 `upload_tasks` 行、记日志。

### 3.4 `internal/zonewrite.Reconcile` 简化

原来三步（回滚遗留 `pending` 内容行 / 清理 `target_file_id` 为 `NULL` 的历史行 / 清理
`target_file_id` 指向的 `files` 行已不存在的孤儿行）里，后两步是专门为 `target_file_id`
这个关联字段存在的，随字段删除一起去掉。只保留第一步（回滚遗留 `pending` 的
`zone_contents` 行，[10-zone-write.md §3.5](10-zone-write.md) 决策 4 的崩溃恢复，逻辑不变）。
`zonewrite.Service` 的 `FilesTable` 字段继续保留——§3.5 的浅 GC/zone 用量预测查询仍然
要按表名 JOIN `files` 表判断内容是否存活,不是只有 Reconcile 这一处用到它。

### 3.5 浅 GC / zone 用量预测查询修正

两处引用了 `files.status` 的只读查询同步修正，`files` 表里任何存在的行都等价于原来的
`status='committed'`，直接判断"存在"即可，语义不变：

- `internal/zonewrite/gc.go` 的 `deadContentIDs`（浅 GC 第一步，判定"死内容"）：
  `NOT EXISTS (... WHERE f.content_id = zc.id AND f.status = 'committed')` 改成
  `NOT EXISTS (... WHERE f.content_id = zc.id)`。
- `internal/zonewrite/usage.go` 的 `reclaimableZoneCount`（切片 14 的 zone 用量预测，
  §3.2 第三步）：`EXISTS (... WHERE f.content_id = c.id AND f.status = 'committed')` 改成
  `EXISTS (... WHERE f.content_id = c.id)`。

### 3.6 前端：上传面板新增"写入 zone 中"/"写入耗时较长"两个状态

`web-ui/src/HomeShell.tsx` 的 `UploadItem.status` 新增 `"writing"` 和 `"unknown"`
（原有 `hashing`/`uploading`/`instant`/`done`/`error` 不变）：

- 拿到 `202 Accepted` 响应（含去重命中的"秒传"路径）后，状态先转成 `writing`，不再直接
  转 `done`、不再直接刷新文件树。
- 没有专门的任务状态查询接口（本轮不新增路由，见第 4 节），前端靠轮询已有的
  `GET /api/v1/files?parentId=…`（`web-ui/src/api.ts` 新增 `uploadLanded` 包一层：按
  `parentId` 拉列表，检查是否已经出现同名 `type=file` 条目）判断"是否已落地"——上传阶段
  的前置查重（§3.2）保证同一个虚拟路径同一时间只有一个任务在排队，轮询到的同名文件条目
  可以直接当作"就是这次上传"。
- 轮询间隔 1.2 秒，最多 150 次（约 3 分钟）。命中后转 `done`，刷新文件树（只有当前正看
  着目标目录时才刷新，逻辑不变），1.8 秒后从面板移除，和原来的"完成后自动收起"节奏一致。
  超过 150 次仍未出现，转 `unknown`（警示色，文案"写入耗时较长，请稍后手动刷新查看是否
  已完成"），不当作错误处理、不提供"重试"按钮——此时缓存字节早已收下、任务可能仍在正常
  排队处理中或者命中了 §3.3 的静默丢弃路径，重新发起同名上传会被 `DUPLICATE_NAME`
  挡下（若任务还在排队）或产生一份重复内容（若任务已经完成，只是前端轮询超时错过了），
  两种结果都不对，所以交给用户自行刷新确认，而不是自动重试。
- 面板整体关闭（点击 `×`）、组件卸载都会清掉所有还在跑的轮询定时器，不留后台请求。

## 4. 接口

不新增路由。变化范围限定在 [HTTP_API.md §7](../HTTP_API.md) 已确认的 `/api/v1/files/*`
组：

- `GET /api/v1/files`（§7.1）、`POST /api/v1/files/folders`（§7.2）、
  `POST /api/v1/files/{id}/move`（§7.6）的响应体不变——这三个接口从不涉及"内容还没写完"
  这件事，`status` 字段删除对它们是净简化（原来 `type=folder` 恒不带这个键，`type=file`
  恒是 `committed`，现在文件条目也不再带这个键，前后端都少一份要维护的判断）。
- `POST /api/v1/files/upload`（§7.3）/`POST /api/v1/files/upload/commit`（§7.4）：成功
  响应从 `201` + 完整节点改成 `202 Accepted` + `{ "name": "...", "parentId": 12,
  "sizeBytes": 245760 }`（决策 1）。失败响应表不变（`PARENT_NOT_FOUND`/`DUPLICATE_NAME`/
  `CHECKSUM_MISMATCH`/`CACHE_BUSY`/`CACHE_MISS` 原样保留，`DUPLICATE_NAME` 新增一种触发
  条件：目标虚拟路径已经有其它任务在排队，见 §3.2）。
- `GET /api/v1/files/{id}/content`（§7.5）：文件节点只要能被 `Files.Get` 到就已经是
  committed 的，删除 `409 CONTENT_NOT_READY` 分支；`503 CONTENT_UNAVAILABLE`（设备当前
  不可用）保留。

## 5. 数据

新增两个迁移文件，遵循 [SCHEMA.md §2](../SCHEMA.md) 已确认的"数据库当源码维护"方式，
不改动 `0009_files.up.sql`/`0010_upload_tasks_add_target_file_id.up.sql` 本身：

### 5.1 `internal/migrate/sql/0011_files_drop_status.up.sql`

```sql
ALTER TABLE `files`
  DROP CHECK `chk_files_status`,
  DROP COLUMN `status`;
```

### 5.2 `internal/migrate/sql/0012_upload_tasks_drop_target_file_id.up.sql`

```sql
ALTER TABLE `upload_tasks`
  DROP COLUMN `target_file_id`;
```

**升级风险（0011 对已运行过切片 10 代码的正式库）**：`status='pending'` 的历史行
`content_id` 是 `NULL`，删列后无法再区分"半成品"和"正常文件"。正式库升级前必须先确认
没有这类残留行——完整的操作步骤见 [DEPLOYMENT.md §2.3](../DEPLOYMENT.md)。这台机器目前
只跑过 `zvtest_` 测试库，本轮实现和自验证没有触碰过 `config.json` 指向的正式数据库。

验收通过后回写：`docs/SCHEMA.md` §3.6（`files`）删除 `status` 行、更新变更历史；§3.5
（`upload_tasks`）删除 `target_file_id` 行、把 `path` 的说明从"仅供展示"改成"消费时的
权威字段"；`docs/HTTP_API.md` §7/§8 按第 4 节改写。

**确认结论（2026-08-31，用户通过 AskUserQuestion 确认）：** 三处决策（响应形状/worker
落地失败处理/看板卡片）均按本文档设计确定，进入实现。

## 6. 生产问题定位与修复（2026-09-13）

**现象。** 你用真实设备（`/dev/sda`，正式库）上传一个目录，日志出现两组"回滚 truncate
失败"+"写入失败，静默丢弃"（分别指向 zone 41/51，后者报错文案不同：一个是
`read content for zone 41: EOF`，一个是 `open cached file: ... no such file or
directory`）。只读核对正式库（`upload_tasks`/`zone_contents`/`failure_messages`，均为
`SELECT`，未写入、未碰任何真实块设备/挂载点）确认对应的两个文件是 `.nojekyll`
（GitHub Pages 标准占位空文件）和 `.hugo_build.lock`（Hugo 构建锁文件）——都是 0 字节。

**根因，三个关联的 bug：**

1. **0 字节文件上传必现失败（直接原因，和硬件无关）。** `AllocateSegments`
   （`alloc.go`）对 0 字节内容强制按 1 字节分配空间("sequential zone 没有写 0 字节这
   回事")，但 `writeSegments`/`storage.ZoneFS.AppendFrom` 真正写入时，这 1 字节是从
   上传缓存文件里读出来的——0 字节文件的缓存文件本来就是 0 字节，`io.ReadFull` 立刻
   `EOF`。任何 0 字节文件上传，不管哪块盘，都会 100% 走到写入失败分支。
2. **真实 zonefs 不支持截断到非零偏移（顺带发现的硬件限制，和切片 10 当年的
   O_DIRECT 发现同一类问题）。** [10-zone-write.md §1 决策 4](10-zone-write.md) 的
   `truncateSegments` 回滚假定可以把 zone truncate 回任意记录的 offset，但真实
   zonefs 只认 truncate 到 0（触发 Zone Reset）或满容量（触发 Finish），其它偏移一律
   被内核拒绝返回 `EPERM`——顺序 zone 的写指针只能整体复位，没有"回退到任意中间
   位置"这个硬件操作。测试用的合成挂载点是普通文件系统，truncate 到任意偏移天然
   成功，这个限制从未被自动化测试或此前的真机验收触发过（此前的失败都恰好发生在
   offset=0 的场景）。这次因为失败发生在读缓存这一步、真实 zone 还没写一个字节，
   回滚失败没有造成真的物理泄漏；但这个限制本身是真实的，以后任何"写到一半真的
   报错"都救不回来，只能靠已有的深度 GC 孤儿 zone 探测事后收编。
3. **`cleanupTask` 不看是否还有排队中的同内容任务就删共享缓存文件（由前两个连带
   暴露，和空文件无关，任意重复内容都会中招）。** 同一个 `(sha256, user_id)` 可能有
   多行 `upload_tasks` 共享同一份缓存文件（这次是多个 `.nojekyll`/`.hugo_build.lock`）；
   第一个任务写入失败后，`cleanupTask` 照样删掉这份共享缓存，后面排队的同内容任务
   再处理到时开不到源文件——这就是两条日志报错文案不同的原因。

**修复（`internal/zonewrite/alloc.go`/`zonewrite.go`，不改接口、不改表结构）：**

- `ConsumeOne` 对 `task.SizeBytes == 0` 单独处理：不分配、不碰真实 zone，直接记一行
  0 段的 `zone_contents`（仍复用现有"唯一 status=ok 设备"前置检查），下载这类文件按
  既有逻辑自然返回 0 字节。首次提交后，后续同内容的 0 字节文件走已有去重命中路径。
- `truncateSegments` 只对 `Offset == 0` 的段真的调用 `Truncate`；非零偏移不再尝试，
  只记一条信息日志——残留的物理空间留给 [17-deep-gc.md](17-deep-gc.md)/
  [18-orphan-zone-reclaim.md](18-orphan-zone-reclaim.md) 已有的孤儿 zone 探测事后
  收编，那条链路本来就是为"zone 物理占用比 DB 认知更多"设计的。两处"回滚 truncate
  失败"日志去掉了原来"真实磁盘占用可能和分配器认知不一致"这句容易误导的推测性
  措辞。
- `cleanupTask` 删共享缓存文件前，新增 `otherTasksShareCache` 查询：`upload_tasks`
  里还有其它行指向同一个 `(sha256, user_id)` 就不删，留给最后处理到的那一行收尾时
  再删；查询本身失败按保守方向处理（暂不删，顶多多占一点缓存配额）。

**测试覆盖（新增，均通过）：**

- `internal/zonewrite/alloc_test.go`：`TestTruncateSegmentsSkipsNonZeroOffset`/
  `TestTruncateSegmentsStillResetsZeroOffset`。
- `internal/zonewrite/service_test.go`：
  `TestConsumeOneCommitsZeroByteContentWithoutTouchingDevice`（0 字节内容不碰任何
  合成 zone 文件、下载精确返回 0 字节）、`TestConsumeOneDedupsZeroByteContentAcrossFiles`、
  `TestConsumeOneKeepsSharedCacheFileUntilLastSiblingProcessed`（用一个比声明大小
  短的缓存文件制造确定性写入失败，验证共享缓存文件在还有排队任务时不会被提前删除，
  处理完最后一个引用者后才真的删除）。

**验证命令与结果（均通过，未回归）：**

```
go build ./...                                                    # 通过
go vet ./...                                                       # 通过
go test ./internal/zonewrite/... -timeout 1200s -v                 # 69 个测试全过（1131.9s）
make test                                                          # 全部包 ok
  # httpapi 2563.9s / s3api 766.0s / s3sync 1106.0s / zonewrite 1132.4s，均在预期范围
```

**真实环境边界。** 定位阶段只读核对了 `config.json` 指向的正式 MySQL（`upload_tasks`/
`zone_contents`/`failure_messages`，均为 `SELECT`，查完即删除临时诊断程序）；自验证
全部用合成 `zonefs` 挂载点（磁盘临时目录）和 `zvtest_` 前缀表，没有写入、格式化、
挂载、卸载过任何真实块设备。

**未覆盖，留给你黑盒验收：** 用真实 `/dev/sda` 重新上传同一批目录（至少包含一个 0
字节文件，比如原样重传 `.nojekyll`/`.hugo_build.lock` 所在的目录），确认这类文件这次
能正常出现在文件列表并可下载、内容为 0 字节；确认不再出现本节开头那两行"回滚
truncate 失败"噪音日志。
