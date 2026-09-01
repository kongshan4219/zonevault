# 切片 10：zone 写入

状态：验收通过（pending 节点设计后被切片 16 推翻，见该文档）
分支：`feature/slice-10-zone-write`

## 1. 可行性

**解决的问题。** 切片 09 之后，系统里有两个悬而未决的缺口：

1. **`upload_tasks` 是一个只写不读的队列**——每次真实上传都往里插一行，但没有任何代码消费它，
   上传缓存目录占用只增不减（[09-upload-cache.md §1 决策 8](09-upload-cache.md)）。
2. **下载读的是本地缓存文件，不是真实 zone**——`internal/files.CacheRef` 指向 `uploadcache`
   目录，切片 06/07 已经能发现、登记、格式化的 HM-SMR 设备至今没有真正接收过一个字节。
3. **文件浏览树是纯内存态**（[08-file-browser.md §3.2 决策](08-file-browser.md)），重启即
   清空——08/09 两份文档都写明"等真实 zone 存储引擎接入的后续切片"解决，就是本切片。

三者是同一件事的三个侧面：把 `upload_tasks` 里排队的字节真正写进 zone，并让"用户重启后还能
看到自己的文件"这件事成立。

**项目边界。** 在 AGENTS.md §1 边界内，不引入新管理入口、不换元数据后端。**不新增系统级
运行时依赖**——zonefs 的 `seq/N` 是普通文件，写入用标准 `os.OpenFile`/`Write`，不像切片 07
的 `mkzonefs` 需要 `os/exec` 调用外部工具。

**真实设备现状（2026-08-30 你已确认）：** `/dev/sda` 此前在切片 07 黑盒验收时被人工用错误的
`uid=1001,gid=1001` 执行过 `mkzonefs -f`（[07-device-format.md 第 6 节](07-device-format.md)
末尾"仍未解决，留给你决定"），现已由你/运维修好，用正确的
`uid=1000,gid=1000`（当前 `zonevaultd` 运行身份）重新格式化，当前可写。本切片的真实黑盒
验收可以在这块盘上进行。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 本轮做多大 | **只做单设备、顺序分配、无 GC 的最小可用写入链路**：消费 `upload_tasks` → 按 `(sha256, size)` 查重 → 未命中则分配 zone、写字节、校验 → 落两张新的持久化表 → 删任务行和缓存文件。下载改读 zone | 完整版（跨 zone GC、租约崩溃恢复的全部细节、多设备）远超一个切片，[08-file-browser.md §1](08-file-browser.md) 已有结论，本轮继续只吃"字节从缓存挪到 zone、扛过重启、同内容不重复占空间"这一口 |
| 2 | 写入目标设备怎么选 | **系统里必须存在且只能有一个 `status=ok` 的已登记设备**，作为唯一写入目标；没有或有多个都视为配置错误，消费队列时报错等待人工处理 | 多设备分配（选哪块盘、故障转移）是独立的复杂问题，本机目前也确实只有一块真实 HM-SMR 盘，不为不存在的场景设计 |
| 3 | Zone 分配算法 | **顺序游标分配**，移植参考项目 `/home/kongshan/Documents/project/go/src/smr-manager` 的 `internal/smr/zone_alloc.go` 核心思路：从上次写到的 zone 开始，按 4K 对齐往后写，一个文件可以跨多个 zone（大文件），多个小文件可以共享同一个 zone 的剩余空间 | 每文件独占整数个 zone：实现更简单，但 256 MiB 一个 zone、`nr_zones` 有限，网盘场景大量小文件会迅速打满 zone 数量，不现实 |
| 4 | 崩溃恢复 | **移植参考项目 `operations.go` 的 PENDING 意图日志 + truncate 回滚**：写入前先在新表插一行"打算往 zone X 偏移 Y 写这些字节、状态 `pending`"，写完成功后才转成 `committed`；启动时发现遗留的 `pending` 行，把对应 zone truncate 回记录的起始偏移，让 `upload_tasks` 里原来的任务行（还没删）重新走一遍消费流程 | 不加意图日志：崩溃后无法区分"zone 文件尾部的字节是崩溃残留"还是"合法已提交内容"，`zonefs` 本身不提供这个信息，必须自己记 |
| 5 | 内容去重 | **真实做，按 `(sha256, size)` 跨用户复用已写 zone 内容**（用户 2026-08-30 明确要求，修订了原先"沿用切片 09 不做跨用户去重"的草案）：消费一行 `upload_tasks` 时先查是否已有别的用户/路径写过这份内容，命中就跳过真实 zone 写入、只插一行文件记录指向已有内容；未命中才走决策 4 的完整写入流程 | 沿用切片 09 决策 7"接受跨用户重复占用"：那一条明确限定在**缓存层、临时、有界**（[09-upload-cache.md §1 决策 7](09-upload-cache.md)），本轮到了 zone 这一层，重复占用不再是临时的（没有 GC 会消费掉它），必须现在解决，不能继续照搬缓存层的态度 |
| 6 | 文件元数据持久化 | **拆成两张表**：`zone_contents`（内容账本，`sha256`+`size_bytes` 唯一，记录写在哪些 zone/偏移）+ `files`（用户可见记录，`owner_id`+虚拟路径+`content_id` 外键指向 `zone_contents`，多个用户/路径可以指向同一个 `content_id`）。`zonevaultd` 启动时用 `files` 表重建每个用户的内存浏览树（文件夹从路径反推） | 继续保持浏览树纯内存、只让字节落 zone：重启后文件还是从用户视角消失，没有解决 08/09 文档明确要解决的问题；单表方案（不拆 content/file 两层）无法表达"多个用户指向同一份物理内容"这个决策 5 要求的引用关系 |
| 7 | 并发写入 | **进程内单一全局锁**串行化所有真实 zone 写入（[09-upload-cache.md §1 决策 2](09-upload-cache.md) 已预告"这个必要性留到下一个切片写 zone 时才成立"）——zone 只有一个写指针，多个写请求必须排队 | 每 zone 一把细粒度锁：顺序分配算法本身就是单游标推进，细粒度锁没有实际并发收益，只增加复杂度 |
| 8 | 消费 `upload_tasks` 的时机 | **异步**：上传请求里同步完成"落缓存 + 重名校验 + 插一行 `files`（状态 `pending`）"就立刻返回，文件**立刻**出现在列表里（不改变现有"上传完成即可见"的体验），只是带"处理中"标记；后台 worker 按顺序消费，命中去重或写完 zone 后把该行状态改成 `committed` 并填 `content_id`（用户 2026-08-30 明确要求，推翻了"同步写完 zone 再返回"的推荐方案） | 同步（曾经推荐）：上传接口当场写完 zone 才返回，无需新交互、可以跳过原型阶段，但会让上传响应时间随 zone 写入变长；用户明确选择异步，接受多一个"处理中"UI 状态换取更快的上传响应 |

`pending` 状态同时是决策 4 崩溃恢复要用的记录——服务器中途挂了，启动时 `Reconcile` 一样能
发现"这行还是 `pending`"，接着处理，不用为 UI 异步状态和崩溃恢复各起一套机制。

**跨用户去重不向上暴露到上传接口**（用户 2026-08-30 明确选择）：`POST /api/v1/files/upload`
及免传的 `.../upload/commit` 行为不变，"秒传"依旧只检查上传者自己的本地缓存
（[09-upload-cache.md §4](09-upload-cache.md)）；决策 5 的跨用户去重只发生在后台消费
`upload_tasks` 这一步，客户端感知不到、也不需要新交互。

**本轮仍然不做**（留给更后面的切片，如果将来有需求）：

- GC/空间回收——`zone_contents` 本轮只增不减，`files` 行删除不联动清理（沿用
  [09-upload-cache.md §1 决策 10](09-upload-cache.md)"删除只动可见层"的精神）。
- 多设备分配、故障转移。
- 文件夹结构的复杂查询（分页/搜索，[08-file-browser.md §1 决策 2](08-file-browser.md)
  已排除）。
- 存储用量统计展示（沿用切片 02/08 的固定占位文案）。

**风险与真实验证边界。** 写入是真实、不可逆的设备写操作，执行前会按 AGENTS.md §6 把确切
命令/操作范围列出来确认；自动化测试用合成 `zonefs` 目录树（`t.TempDir()`）覆盖分配/崩溃
恢复逻辑，不需要真实设备；只有黑盒验收阶段才会真正写 `/dev/sda`。

**结论：做。** 本轮走到 AGENTS.md §4 的第 1 步（可行性），确认后进入原型设计——本轮因决策 8
（异步 + `pending` 状态）引入真实 UI 变化（文件列表新增"处理中"态、下载 `pending` 文件的
提示），需要走原型阶段，不能跳过。

**可行性确认结论（2026-08-30，用户确认）：** 决策 1-4/6/7 按初始方案确认；决策 5（内容
去重）由用户修订为"真实做、按 sha256+size 跨用户复用"，连带决策 6 从单表改为两表；决策 8
（消费时机）由用户修订为"异步"，连带确认需要走原型阶段。进入下一步（原型）。

## 2. 原型

新增原型页面 `designs/zonevault/pages/zone-write.html`。这是 `upload-cache.html`（切片 09
已确认状态）的下一个状态，不是新页面——外壳（侧栏/顶栏/面包屑/上传悬浮面板）和已确认的
组件类（`.data-table`/`.dialog-*`/`.tag*`/`.alert.*`）原样保留，`upload-cache.html` 本身
按 AGENTS.md §3 留作切片 09 的决策记录，不回改。

**页面结构改动：**

```
外壳、目录导航、上传交互与 upload-cache.html 完全一致

文件列表新增 pending/committed 两态（文件夹节点不受影响）：
  文件名旁新增"处理中"标签（琥珀色系 + 轻微脉动圆点，warning 色调而非 danger——
  这是"正在处理"，不是"出错了"），列表/网格视图都要展示，committed 行不带标签、
  和现有渲染完全一样

  行操作列：pending 行的"下载"按钮仍可点击（不做成禁用态——禁用态更适合"这个
  用户没权限"这类静态判断，pending 是会自己变化的临时状态）；点击后走已有的
  alert 提示条（.alert.warning，和设备详情页"未挂载"同一套颜色语义），文案
  "内容还在写入存储中，请稍后重试"，3 秒后自动消失，不发明新提示样式

  "重命名/移动"、"删除"对 pending 行不做任何拦截或过渡态——只操作虚拟路径
  记录，和内容是否写完 zone 无关；worker 恰好在这几秒处理完的竞态不在 UI 层
  体现（后端顶多多写一份马上被丢弃的 zone 内容，本轮本来就不做 GC，不影响
  正确性），不为一个纯后端时序问题引入 UI 复杂度
```

**场景切换条新增 5 个**（在切片 09 已有场景基础上，不删除旧场景）：

| key | 标签 | 验证点 |
| :--- | :--- | :--- |
| `pending-mixed` | 切片10·pending 与 committed 混排 | 列表视图，2 个 pending 行和 4 个 committed 行混排，视觉区分度 |
| `pending-mixed-grid` | 切片10·pending·网格视图 | 同一份数据的网格视图 |
| `pending-download` | 切片10·下载 pending 文件·提示 | 点击 pending 行下载后的 `.alert.warning` 提示 |
| `move-pending` | 切片10·移动/重命名 pending 文件 | 确认弹窗对 pending 行正常打开，无特殊状态 |
| `delete-pending` | 切片10·删除确认·pending 文件 | 确认弹窗对 pending 行正常打开，无特殊状态 |

已用无头 Chrome 对全部 5 个新场景截图核对（含 JS 语法检查），渲染符合预期，未发现问题。

**设计取舍：**

| 决策点 | 选定方案 | 理由 |
| :--- | :--- | :--- |
| pending 标签配色 | warning（琥珀色）而不是 danger 或纯灰 | danger 会让用户误以为出错了需要处理；纯灰/低对比度不够醒目，容易被忽略掉这是一个会变化的临时状态；warning 语义上就是"正常流程中的等待"，和设备详情页"未挂载"用的是同一套颜色 |
| pulse-dot 轻微脉动 | 用一个小圆点做透明度脉动，不用整行闪烁或骨架屏 | 列表态是持续存在的（可能挂几秒到几十秒），整行动画容易让人分心，一个克制的脉动点足够传达"这是活的，不是卡住了"，且不干扰同行其它信息的可读性 |
| 下载按钮不禁用 | pending 行下载按钮保持可点，点击后走已有 alert 提示 | 禁用+置灰是"永久不可用"的视觉语言，pending 会自己变成 committed；保持可点、点击后即时反馈，用户不会误以为这个按钮坏了 |
| 重命名/移动/删除不做过渡态 | 完全复用普通文件的确认弹窗，不新增"操作中"态 | 这两个操作只碰虚拟路径记录，和 zone 写入是否完成无关；为一个纯后端竞态（worker 处理完的同时用户在删除）在 UI 上做体感，收益不成比例，后端保证正确性即可（决策见第 1 节） |

**原型确认结论（2026-08-30，用户确认）：** 用户回复「确认」，pending/committed 视觉区分、
下载提示、重命名/移动/删除不拦截均按本节设计确定，进入下一步（字段与状态）。

## 3. 字段与状态

### 3.1 持久化架构（2026-08-30 修订）：`files` 改为节点表，内存树是它的运行时镜像

**这一版推翻了本节最初的"只有带内容的文件落库、路径存整串字符串"方案**（用户
2026-08-30 明确要求"files 表需要使用 node 节点形式"）。改用节点表还顺带修好一个原方案
没考虑到的 bug：整串路径方案下，移动一个非空文件夹要级联改写它全部子孙的 `path` 字符
串；节点表用 `parent_id` 自引用，移动一个文件夹只需要改这一行自己的 `parent_id`，子孙
一个字节都不用动。

`files` 表现在直接对齐 `internal/files.Node` 的形状（`id`/`owner_id`/`parent_id`/
`name`/`type`），**文件夹节点也持久化**（不再是"只有文件落库"）——这是节点表设计的
自然结果：一旦用 `parent_id` 邻接表，多存一个文件夹行的边际成本几乎是零，专门为"只存
文件、文件夹靠路径反推"省一张表反而要多写一段路径重建逻辑，得不偿失。这也意味着
`id` 现在是**跨重启稳定**的持久化主键，不再是切片 08 说的"进程内自增、重启即变"——
`internal/files.Service` 启动时直接按 `SELECT * FROM files WHERE owner_id=? ORDER BY
id` 重建内存 map，行的 `id`/`parent_id` 原样带回内存，不用另外分配。

`internal/files.Service` 的内存树本身不推翻——它仍然是每次请求实际读取的权威数据，
保留全部现有的名称查重/移动环检测/递归删除逻辑；本轮给它加一个 `DB *sql.DB` 字段
（和 `devices.Service`/`uploadcache.Service` 同一个注入风格），**每一次节点增删改
（文件夹和文件都算）都写穿透到 `files` 表**，不再区分"文件夹不落库"。

### 3.2 `files`：节点表

| 字段 | 说明 |
| :--- | :--- |
| `id` | 主键，跨重启稳定，就是 `internal/files.Node.ID` |
| `owner_id` | 对应 `users.id`，应用层维护 |
| `parent_id` | 自引用 `files.id`；**根目录用哨兵值 `0`，不用 `NULL`**（技术原因见下） |
| `name` | 文件/文件夹名，对齐 `Node.Name`（≤255 字符） |
| `type` | `folder` 或 `file`（`CHECK` 约束，风格同 `users.state`） |
| `size_bytes` | 文件夹恒为 `0`；文件在上传时已知（缓存已经落盘，`pending` 期间也有值） |
| `status` | 仅 `type='file'` 有意义：`pending`（默认）或 `committed`；文件夹这一列是 `NULL` |
| `content_id` | 仅 `type='file'` 且 `status='committed'` 有值，指向 `zone_contents.id` |
| `created_at` / `modified_at` | 创建 / 最近一次改名或移动的时间 |

**唯一索引 `uq_files_owner_parent_name (owner_id, parent_id, name)`**：`name` 只有
255 字符，`utf8mb4` 下最多 1020 字节，同 `owner_id`/`parent_id` 一起远低于 InnoDB
3072 字节的索引前缀上限——不再需要上一版"整串路径超长、只能靠 `path_hash` 曲线救国"
那个技术变通，节点表把这个问题连根拔掉了。

**`parent_id` 用哨兵值 `0` 表示根目录，不用 `NULL`**：MySQL 的唯一索引里 `NULL`
和 `NULL` 永远不相等，如果根目录下两个文件都填 `NULL`，唯一索引完全拦不住这个重名
（`nameTaken` 检查只能靠应用层，DB 层没有兜底，和 `users.uq_users_username` 这类
"DB 兜底防重"的既有风格不一致）。`id` 从 `1` 开始自增，`0` 永远不是一个真实节点的
`id`，用作哨兵不会和任何真实数据冲突。

### 3.3 `zone_contents` + `zone_content_segments`：内容账本（合并了原来的意图表）

**这一版把原方案里独立的 `zone_write_intents`/`zone_write_intent_segments` 合并进
`zone_contents`/`zone_content_segments`**（用户 2026-08-30 明确要求），用一个
`status` 字段区分"正在写、还没确认成功"和"已确认"，不再单独维护两组几乎同形状的表。
能这样合并的前提是决策 7 的全局写锁：任意时刻最多一个真实 zone 写入在进行，"一份内容
从开始写到成功或失败"这段时间里，`zone_contents` 顶多只有一行处于 `pending`，不会有
两个写入者互相踩这同一行。

`zone_contents`（一份内容对应一行，跨用户共享）：

| 字段 | 说明 |
| :--- | :--- |
| `id` | 主键 |
| `sha256` / `size_bytes` | 联合唯一，决策 5 去重查找的键 |
| `device_id` | 对应 `devices.id`——决策 2 限定任意时刻只有一个 `ok` 设备可写，但历史内容仍需要知道当初写在哪块盘上才能定位挂载点 |
| `status` | `pending`（写入前插入）或 `committed`（写入成功后原地 `UPDATE`） |
| `created_at` | 行创建（即开始写入）时间 |

`zone_content_segments`（一份内容可能跨多个 zone，决策 3 的顺序分配 + 多文件共享
zone 剩余空间意味着段数不固定，必须是子表；写入前和写入后用的是同一张表、同一批行，
成功时不搬迁数据）：

| 字段 | 说明 |
| :--- | :--- |
| `id` | 主键 |
| `content_id` | 对应 `zone_contents.id` |
| `segment_order` | 从 0 开始，重建字节流时的拼接顺序 |
| `zone` | 目标设备 `seq/` 下的 zone 编号 |
| `offset` | 这个 zone 文件内的起始字节偏移（写入前是"计划从哪开始"，也是失败/崩溃时回滚 truncate 的目标值） |
| `length` | 这一段的字节长度 |

**不存挂载点**：读取时按 `device_id` 现场调用 `internal/storage` 定位当前挂载点（和
切片 06/07 的"不存挂载状态，全部实时探测"一致），拼出 `<mount>/seq/<zone>` 再按
`offset`/`length` 读取。

**失败与崩溃恢复复用同一套回滚逻辑**：写入前 `INSERT zone_contents(status='pending')
+ segments`；成功后原地 `UPDATE status='committed'`，不删不改段；真实写入失败（用户
2026-08-30 确认：静默丢弃）或服务器崩溃后启动发现遗留 `pending` 行，两条路径最终都是
"把这份内容涉及的每个 zone 文件 truncate 回该段记录的 `offset`，再 `DELETE` 这一行
（连同它的 `zone_content_segments`）"——一个是捕获到的错误触发，一个是启动时的发现
触发，回滚代码只写一份。不 truncate 直接删行的话，失败留下的半截字节会被下一次分配
算法当成"已使用空间"，是真实的磁盘泄漏。

### 3.4 `upload_tasks` 新增列：`target_file_id`

切片 09 的 `upload_tasks.path` 是写入时的快照值，本轮消费时不再够用——用户可能在
worker 处理到这一行之前就把文件改了名/挪了目录，`path` 快照会和这时 `files` 里的
真实 `parent_id`/`name` 不一致。本轮改成按 `id` 精确关联：`ALTER TABLE upload_tasks
ADD COLUMN target_file_id BIGINT UNSIGNED NULL`（新迁移文件
`0010_upload_tasks_add_target_file_id.up.sql`，不改动已执行的 `0006`；这是四个新
迁移文件里编号最后的一个，前三个依次是 `0007_zone_contents.up.sql`/
`0008_zone_content_segments.up.sql`/`0009_files.up.sql`，见第 5 节完整 DDL）。上传请求
同一次处理里先插 `files`（`type='file'`, `status='pending'`）拿到新 `id`，再插这一行
`upload_tasks` 把 `id` 填进 `target_file_id`。

**为什么允许 `NULL`（而不是 `NOT NULL`）**：如果你已经用切片 09 的代码真实跑过
`zonevaultd`（不是 `zvtest_` 测试库），正式 `upload_tasks` 表里可能已经有历史行——
它们是在 `files` 表存在之前插入的，没有对应的 `files.id` 可以回填。`target_file_id
IS NULL` 就是这批历史行的标记，启动 `Reconcile`（3.6 节）会把它们连同缓存文件一起
清理掉，不会尝试处理——这些文件本来就已经在切片 09/10 之间的某次重启中从用户的浏览
树里消失过一次，清理它们不是新的数据丢失。`path` 列继续保留（不删除、不再读取），
纯粹是历史遗留的展示性字段。

### 3.5 消费流程与状态机

上传请求（仍是同步，决策 8）：`uploadcache` 落缓存 → `files` 重名校验（现在是 DB
唯一索引兜底的同一条校验，见 3.2 节）→ 插入 `files` 行（`status=pending`）→ 插入
`upload_tasks` 行（带 `target_file_id`）→ 返回响应。**接口响应里的文件条目本轮新增
`status` 字段**（第 4 节正式定义）——原型已经确认前端要用它渲染"处理中"标签。

后台 worker（单一全局锁串行，决策 7；本轮不引入定时轮询之外的触发机制，`zonevaultd`
起一个循环 goroutine，处理完一行立刻处理下一行，队列空了短暂休眠再检查）：

```
取 upload_tasks 里最老的一行(按 id 升序)
  按 (sha256, size_bytes) 查 zone_contents 里 status='committed' 的行
    命中 → UPDATE files SET status='committed', content_id=<已有 id>
           DELETE upload_tasks 这一行；释放缓存准入额度；删缓存文件
    未命中 → 按决策 3 顺序分配算法(现场扫描真实 zonefs 状态，见 3.6 节)得到段列表
             INSERT zone_contents(status='pending') + segments
             把缓存文件字节流式复制进对应 zone 段，边写边校验 sha256
             成功 → UPDATE zone_contents SET status='committed'(原地，不搬数据)
                    UPDATE files SET status='committed', content_id=<该 id>
                    DELETE upload_tasks 这一行；释放缓存准入额度；删缓存文件
             失败 → truncate 对应 zone 文件回 segments 记录的 offset(3.3 节回滚逻辑)
                    DELETE zone_contents 这一行(+segments)
                    DELETE files 这一行；DELETE upload_tasks 这一行(用户 2026-08-30
                    确认：静默丢弃，服务端记日志，不引入 failed 状态和重试机制)
```

`files`/`upload_tasks` 的更新和内存树的对应节点更新在同一次调用里完成（新增
`internal/files.Service.MarkCommitted`/内部丢弃方法，持锁修改内存 map 的同时写库），
不存在"DB 已提交但内存还没变"的窗口。

启动时的 `Reconcile` 顺序：`uploadcache.Reconcile()`（切片 09 已有，先跑，清理缓存
目录和 `upload_tasks` 的孤儿）→ 本轮新增 `zonewrite.Reconcile()`：清理遗留的
`zone_contents(status='pending')`（truncate 回滚，见 3.3 节）→ 清理
`target_file_id IS NULL` 的历史行（3.4 节）→ 清理 `target_file_id` 指向的 `files`
行已经不存在的行（用户在 worker 处理前就删除了这个 pending 文件——直接删
`upload_tasks` 这一行，没有 zone 内容需要回滚，因为还没开始写）。

### 3.6 Zone 分配：不持久化游标，每次现场扫描真实状态

决策 3 的顺序分配算法**不额外存一个"当前写到哪个 zone"的游标**，而是每次都现场
`os.ReadDir` 设备的 `seq/` 目录、按 zone 编号排序、找到第一个还有剩余空间的 zone 开始
分配（直接移植参考项目 `zone_alloc.go` 的 `AllocateZonesFromDir` 逻辑，不改算法本身）。

**取舍**：本机真实设备有 52156 个 zone，最坏情况下这次扫描要 `stat` 数万个文件，比维护
一个持久化游标慢。选择不持久化是因为 zonefs 的 zone 文件大小本身就是唯一可信的"写到
哪了"的真相——游标是一份可能和真相脱节的缓存，脱节的后果是写坏数据或漏用空间，而
"扫描慢一点"只是后台 worker（不阻塞用户请求）多花几百毫秒到一两秒。3.3 节的崩溃回滚
（truncate 回段记录的偏移）依赖的正是"zone 文件大小 = 真实写入进度"这条不变式，如果
另外维护一个游标，回滚时还要同步游标，多一个出错的地方。

### 3.7 单一可写设备：不新增字段，请求时实时判定

决策 2"系统里必须只有一个 `status=ok` 的已登记设备"不落库、不加配置项——worker 每次
要真正写 zone 之前，查 `devices` 表全部行 + 复用 `internal/storage.CheckDeviceStatus`
实时判定每一行的状态，数出当前 `status=ok` 的设备数：不等于 1 就把这一轮消费跳过（这一
行 `upload_tasks` 留在队列里，等下一轮重新判定），记服务端日志说明原因（0 个/多个）。
这和设备状态本身"实时探测、不落库"（切片 06 决策）是同一个原则的延伸。

**本节待确认要点**：`files` 改节点表（文件夹随之持久化、`id` 变成跨重启稳定、
`parent_id=0` 作根目录哨兵）、`zone_write_intents` 合并进 `zone_contents`（一张表
两态）——这两处是这一轮刚谈妥的调整；其余（`target_file_id` 关联、zone 分配不持久化
游标、单设备判定不落库、失败静默丢弃）延续此前已确认的方向。

**字段与状态确认结论（2026-08-30，用户确认）：** 用户回复「确认」，进入下一步（接口）。

## 4. 接口

不新增路由，全部落在 [HTTP_API.md §7](../HTTP_API.md) 已确认的 `/api/v1/files/*`
组内，鉴权、错误信封、节点定位方式不变。变化分两类：既有响应体新增字段，和 §7.5
下载的行为改写。

### 4.1 既有接口响应新增字段：`status`（仅 `type: "file"` 的条目才有）

`GET /api/v1/files`（§7.1）的 `items[]`、`POST /api/v1/files/folders`（§7.2，恒无此
字段）、`POST /api/v1/files/upload`（§7.3）、`POST /api/v1/files/upload/commit`
（§7.4）、`POST /api/v1/files/{id}/move`（§7.6）的响应节点，统一新增：

```json
{ "id": 16, "name": "季度报告.xlsx", "type": "file", "sizeBytes": 1887436,
  "modifiedAt": "2026-08-30T12:00:00Z", "status": "pending" }
```

`status` 只有两个取值 `"pending"`/`"committed"`，`type: "folder"` 的条目**不带这个
字段**（不是 `null`，是键本身不出现，和 `folder` 字段用 `null` 表示根目录是两种不同
的"没有"——这里是"这个概念对文件夹不适用"，不是"有这个概念但取值为空"）。

§7.3/§7.4 成功响应（`201`）里的节点 `status` 恒为 `"pending"`——决策 8 已确认的异步
消费不向上暴露，客户端永远看不到"刚好命中跨用户去重、立即 committed"这种情况，统一从
`pending` 起步，交给后续的列表刷新自然显示 `committed`。

不改变这几个接口现有的失败响应表（§7.1-§7.4/§7.6 原有的 `error.code` 都不变）。

### 4.2 `GET /api/v1/files/{id}/content`（下载）行为改写

响应体不再来自本地上传缓存目录，改为：`{id}` 对应的 `files` 行若 `status='committed'`，
按 `content_id` 查 `zone_contents` 取 `device_id` + 有序 `zone_content_segments`，按
`device_id` 现场定位当前挂载点（3.3 节，不存挂载点），依次打开每个 `<mount>/seq/<zone>`
文件、`Seek` 到 `offset`、读 `length` 字节，按 `segment_order` 顺序拼成响应体流式写出。
成功响应的头部约定（`Content-Type`/`Content-Disposition`/`Content-Length`）不变。

新增两种失败情况（原有 `404 NOT_FOUND` 不变）：

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 409 | `CONTENT_NOT_READY` | `{id}` 对应的文件 `status` 仍是 `pending`——内容还没有真的写进 zone（原型 §2 已确认的前端提示文案就是这个响应触发的） |
| 503 | `CONTENT_UNAVAILABLE` | `status` 是 `committed`，但按 `zone_contents.device_id` 现场定位不到当前挂载点（设备被取消登记、卸载，或状态不是 `ok`）——内容本身没丢，只是这一刻访问不到，语义和 `CACHE_BUSY` 的"稍后重试"一致，不归进笼统的 `INTERNAL_ERROR` |

不重新校验 sha256：写入时（决策 4）已经边写边校验过一次，下载时只管把已确认写对的字节
读出来，不重复算一遍全文件哈希——这是本轮沿用"只在数据第一次落地时校验一次"的既有
风格（上传时的 `CHECKSUM_MISMATCH` 也是同一个精神），不是遗漏。

**接口确认结论（2026-08-30，用户确认）：** 用户回复「确认」，`status` 字段位置、下载
接口新增的两个失败码、不重复校验 sha256 均按本节设计确定，进入下一步（数据）。

## 5. 数据

新增四个迁移文件（下一个连续编号起，一张表/一次改表一个文件，遵循
[SCHEMA.md §2](../SCHEMA.md) 已确认的变更方式）。已对 `config.json` 配置的真实
MySQL（`zvtest_` 前缀隔离）跑过 `internal/migrate` 全部测试（含
`TestRunCreatesSchemaFromScratch`/`TestEmbeddedSourceIsWellFormed`），四个文件均能
从零正确建出，语法和既有迁移一致。

### 5.1 `internal/migrate/sql/0007_zone_contents.up.sql`

```sql
CREATE TABLE IF NOT EXISTS `zone_contents` (
  `id`          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '内容账本主键',
  `sha256`      CHAR(64)        NOT NULL COMMENT '内容哈希,小写十六进制',
  `size_bytes`  BIGINT UNSIGNED NOT NULL COMMENT '内容真实字节数',
  `device_id`   BIGINT UNSIGNED NOT NULL COMMENT '写在哪块已登记设备上,对应 devices.id,应用层维护,无外键约束',
  `status`      VARCHAR(16)     NOT NULL DEFAULT 'pending' COMMENT '写入状态:pending(写入前占位,可能是崩溃/失败残留) 或 committed(已确认写入成功)',
  `created_at`  DATETIME(3)     NOT NULL COMMENT '行创建(即开始写入)时间(UTC)',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_zone_contents_sha_size` (`sha256`, `size_bytes`),
  CONSTRAINT `chk_zone_contents_status` CHECK (`status` IN ('pending','committed'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='跨用户共享的内容账本:一份内容(按 sha256+size 去重)对应一行,写在哪些 zone/偏移见 zone_content_segments;pending 行是写入中途或崩溃/失败残留,启动时按 zone_content_segments 记录的 offset truncate 回滚后删除';
```

### 5.2 `internal/migrate/sql/0008_zone_content_segments.up.sql`

```sql
CREATE TABLE IF NOT EXISTS `zone_content_segments` (
  `id`             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '段主键',
  `content_id`     BIGINT UNSIGNED NOT NULL COMMENT '对应 zone_contents.id,应用层维护,无外键约束',
  `segment_order`  INT UNSIGNED    NOT NULL COMMENT '从 0 开始,重建字节流时的拼接顺序',
  `zone`           BIGINT UNSIGNED NOT NULL COMMENT '目标设备 seq/ 下的 zone 编号',
  `offset`         BIGINT UNSIGNED NOT NULL COMMENT '这个 zone 文件内的起始字节偏移;写入前是计划起始位置,也是失败/崩溃回滚 truncate 的目标值',
  `length`         BIGINT UNSIGNED NOT NULL COMMENT '这一段的字节长度',
  PRIMARY KEY (`id`),
  KEY `idx_zone_content_segments_content` (`content_id`, `segment_order`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='zone_contents 一行可能跨多个 zone 的分段记录,一份内容对应若干行,按 segment_order 拼接';
```

### 5.3 `internal/migrate/sql/0009_files.up.sql`

```sql
CREATE TABLE IF NOT EXISTS `files` (
  `id`           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '节点主键,跨重启稳定,即 internal/files.Node.ID',
  `owner_id`     BIGINT UNSIGNED NOT NULL COMMENT '所属用户,对应 users.id,应用层维护,无外键约束',
  `parent_id`    BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '所属目录的 files.id;0 是根目录哨兵值(id 从 1 自增,0 不会是真实节点),不用 NULL 是为了让唯一索引能拦住根目录下的重名',
  `name`         VARCHAR(255)    NOT NULL COMMENT '文件/文件夹名,同目录下唯一',
  `type`         VARCHAR(16)     NOT NULL COMMENT 'folder 或 file',
  `size_bytes`   BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '文件夹恒为 0;文件是上传时已知的真实字节数,pending 期间也有值',
  `status`       VARCHAR(16)     NULL COMMENT '仅 type=file 有意义:pending 或 committed;文件夹这一列是 NULL',
  `content_id`   BIGINT UNSIGNED NULL COMMENT '仅 type=file 且 status=committed 有值,对应 zone_contents.id,应用层维护,无外键约束',
  `created_at`   DATETIME(3)     NOT NULL COMMENT '创建时间(UTC)',
  `modified_at`  DATETIME(3)     NOT NULL COMMENT '最近一次改名或移动的时间(UTC)',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_files_owner_parent_name` (`owner_id`, `parent_id`, `name`),
  CONSTRAINT `chk_files_type` CHECK (`type` IN ('folder','file')),
  CONSTRAINT `chk_files_status` CHECK (`status` IS NULL OR `status` IN ('pending','committed'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='按用户隔离的文件/文件夹节点树,internal/files.Service 内存树的耐久影子,parent_id 自引用(0=根目录)';
```

### 5.4 `internal/migrate/sql/0010_upload_tasks_add_target_file_id.up.sql`

```sql
ALTER TABLE `upload_tasks`
  ADD COLUMN `target_file_id` BIGINT UNSIGNED NULL COMMENT '对应 files.id,应用层维护;NULL 表示这一行是本列新增前插入的历史行,启动 Reconcile 会清理掉,不会尝试处理' AFTER `path`;
```

### 5.5 典型查询

**启动重建内存树**（按 `owner_id` 分组，`internal/files.Service` 启动时对每个已知
`owner_id` 各跑一次，或一次性全表读入再按 `owner_id` 分片）：

```sql
SELECT id, owner_id, parent_id, name, type, size_bytes, status, content_id,
       created_at, modified_at
FROM files
ORDER BY owner_id ASC, id ASC
```

**消费一行 `upload_tasks` 时查去重**：

```sql
SELECT id, device_id FROM zone_contents
WHERE sha256 = ? AND size_bytes = ? AND status = 'committed'
```

**下载时取段列表**：

```sql
SELECT device_id FROM zone_contents WHERE id = ?
SELECT zone, `offset`, length FROM zone_content_segments
WHERE content_id = ? ORDER BY segment_order ASC
```

**启动 Reconcile 找遗留意图**：

```sql
SELECT id, device_id FROM zone_contents WHERE status = 'pending'
SELECT zone, `offset`, length FROM zone_content_segments
WHERE content_id = ? ORDER BY segment_order ASC
```

### 5.6 `docs/SCHEMA.md` 影响预告

验收通过后回写时，`SCHEMA.md §3` 新增 `files`/`zone_contents`/`zone_content_segments`
三张表的完整条目，`upload_tasks` 条目补一段说明 `target_file_id` 列（含"允许 `NULL`
是为了兼容本列新增前的历史行"这条说明，3.4 节已有文字可以直接搬）；不改变已有表结构
之外的任何字段。

**数据确认结论（2026-08-30，用户确认）：** 用户回复「确认」，四张表/一次改表的 DDL、
典型查询均按本节设计确定；`env GOCACHE=/tmp/zonevault-go-build-cache go test ./...`
全量通过（含 `internal/migrate` 对真实 MySQL zvtest_ 前缀表的全量测试），无回归。
五个设计步骤（可行性/原型/字段与状态/接口/数据）全部确认完毕，进入实现与验收。

## 6. 实现与自验证记录

**实现范围。** 按第 3-5 节原样实现，未偏离：

- `internal/migrate/sql/`：`0007_zone_contents.up.sql`/`0008_zone_content_segments.up.sql`/
  `0009_files.up.sql`/`0010_upload_tasks_add_target_file_id.up.sql` 四个新文件。
- `internal/files`：从纯内存树改写为节点表 + 内存镜像（§3.1/§3.2）。`Service` 新增
  `DB`/`FilesTable` 字段；`CreateFolder`/`CreateFile`/`Move`/`Delete` 写穿透到 `files`
  表；`CreateFile` 签名去掉 `cacheSHA256` 参数，新建行固定 `status=pending`；新增
  `LoadAll`（启动时重建内存树，含文件夹）、`MarkCommitted`、`Discard`；删掉不再需要的
  `CacheRef`。`Node` 新增 `Status`/`ContentID` 字段。
- 新包 `internal/zonewrite`：`alloc.go` 实现顺序 zone 分配（`AllocateSegments`，移植
  参考项目算法，不排除 zone 0）、字节写入（`writeSegments`，`O_APPEND` + 对齐补零 +
  sha256 累积）、崩溃/失败回滚（`truncateSegments`）；`zonewrite.go` 实现
  `Service`（`ConsumeOne`/`Run`/`Reconcile`/`ResolveContent`/`WriteContent`），全局锁
  串行化真实写入（决策 7），单一可写设备现场判定（§3.7），失败静默丢弃复用崩溃回滚
  逻辑（§3.3）。
- `internal/uploadcache`：`Task` 新增 `TargetFileID`；新增 `OpenCached`/
  `RemoveFileIfExists`/`Release` 三个方法供 `zonewrite` 消费完成后清理缓存和配额
  （§3.5 的"谁先删就由谁释放"去重逻辑）。
- `internal/httpapi`：`fileNodeResponse` 新增 `status` 字段（仅文件条目，§4.1）；
  `handleUploadFile`/`handleUploadCommit` 调整为先 `CreateFile` 拿 `id` 再
  `InsertTask` 带 `TargetFileID`；`handleDownloadFile` 改为
  `Files.Get` 判 `status` → `ZoneWrite.ResolveContent` 定位 → 写头（含真实
  `Content-Length`）→ `zonewrite.WriteContent` 流式写出，新增
  `409 CONTENT_NOT_READY`/`503 CONTENT_UNAVAILABLE`（§4.2）；`Server`/`NewMux` 新增
  `ZoneWrite` 依赖。
- `cmd/zonevaultd/main.go`：`files.Service` 传入 `DB`；新增
  `zonewrite.Service`，启动顺序 `uploadCache.Reconcile` → `zoneWrite.Reconcile` →
  `filesService.LoadAll` → `go zoneWrite.Run(...)` 后台 goroutine（1 秒空闲间隔）→
  `NewMux`。
- 前端 `web-ui/src/api.ts`：`FileNode` 新增 `status?: "pending" | "committed"`。
  `web-ui/src/HomeShell.tsx`：新增 `handleDownload` 本地判断 `status`（pending 时走
  `pageAlert` 的 `warning` 提示，不发请求），列表/网格视图给 pending 文件加
  "处理中"标签（复用既有 `.tag-warning`，新增 `.pulse-dot` 脉动动画）。

**实现中发现并修正的一处设计遗漏（未改变已确认的设计，只是补全细节）：**
`Move`/`MarkCommitted` 最初按 `RowsAffected() == 0` 判断"目标行不存在"，但
MySQL 默认按"值有没有真的变化"而不是"匹配到几行"计数受影响行数——一次不改变任何
字段的无操作改名（同名重复提交）会让 `RowsAffected` 报 0，被误判成"找不到"。两处
都已经在同一把锁内用 `s.nodes[id]`/`findOwned` 确认过行存在，改成不再依赖
`RowsAffected` 做存在性判断，只用它捕获真正的 DB 错误。已补
`TestMoveAllowsNoOpRename`（复用切片 08 就有的用例，之前用内存实现从未触发过这个
问题）覆盖。

**测试覆盖。**

- `internal/files`：29 个测试（含改写的既有用例 + 新增的节点表专属场景：根目录
  哨兵值唯一性、`LoadAll` 跨 `Service` 实例重建整棵树含空文件夹、`MarkCommitted`/
  `Discard`、移动文件夹不改写子孙行）。
- `internal/zonewrite`：18 个测试——`alloc_test.go` 7 个纯函数测试（单 zone/跨
  zone/跳过写满的 zone/共享剩余空间/空间不足/零字节文件/写入+truncate 回滚的完整
  往返，含物理对齐补零和逻辑长度精确读回的校验），`service_test.go` 11 个
  DB+合成设备测试（新内容写入并标记 committed、跨用户去重只写一次、0 个/多个
  可写设备时跳过且不丢任务、崩溃回滚真实 truncate 一个"写到一半"的合成 zone
  文件、清理 `target_file_id` 为空的历史行、清理指向已删除 `files` 行的孤儿任务、
  设备取消登记后下载返回"内容不可用"）。
- `internal/uploadcache`：新增/改写用例覆盖 `TargetFileID` 落库、
  `RemoveFileIfExists` 的"真删除才返回 true"语义。
- `internal/httpapi`：新增 5 个文件相关测试（pending 下载返回
  `409 CONTENT_NOT_READY`、committed 下载读真实 zone 字节且 `Content-Length`
  正确、跨用户去重只留一行 `zone_contents` 且双方都能各自下载到正确内容），
  改写既有用例适配"上传即 `pending`、需要 `drainQueue` 才会变成 `committed`"
  的新时序。

**验证命令与结果（均通过）：**

```
env GOCACHE=/tmp/zonevault-go-build-cache go vet ./...                     # 通过
env GOCACHE=/tmp/zonevault-go-build-cache go test ./...                    # 全部 10 个包 ok
npm --prefix web-ui run build                                              # tsc + vite 通过
npm --prefix web-ui run lint                                               # oxlint 零告警
go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd              # 成功
```

`go test ./...` 里 `internal/files`/`internal/zonewrite`/`internal/httpapi` 等包
按 AGENTS.md §6 连接 `config.json` 配置的真实 MySQL，仅操作
`zvtest_<pid>_<n>_` 前缀的 fixture 表，用完即删。

**实现中修的一个和本项目既有 fixture 手法相关的 bug（不是这个切片引入的新问题，
是这个切片第一次触发它）：** MySQL 的 CHECK 约束名是整个 database 级别唯一的，不是
表级别的——`internal/httpapi/auth_handlers_test.go` 早就为 `chk_users_state` 这一个
约束名做了"按前缀重命名"处理，但本轮新增的 `files`/`zone_contents` 迁移各自新增了
`chk_files_type`/`chk_files_status`/`chk_zone_contents_status` 三个约束，我在
`internal/files`/`internal/httpapi`/`internal/zonewrite` 三处新写的 fixture 助手
最初都没有照做,只在后面的真实端到端走查（见下）里因为撞到真实 `users` 表的
`chk_users_state` 而暴露出来。已在四处（三个包的测试 fixture + 下面提到的临时
验证程序）统一改成用正则 `CONSTRAINT `(chk_[a-zA-Z0-9_]+)`` 批量按前缀重命名，
不再需要每处手动列具体约束名；自动化测试本身因为严格串行执行、每个用例结束就
清理，没有暴露过这个问题。

**真实端到端浏览器验证（不是纯截图或合成数据、也不是真实设备）。** 沿用切片 08/09
验收时的技术：临时程序 `cmd/uiverify10`（已删除，未提交）用 `zvtest_uiverify10_`
前缀表起一个真实绑定 `internal/httpapi` + `internal/webui`（含真实前端构建产物）的
服务，种一个测试管理员账号，登记一台**合成**（不是真实硬件）HM-SMR 设备——
`internal/storage.Scanner` 注入指向 `t.TempDir()` 风格的合成 sysfs/mounts 树,
`zonewrite.Service` 用真实的 `Run` 后台 goroutine（3 秒空闲间隔，故意拉长方便截到
中间态）。用无头 Chrome（系统 `google-chrome` 二进制 + Playwright 驱动，通过
`NODE_PATH` 指到系统已有的 Playwright 安装，没有新增本项目的依赖）驱动真实交互，
7 张截图逐屏核对：

1. 登录 → 首页空态。
2. 上传一个真实文件（`uiverify10-testfile.txt`）。
3. 立刻刷新列表：文件行带琥珀色"处理中"标签（原型已确认的样式，真实还原）。
4. 点击"下载"：页面顶部出现 warning 提示"…的内容还在写入存储中，请稍后重试。"
   （`409 CONTENT_NOT_READY` 触发，前端没有发请求就本地拦下,匹配决策：靠已知的
   `status` 字段本地判断，不是发请求后解析错误——下载是 `<a>` 导航,没有机会读
   JSON 错误体）。
5. 等待 4 秒（超过 worker 的 3 秒空闲间隔）后刷新：处理中标签消失。
6. 点击"下载"，真实触发浏览器保存：下载文件与原始文件逐字节比对完全一致
   （`diff` 确认）。

验证完成后用 `cmd/uiverify10cleanup`（同样临时、已删除）删除了
`zvtest_uiverify10_` 前缀的全部七张表，并确认真实 `users`（4 行）/`sessions`
（4 行）/`devices`（1 行，是切片 06/07 登记的那块真实盘）/`schema_migrations`
（7 行，`0000`–`0006`——本轮新增的 `0007`–`0010` 尚未在真实库执行，属于用户自己
运行 `zonevaultd` 时才会应用的正式变更）未受影响，且确认没有任何 `zvtest_` 前缀
表残留。

**真实环境边界（AGENTS.md §6，精确说明）。**

- 全程没有写过、格式化过、挂载过、卸载过任何真实块设备；上面的端到端验证用的是
  合成 sysfs/mounts 树，`zonewrite` 真实写入的 zone 文件是临时目录里的普通文件,
  不是任何真实 HM-SMR 硬件。
- 写过的东西全部限定在 `zvtest_<pid>_<n>_`/`zvtest_uiverify10_` 前缀的 MySQL
  表（均已删除）,以及 `build/zonevaultd`（已加入 `.gitignore`）和已清理的临时
  `cmd/` 目录。
- 没有对 `config.json` 指向的正式数据库执行过 `0007`–`0010` 任何一个迁移。
- **本轮没有在真实 `/dev/sda` 上做过任何写入验证**——这是决策 1 里"只有在黑盒
  验收阶段才会真正写 /dev/sda"的既定安排，真实设备的读写验证留给你的黑盒验收
  步骤，需要之前先明确一次确切的操作范围（AGENTS.md §6）。

**未覆盖，留给你黑盒验收：**

- 真实 `/dev/sda` 上的实际写入/读回（上面的合成设备验证覆盖的是同一套代码逻辑，
  但没有覆盖真实 zonefs 设备的行为，比如真实的块对齐、真实的 `max_open_zones`
  限制、真实的写入延迟）。
- 用你自己的账号、在正常使用场景下（不是这次验证专门创建的临时账号）走一遍
  完整流程：上传 → 观察"处理中" → 等待变成正常态 → 下载核对内容 → 尝试跨用户
  上传相同内容确认秒级完成（不需要真的等真实 zone 写入）。
- 服务器重启后浏览树（含空文件夹）是否正确从 `files` 表恢复——这一点自动化测试
  已经用 `TestLoadAllRebuildsTreeAcrossServiceInstances` 覆盖了逻辑正确性，但没有
  用你真实运行的 `zonevaultd` 实际重启验证过。

## 7. 真机黑盒验收（2026-08-30，用户执行）

**第一次真机验收：写入失败。** 用户自己运行 `zonevaultd` 连正式库和真实 `/dev/sda`
上传文件，前端显示"处理中"，刷新后文件整个消失；后端日志：

```
zonewrite: 任务 5 写入失败,静默丢弃: zonewrite: write zone 0: write /mnt/smr/sda/seq/0: input/output error
```

文件消失本身是决策 8（静默丢弃、不重试）的既定行为——`finishTask` 失败路径调用
`Files.Discard` 直接删掉 pending 节点，不是新 bug。真正的问题是 zone 0 写入本身失败。

**根因排查（全程只读，未经用户批准不碰真实设备）。** 依次排除：

1. `blkzone report`：目标 zone 干净、空、`wptr=0`，块层层面完全健康。
2. `max_open_zones=128`，全盘当前 0 个 zone 处于 open 状态，不是开 zone 数超限。
3. `smartctl`：SMART 总体 PASSED，`Reallocated_Sector_Ct`/`Pending_Sector`/
   `UDMA_CRC_Error_Count` 等全部为 0，错误日志 "No Errors Logged"——不是介质故障。
4. `journalctl -k` 全天范围搜索 `sda`/`zonefs`/`i/o error` 零命中，两次报错时间点
   前后内核环形缓冲区完全没有对应的块层错误行——真实介质故障几乎总会留下
   `blk_update_request: I/O error...`，这次完全没有。
5. 用户批准后，写了一个最小复现程序（裸 `os.OpenFile` + `write`，不经过本项目任何
   代码）直接对确认为空的 zone 写入，同样立即失败、同样零内核日志——排除是本项目
   写入模式（`O_APPEND` 追加、内容+补零分两次 `write()`）的问题，单次合并写同样失败。
6. 用户执行 `umount`+`mount` 重新挂载两次，问题原样复现——排除是"某个 zone 被
   zonefs 打了永久错误锁,需要重新挂载清除"的假设。
7. 对另一个从未碰过的空 zone（`seq/100`）做同样的最小写入，同样立即失败——排除
   "zone 0 专属"，确认是整个设备写不进去。
8. 检查 SELinux（`getenforce` = Enforcing，zone 文件上下文是 `unlabeled_t`）：
   `audit.log` 里两次报错时间点前后没有任何 AVC 拒绝记录，排除 SELinux。
9. 检查内核 Lockdown（`cat /sys/kernel/security/lockdown` = `integrity`，Secure
   Boot 导致）：确认 debugfs 被整体锁死，`dynamic_debug`/`blktrace` 这两条路线因此
   走不通，但这本身不是根因，只是让这两个诊断工具失效。
10. `hdparm -I` 的 Security 段：`not enabled`/`not locked`/`not frozen`——排除 ATA
    安全锁/休眠加密。

**根因确认：用 `strace` 包一层分别测试缓冲写和 `O_DIRECT` 写。** 缓冲写（`dd`
`oflag=append`）对一个确认为空的 zone 立即返回 `input/output error`；同样大小的
`O_DIRECT` 写（`oflag=append,direct`）一次成功。结论：**这台机器的内核
（`7.1.9-200.fc44.x86_64`）+ zonefs + 这块 4Kn HM-SMR 盘（HSH721414ALN6M0）的组合下，
顺序 zone 文件的缓冲写会在文件系统层被直接拒绝、返回 EIO 且完全不下发到块层（因此
内核日志空白），必须用 `O_DIRECT`。** 这解释了为什么合成设备的 E2E 验证（普通目录/
文件，缓冲写天然没问题）全过但真实设备不行——合成设备掩盖了这个真实 zonefs 特有的
约束，不是这个切片代码逻辑本身的 bug。

**修复。** `internal/zonewrite/alloc.go` `writeOneSegment` 改用
`os.O_WRONLY|os.O_APPEND|syscall.O_DIRECT`（标准库自带 `syscall.O_DIRECT`，无新增
依赖）；`O_DIRECT` 要求内存地址/长度/文件偏移都按对齐边界对齐，因此不能再像缓冲写那样
分两次 `write()`（内容 + 补零），改为用新增的 `newAlignedBuffer`（`unsafe.Pointer`
地址计算切出对齐缓冲区，Go 生态给 `O_DIRECT` 分配缓冲区的标准手法）拼好整段对齐数据后
一次性写完；sha256 校验逻辑不变，只是消费方式从 `io.CopyN` 换成 `io.ReadFull`。

**连带的测试基础设施调整：** 现有测试用 `t.TempDir()` 模拟 zone 挂载目录，但这台机器
（以及很多常见 Linux 环境）的 `/tmp` 是 tmpfs，tmpfs 不支持 `O_DIRECT`。新增
`diskTempDir` 辅助函数（`internal/zonewrite/zonewrite_test.go`，
`internal/httpapi/file_handlers_test.go` 各一份），在当前包目录（仓库所在的真实磁盘）
下建临时目录替代，改了四处调用点（`alloc_test.go`/`zonewrite_test.go` 的
`newRegisterableDevice`/`service_test.go` 的 `addSecondOkDevice`/`file_handlers_test.go`
的 `newRegisterableDevice`）。`.gitignore` 新增 `zvtest-mount-*/` 兜底。

**验证（修复后重新跑过，均通过）：**

```
env GOCACHE=/tmp/zonevault-go-build-cache go build ./...                        # 通过
env GOCACHE=/tmp/zonevault-go-build-cache go test ./internal/zonewrite/... -v   # 15 个测试全过
env GOCACHE=/tmp/zonevault-go-build-cache go test ./internal/httpapi/... -run "File|Download|Queue|Upload" -v  # 16 个测试全过
env GOCACHE=/tmp/zonevault-go-build-cache go test ./...                         # 全部 11 个包 ok
go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd                   # 成功
```

**第二次真机验收：通过。** 用户重新用同样的方式（真实 `/dev/sda` + 正式数据库）跑完
上传 → pending → committed → 下载校验的完整黑盒流程，反馈"验收通过"。这是本切片的
最终验收结论：真实设备写入路径（含 `O_DIRECT` 修复）确认可用。
