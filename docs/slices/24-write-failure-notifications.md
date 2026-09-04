# 切片 24：写入失败消息通知

状态：验收通过（黑盒验收中发现并修复了消息面板层叠顺序被文件列表压住的问题，见下方
「实现与验收」补记）。
分支：`feature/slice-24-write-failure-notifications`

## 1. 可行性

**解决的问题。** [DEPLOYMENT.md §2.0](../DEPLOYMENT.md) 记录的既定行为：真实设备写入失败，
或内容写完但落地时发现目标目录已被删除/同名节点冲突，`zonevaultd` 按既定决策静默丢弃、不
重试——对应的 `upload_tasks` 行直接删除，不创建任何 `files` 节点，用户刷新"我的文件"会发现
这次上传"没有出现"，没有任何前端可见的错误提示，只有服务器日志里的
`zonewrite: 任务 N 写入失败,静默丢弃: ...`/`zonewrite: 任务 N 无法按路径 ... 落地为可见文件,
静默丢弃: ...`（[internal/zonewrite/zonewrite.go:405](../../internal/zonewrite/zonewrite.go)、
[:427](../../internal/zonewrite/zonewrite.go)）能看到。普通用户没有服务器访问权限，完全不知道
自己的上传失败了，只会觉得"文件传上去又不见了"。用户在评估当前功能是否足够投入使用时明确要求
补上这一层：新增消息表，写入失败时插入消息，前台加一个消息图标，用未读数量角标提示，点击展开
显示失败消息。

**项目边界。** 纯后端 Go（新表 + 两处失败点插入一行）+ 前端 React（新图标/角标/下拉面板）
改动，不引入新技术栈、新元数据后端或新管理入口，符合第 1 节。

**范围（已确认）。** 只覆盖 `internal/zonewrite/zonewrite.go` 里两处已知的静默丢弃点：写入
失败（`:405`）、落地失败（`:427`）。`upload_cache` 满时的 `CACHE_BUSY`
（[09-upload-cache.md](09-upload-cache.md)）是同步返回给上传请求本身的错误，前端已经能
提示，不属于"静默"丢弃，不纳入本切片。消息表结构保持通用（用户 ID + 文案 + 时间 +
已读状态），以后如果出现新的静默失败点需要通知（例如深 GC 失败），可以直接复用同一张表
插入，不必现在为假设中的未来场景扩大范围。

**技术方案（已确认的几处关键决策）：**

| 决策 | 结论 | 理由 |
| :--- | :--- | :--- |
| 消息归属 | 挂在触发失败的上传任务的所有者（`task.UserID`），只有该用户自己能看到自己的失败消息，不是管理员全局可见 | 两处失败点都天然带着 `task.UserID`；失败只影响该用户自己的上传，管理员已经有服务器日志作为运维排查入口，不需要重复一份后台可见列表 |
| 已读/清空模型 | 角标显示未读数；点击展开面板自动把当前全部消息标记已读（角标清零），消息仍保留在列表里可以回看历史；额外提供"清空"按钮一次性删除全部记录 | 已确认：兼顾"角标不常驻打扰"和"不丢失历史"，是通知类 UI 的常见模式 |
| 消息文案详细度 | 只展示用户友好的固定文案（如"文件 `<路径>` 上传失败，请重新上传"）+ 时间，不展示原始 `err` 文本；服务器日志里的原始错误保持不变，仍是运维排查失败原因的入口 | 已确认：原始错误可能带内部路径等系统细节，对用户没有实际帮助，还有暴露内部实现的风险 |
| 是否新走一轮 `/design` 原型 | 走一轮轻量原型：在已有 `designs/zonevault/pages/front/file-browser.html` 里新增这个组件的场景（正常态·无消息、有未读、展开态、清空后），不建新页面 | 已确认：图标+角标+下拉面板是全新的视觉元素，不是复用已确认交互的简单按钮（不同于切片 12"解锁"跳过原型的先例），值得在原型阶段把交互细节钉死 |
| 触发点失败如何处理 | 插入消息本身失败（例如 DB 短暂不可用）只记日志，不影响 `zonewrite` 主流程（不能让"记录失败"本身升级为新的阻断） | 和现有"静默丢弃、不重试"的既定精神一致，消息通知是锦上添花的可见性补充，不是新的关键路径 |
| 消息保留策略 | 不设服务端自动过期/清理，用户自己通过"清空"按钮管理 | DEPLOYMENT.md §2.0 本身说"偶发一两条通常是瞬时问题"，预期消息量很小，不值得为此引入定时清理任务 |

否决方案：把这套消息机制做成管理员全局可见的运维通知中心（覆盖任意失败类型、任意用户）。
理由：超出本切片要解决的具体问题（让触发失败的用户自己看到"我的上传失败了"），管理员的
监控入口本来就是服务器日志，不应该在这一个切片里把范围扩大成一整套通知系统。

**结论：建议做，方案如上；进入原型设计。**

## 2. 原型

高保真原型（`designs/zonevault/pages/front/index.html`，2026-09-04 确认；本地打开：
`python3 -m http.server --directory designs/zonevault`，访问
`pages/front/index.html?msgScenario=<default|unread|expanded|expanded-empty>`）。

**放置位置（和可行性阶段口头设想不同，原型阶段改定）。** 消息图标放进外壳侧栏的品牌行
（"ZoneVault"字样右侧），不是放进内容片段自己的 top-row。原因：真实路由里"我的文件"
（`/`）和"回收站"（`/trash`）是两个独立组件（`web-ui/src/App.tsx` 的
`HomeShell.tsx`/`TrashPage.tsx`），不共享同一个布局组件——各自的 top-row/面包屑都是
各自内容层的东西。消息通知需要在任意页面都可见，只有放进两边都会渲染的侧栏才不用在
两个组件里分别实现一份。手机宽度（`max-width: 760px`）下侧栏收成横向条，图标随品牌
文字落在同一行，用户区域仍在最右侧，验证过一版 390×844 截图无异常。

**视觉与交互（已确认）：**

- 铃铛图标（line-icon，和其它侧栏图标同一套 stroke 风格），默认态无角标。
- 有未读消息时，图标右上角叠加一个红底数字角标（`--danger` 底色，白字），复用
  `designs/zonevault/styles.css` 的既有颜色 token，不新增颜色。
- 点击图标展开一个浮层面板（定位/阴影和已有的 `user-dropdown` 同一套模式），面板宽
  300px，标题"失败消息"+右上角"清空"按钮，下面是消息列表；每条消息两行：文件路径
  （等宽字体，超长换行不截断）+ 一句友好文案"上传失败，请重新上传" + 右侧时间戳。
- 面板展开的瞬间自动把当前列表标记已读（角标清零），消息仍留在列表里可以继续查看，
  不因为"已读"而消失；关闭面板不影响列表内容。
- 空列表态（本来没有消息，或点了"清空"之后）显示居中的"没有失败消息"提示，"清空"
  按钮此时置灰不可点。

覆盖的四个场景（原型场景切换条驱动，对应 `?msgScenario=`）：默认·无消息、有未读消息
（角标"3"）、展开·有消息（角标已清零，列表可见）、展开·空列表。

**确认结论：以上放置位置和交互细节确认，进入字段/接口/数据设计。**

## 3. 字段与状态

只新增一张表，不改动既有表。按第 1 节已确认的范围，字段只覆盖"谁的、哪个路径、什么时候、
读没读"，不存储原始错误文本（第 1 节决策）、不存储消息类型/来源（YAGNI——真出现新的静默
失败点要复用这张表时，按 [feedback_schema_evolution] 的既定方式直接 `ALTER` 加字段，不
预先为假设中的未来场景设计）。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BIGINT UNSIGNED AUTO_INCREMENT PK` | |
| `user_id` | `BIGINT UNSIGNED NOT NULL` | 触发失败的上传任务所有者（`zonewrite.Task.UserID`），索引 |
| `path` | `VARCHAR(1024) NOT NULL` | 失败时任务的目标路径（`zonewrite.Task.Path`），前端拼进
"文件 `<path>` 上传失败，请重新上传" |
| `created_at` | `DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3)` | 失败发生时间 |
| `read_at` | `DATETIME(3) NULL` | `NULL` = 未读；展开面板时批量置为当前时间 |

索引：`(user_id, created_at)`，按用户查询并按时间倒序列出。

前端状态：`unreadCount`（角标数字）+ `messages: []`（面板列表），页面挂载时拉取一次
（`HomeShell.tsx`/`TrashPage.tsx` 各自的组件挂载逻辑），不引入轮询——失败本身低频、非
实时（DEPLOYMENT.md §2.0："偶发一两条通常是瞬时问题"），用户下次打开/刷新页面就能看到，
不值得为此新增一套轮询机制。

## 4. 接口

三个接口，鉴权都是 `requireAuthenticated`（任意登录用户，只操作会话对应用户自己的消息，
不接受调用方指定别的 `user_id`）：

| 方法/路径 | 说明 | 响应 |
| :--- | :--- | :--- |
| `GET /api/v1/messages` | 列出当前用户的失败消息，按 `created_at` 倒序，不分页（预期消息量很小） | `200 { "items": [{"id", "path", "createdAt", "read"}], "unreadCount": number }` |
| `POST /api/v1/messages/read-all` | 把当前用户全部未读消息标记已读（面板展开时调用） | `204` |
| `DELETE /api/v1/messages` | 清空当前用户全部消息记录 | `204` |

失败点插入消息：`internal/zonewrite/zonewrite.go` 两处静默丢弃（`:405`/`:427`）各加一行
插入；插入本身失败只记日志，不影响 `zonewrite` 主流程（第 1 节已确认）。

## 5. 数据

新增迁移 `0016_failure_messages.up.sql`，建表 `failure_messages`（字段见第 3 节）。不改动
任何既有表。

**验收标准（进入"实现与验收"步骤时对照）：**

- 触发一次真实/模拟的写入失败或落地失败，对应用户刷新页面后图标出现未读角标，数字与
  失败条数一致。
- 点击图标展开面板：角标清零，列表显示失败的文件路径、"上传失败，请重新上传"文案、
  时间；关闭再打开面板，消息仍在（不因为已读而消失）。
- 点击"清空"：列表清空，角标保持 0，刷新页面后仍是空的。
- 消息只对触发失败的用户本人可见，换一个账号登录看不到别人的失败消息。
- `/` 和 `/trash` 两个页面都能看到同一份未读角标/消息列表（不是各自独立的两份状态）。
- 既有 `internal/zonewrite`/`internal/httpapi` 测试不因这次改动失败。

确认以上字段/接口/数据设计后进入"实现与验收"步骤。

## 6. 实现与验收

**实现范围。** 按第 3-5 节设计原样实现:`internal/messages` 新包(`RecordFailure`/`List`/
`MarkAllRead`/`Clear`)、`0016_failure_messages.up.sql`、`internal/zonewrite` 两处静默丢弃点
接线(`Messages` 字段可选,未配置时行为和引入前一致)、`internal/httpapi` 三个接口
(`message_handlers.go`)、前端 `web-ui/src/api/messages.ts` + 共享组件
`web-ui/src/components/FailureMessages.tsx`(挂进 `HomeShell.tsx`/`TrashPage.tsx` 的
`sidebar-brand`)。

**自验证。**

- `internal/messages`、`internal/zonewrite`、`internal/httpapi`(含新增的
  `TestMessageHandlers` 四个子测试)相关包测试通过,真连 `config.json` 配置的 MySQL,
  `zvtest_` 前缀隔离。
- `env GOCACHE=/tmp/zonevault-go-build-cache go test -timeout 20m ./...` 全量通过。
- `npm --prefix web-ui run build` 通过(`tsc -b && vite build`,无类型错误)。
- `go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd` 通过。
- 原型四态截图见第 2 节;真实前端渲染尚未做浏览器黑盒走查,留给你的验收步骤。

**已知问题(不在本切片范围内,如实记录):** `internal/httpapi` 测试包本身(绝大多数是本
切片之前就存在的真实设备/MySQL 测试)总耗时已经卡在 Go 默认单包 600s 测试超时边缘——
自验证过程中不带 `-timeout` 的 `go test ./...` 连续跑出过一次 599.6s 通过、两次 600.0s
超时失败,与本切片引入的 4 个新子测试基本无关(已经把这批新测试从各自独立建 fixture
合并成同一份共享 fixture,新增开销压到约 3 秒)。你已经确认这个问题本切片不处理,按现状
交付;这里记录下来,避免以后看见 `go test ./...` 偶发在这个包上超时误以为是新引入的
回归。

**未验证:** 没有操作过真实 HM-SMR/ZBD 设备、生产配置或活动服务;`internal/zonewrite` 的
两处静默丢弃点目前只有单元测试覆盖(通过注入 nil/真实 `*messages.Service` 验证两条路径),
没有在真实设备上人为制造一次写入失败来端到端触发。

**黑盒验收发现的问题(已修复)。** 你验收时发现展开的消息面板被文件列表压在下面。第一次
修复(`cd88d98`,把 `.msg-dropdown` 的 `z-index` 从 20 调到 50)没找对根因,只解决了它和
`.top-row`(`z-index: 40`)的局部比较。真正原因:`.sidebar`(`position: sticky`)和
`.content`(`position: relative`)都是 `z-index: auto`,在两者最近的共同层叠上下文里只按
DOM 顺序比——`.content` 排在 `.sidebar` 之后,不管 `.msg-dropdown` 自己的 `z-index` 开多高
都会被 `.content` 整个子树压住。用 `document.elementFromPoint` 在真实构建产物上直接采样
确认后,改成给 `.sidebar` 本身加显式 `z-index: 10`(`a1be641`),让它作为整体跳到更高的
层叠档位,不再受 DOM 顺序摆布。用你截图里的同款场景(单个 `Thumbs.db` 文件)复现并验证
四个采样点全部命中面板自己的元素。
