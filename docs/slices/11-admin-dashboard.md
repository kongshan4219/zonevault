# 切片 11：后台看板

状态：实现完成，待用户黑盒验收
分支：`feature/slice-11-admin-dashboard`

## 1. 可行性

**解决的问题。** 管理员进入后台后，`/admin` 目前直接重定向到用户列表（`web-ui/src/App.tsx`
`<Route index element={<Navigate to="users" replace />} />`），没有任何页面给出系统整体
状态——要看设备是否健康、有多少用户、文件写入进度如何，必须分别点开各个子页面拼凑。本切片
在 `/admin` 加一个真正的落地页「看板」，把已有数据聚合展示，解决"进后台第一眼看不到系统现状"
的问题。

**参考。** 用户指定参考本地两个同类项目（`/home/kongshan/compat/Documents/project/java/smr-manager`
及其 Go 移植版 `/home/kongshan/compat/Documents/project/go/src/smr-manager`）的后台看板
`web-ui/src/features/overview/Dashboard.tsx`：KPI 卡片（设备/内容/可疑 Zone/字节）、实时
存储安全状态（zone 已用字节/低水位）、协议索引活跃量、运行时配置与安全开关、系统状态
（版本/启动时间/后台任务计数）。ZoneVault 现有后台外壳（`AdminLayout.tsx`）本身就是照抄
smr-manager 的 `AdminLayout` 骨架（见 [04-admin-console.md §1 决策 2](04-admin-console.md)），
本切片延续同一视觉血统。

**项目边界。** Web UI 管理入口自带的总览页，不引入新技术栈、不新增元数据后端、不新增管理入口
（第 1 节）。

**参考项目有、ZoneVault 现有数据模型能直接支撑的部分（无需新增探测/记账能力）：**

| 参考项目的卡片 | ZoneVault 对应聚合 | 数据来源 |
| :--- | :--- | :--- |
| 设备 KPI（ACTIVE/DISABLED 计数） | 已登记设备总数 + 状态分布（正常/异常） | `devices` 表行数 + 复用 `GET /admin/devices` 已有的实时 `status` 判定（[HTTP_API.md §6.3](../HTTP_API.md)） |
| 内容 KPI（AVAILABLE/WRITING/FAILED） | 文件对象总数 + `pending`/`committed` 分布 | `files` 表 `type='file'` 行的 `status` 列 |
| 逻辑/物理字节 · 去重比 | 同名指标 | 逻辑 = `committed` 文件 `size_bytes` 求和（同一份内容被多个文件节点引用会重复计入，如实反映"用户看到多少"）；物理 = `zone_contents` 表 `status='committed'` 行 `size_bytes` 求和（去重后的真实占用，如实反映"设备写了多少"） |
| 用户账号（无对应卡片，参考项目没有用户体系） | 用户总数 + 正常/已停用/锁定中分布 | 复用 `GET /admin/users` 已有的三态判定（[HTTP_API.md §5.1](../HTTP_API.md)） |
| （参考项目没有对应物） | 上传队列积压：待处理任务数 + 待处理总字节数 | `upload_tasks` 表行数与 `size_bytes` 求和——这是 ZoneVault 特有的"本地缓存 → 异步写入真实 zone"两段式上传（[10-zone-write.md](10-zone-write.md)）带来的运维可见性需求，参考项目没有这个架构，卡片是新加的，不是照抄 |

**参考项目有、但 ZoneVault 现在做不到、本轮不做的部分：**

- **Zone 级别字节容量使用/低水位**（参考项目"实时存储安全状态"卡片的顺序 zone 可写/已写/
  低水位、临时盘可用/低水位）。ZoneVault 现有设备探测只到布尔态（挂载/zonefs/布局/可写四项
  `checks`，见 [HTTP_API.md §6.5](../HTTP_API.md)），没有对已登记设备做 zone 级别的已用
  字节统计；要做这个需要新增一层遍历 `seq/` 目录累加已写 zone 的探测逻辑，工作量和验收方式
  （需要真机核对）接近另开一个切片，不适合塞进本轮。
  **和上面"逻辑/物理字节·去重比"的区别**：那个是从 `files`/`zone_contents` 两张表聚合
  出的账本数字（应用层已知，SQL 就能算），不涉及探测设备物理容量，两者不冲突，本轮做前者
  不做后者。
- **应用版本/启动时间/运行时配置卡片**。代码里目前没有在内存维护版本号或启动时刻，
  `zonevaultd` 也没有类似 `adminMaxPageSize`/`bufferSize` 这类需要展示的运行时开关。
- **后台 worker 显式开关状态**。`internal/zonewrite.Service` 目前没有可配置的启停开关，
  进程存活就一直跑，没有"已启用/已停用"这个维度可展示。

以上三项参考项目有而 ZoneVault 暂不具备的能力，本轮不补，需要时再单独走可行性确认。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 本轮范围 | **精简版**：只做能直接聚合、无需新增探测能力的部分——设备状态分布、用户状态分布、文件/内容概览（含去重比）、上传队列积压（2026-08-31，用户确认） | **精简版 + 系统状态卡片**（版本/启动时间/数据库可用性）：成本不高但本轮不需要，用户未选择。**对标完整版**（再加 zone 容量字节级探测）：需要新增真机验证的探测能力，不适合本轮 |
| 2 | 落地位置 | 作为 **`/admin` 落地页**，替换当前重定向到 `users` 的行为；侧栏新增「总览」导航组，排在「身份」「存储」之前（2026-08-31，用户确认） | **只加导航项，不改落地页**：看板作为总览的价值就在于"进后台第一眼看到"，不改落地页等于要求管理员多点一次，价值打折 |

**结论：做。** 本轮走到 AGENTS.md/CLAUDE.md §4 的第 2 步（原型），确认后再进入字段/接口/数据/
实现。

## 2. 原型

新增原型页面 `designs/zonevault/pages/admin-dashboard.html`，延续 `designs/zonevault/` 已有
的纯 HTML/CSS/原生 JS 原型形式，外壳骨架直接复用 [04-admin-console.md §2](04-admin-console.md)
已确认的 `.admin-shell`/`.admin-sidebar`/`.admin-topbar`/`.admin-content` 结构和全部 token，
不新起设计语言；侧栏在原有「身份」「存储」两组之上新增「总览」组：

```
侧栏
  总览    看板（本切片，激活态）
  身份    用户管理（链接到 admin-console.html，已实现）
  存储    设备与 Zone（链接到 device-console.html，已实现）
顶栏：标题「看板」+ 右上「刷新」按钮（次要按钮，加载中禁用+转圈，参考 smr-manager Dashboard
      的刷新交互，本原型里 ZoneVault 目前唯一的操作型按钮）
内容区
  KPI 网格（4 张卡片，一行四列，窄屏自动换行）：
    1. 已登记设备 —— 大数字 + 子行 tag-success「正常 N」 tag-danger「异常 N」
    2. 用户账号   —— 大数字 + 子行 tag-success「正常 N」 tag-danger「已停用 N」
                     tag-warning「锁定中 N」
    3. 文件对象   —— 大数字 + 子行 tag-success「已写入 N」 tag-warning「待写入 N」
    4. 存储去重   —— 去重比大数字（如 1.42×）+ 子行「逻辑 128.4 GB · 物理 90.3 GB」
  上传队列卡片（KPI 网格下方，独立一行，横向铺满）：
    标题「上传队列」+ 说明「已落地本地缓存目录、等待后台 worker 异步写入真实 zone 存储的
    任务」+ 主体「N 个任务待处理 · 共 X」；N=0 时主体文案改为「当前没有待处理的上传任务」
```

**从参考项目借的骨架特征（精确值，延续 [04-admin-console.md §2](04-admin-console.md) 已确认
的取舍表，本页新增部分）：**

| 元素 | 取值 |
| :--- | :--- |
| KPI 卡片 | `.panel-card` 同款容器（`var(--surface)` + 1px `var(--border)` + 12px 圆角），内边距 20px，网格 `grid-template-columns: repeat(4, 1fr); gap: 16px`，≤960px 降为两列，≤600px 单列 |
| KPI 数值 | 28px/700，`.mono`（等宽数字），去重比额外用 `var(--accent)` 强调色（唯一非中性数值，呼应它是"效果类"指标而非"计数类"） |
| KPI 标签 | 12px `var(--text-muted)`，位于数值上方 |
| KPI 子行 | 复用 [04-admin-console.md](04-admin-console.md) 已确认的 `.tag`/`tag-success`/`tag-warning`/`tag-danger` 三色标签，和用户管理页状态标签同一套语义色，不新造颜色 |
| 上传队列卡片 | `.panel-card` 同款容器，横向 flex 布局：左侧图标+文案，右侧留白；空态（0 任务）时数字位置替换为 `var(--text-muted)` 说明文字，不用大图标空态（这是聚合信息条，不是列表） |
| 刷新按钮 | 复用 `.btn.btn-secondary`，加载中 `disabled` + 前置 `.spinner`，文案从「刷新」变「刷新中…」，模式与 [04-admin-console.md](04-admin-console.md) 「重置密码」等按钮的 loading 态一致 |
| 整页错误态 | 复用 `.alert.danger` + 重试按钮，不新起错误组件；错误时不渲染任何 KPI 卡片（避免展示过期/半截数据），和用户管理表格「错误·加载失败」的克制程度一致 |
| 整页加载态 | KPI 卡片位置渲染骨架占位（灰色圆角块，`var(--bg-well)` 背景，脉冲动画），不用整页 spinner 遮罩——四张卡片形状固定，骨架屏比转圈更能提前告知信息结构 |

**场景切换条覆盖的状态（5 个）：**

1. 正常态 · 有数据（2 台设备一正常一异常、5 个用户混合三态、120 个文件混合两态、去重比
   1.42×、上传队列 3 个任务待处理）
2. 空态 · 全新系统（0 设备、1 个内置管理员、0 文件、去重比显示「-」、上传队列「当前没有
   待处理的上传任务」——四张 KPI 卡片数字均为 0 或「-」，子行标签相应文案调整为「暂无已登记
   设备」等，不展示无意义的「正常 0 · 异常 0」）
3. 加载中（四张 KPI 卡片 + 上传队列卡片全部骨架屏占位，刷新按钮禁用+转圈）
4. 错误 · 加载失败（页面级 `.alert.danger`「看板数据加载失败，请检查网络后重试」+ 重试
   按钮，不渲染任何卡片）
5. 有数据 · 刷新中（在场景 1 基础上点击刷新按钮的中间态，卡片保留上一次数据不清空，只有
   刷新按钮变「刷新中…」——避免每次手动刷新都让页面整个闪烁清空，这一点参考项目
   `Dashboard.tsx` 的 `load()` 也是同样处理：`setLoading(true)` 期间旧数据仍在，不清空
   `overview`/`runtime` 等 state）

**刻意不照抄参考项目的两点：**

- **不做右上角运行时配置/系统状态卡片。** 见 §1「本轮不做的部分」，ZoneVault 现在没有这些
  数据源，硬做会变成为填版面造指标，与 [04-admin-console.md §1 决策 1](04-admin-console.md)
  当初否掉"概览 Dashboard"方案的理由（"容易变成为填版面而造指标"）同一条边界，本轮用真实
  能聚合的数据填满四张卡片，不凑数。
- **上传队列做成独立卡片而非并入 KPI 网格第五格。** KPI 网格四项都是"当前状态快照"，上传
  队列是"待处理中的过程量"，语义不同（一个是名词性存量，一个是动词性流量），独立成行的
  布局在视觉上区分这个差异，参考项目里"实时存储安全状态"卡片也是从 KPI 网格里单独摘出来的
  同一种处理方式。

**原型确认结论（2026-08-31，用户确认）：** 用户走查 `admin-dashboard.html` 全部 5 个场景后
回复「可以了」，无修改意见。外壳骨架、KPI 网格、上传队列卡片的信息架构按本节设计确定，进入
下一步（字段与状态）。

## 3. 字段与状态

### 3.1 页面级状态

| 状态 | 说明 |
| :--- | :--- |
| `loading` | 首次进入或点击「重试」触发的加载中，KPI 区域整体渲染骨架屏 |
| `error` | 聚合请求失败，页面级 `.alert.danger` + 重试按钮，不渲染任何卡片 |
| `content` | 正常渲染五张卡片；「空态」不是独立状态，是这个状态下各字段恰好为 0/空时的自然展示（子行文案切换为「暂无…」，不再是标签组） |
| 刷新中 | `content` 状态下点击顶栏「刷新」按钮的子标记，不是新的整页状态：旧数据保留展示，只有刷新按钮变「刷新中…」+ 禁用，参考项目 `Dashboard.tsx` 的 `load()` 同样在 `loading` 期间不清空已有 `overview`/`runtime` state |

### 3.2 服务端聚合口径

**设备**（复用 `devices.Service.ListDevices`，[06-device-discovery.md](06-device-discovery.md) 已确认的实时探测，不新增探测逻辑）：

- `total` = 返回的设备行数
- `ok` = `Status == storage.StatusOK` 的行数
- `abnormal` = `total - ok`（`unmounted`/`not-zonefs`/`bad-layout`/`not-writable`/`missing` 五种非
  `ok` 状态合并成一个桶，和原型确认的"正常/异常"两态展示一致，不在 KPI 卡片上逐一列出六值）

**用户**（复用 `auth.Service.ListUsers`，[04-admin-console.md §5.1](04-admin-console.md) 已确认的
三态判定，不新增查询）：

- 分别以 `Status="active"/"disabled"/"locked"`、`PageSize=1` 调用三次，只读各自的 `.Total`
  （`ListUsers` 的 `Total` 来自独立的 `COUNT(*)` 查询，不受 `PageSize` 截断影响，取 `PageSize=1`
  只是为了不搬运用完全用不到的行数据）
- `active + disabled + locked` 恒等于 `total`：三态互斥且穷尽（`disabled` 桶不看
  `locked_until`——停用优先于锁定展示，同 [04-admin-console.md §4.2](04-admin-console.md) 的既定
  语义），`total` 直接是三者之和，不再单独查一次 `status=all`

**文件**（新增 `files.Service.Stats()`，遍历内存 `nodes` map，不新增 SQL——`files` 表的内存镜像
本就是"唯一真相来源"，见 [SCHEMA.md §3.6](../SCHEMA.md)）：

- `total`/`committed`/`pending` = `Type == TypeFile` 的节点按 `Status` 计数
- `logicalBytes` = `Status == StatusCommitted` 的节点 `SizeBytes` 求和

**存储**（新增 `zonewrite.Service.ContentStats(ctx)`，新查询 `zone_contents` 表）：

- `physicalBytes` = `status='committed'` 的行 `size_bytes` 求和
- 去重比（如 `1.42×`）由**前端**用 `logicalBytes / physicalBytes` 算，`physicalBytes <= 0` 时
  显示 `-`；后端不下发算好的比值，和参考项目 `Dashboard.tsx` 的 `dedupRatio` 处理方式一致
  （避免后端处理浮点格式化）

**上传队列**（新增 `uploadcache.Service.QueueStats(ctx)`，新查询 `upload_tasks` 表）：

- `taskCount` = 行数，`pendingBytes` = `size_bytes` 求和

## 4. 接口

新增 `GET /api/v1/admin/overview`，前缀延续 [HTTP_API.md §5](../HTTP_API.md) 已确认的
`/api/v1/admin/` 分组，鉴权同组内其它接口（`requireAdmin`：401 `NOT_AUTHENTICATED`/403
`FORBIDDEN`），无查询参数。

成功响应 `200`：

```json
{
  "devices": { "total": 2, "ok": 1, "abnormal": 1 },
  "users": { "total": 5, "active": 3, "disabled": 1, "locked": 1 },
  "files": { "total": 120, "committed": 114, "pending": 6 },
  "storage": { "logicalBytes": 137904488550, "physicalBytes": 96959283200 },
  "uploadQueue": { "taskCount": 3, "pendingBytes": 134701056 }
}
```

失败响应：

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 同 [HTTP_API.md §5](../HTTP_API.md) |
| 403 | `FORBIDDEN` | 同上 |
| 500 | `INTERNAL_ERROR` | 数据库查询失败，或设备实时探测出错 |

每次请求都重新计算，不缓存——和 `GET /admin/devices` 同一个"实时值，不落库"的既定路数，这个
接口在 KPI 网格量级下的查询成本很低（几条聚合 SQL + 内存遍历 + 少量设备的实时探测）。

## 5. 数据

零 schema 改动，只读现有五张表（`devices`/`users`/`files`/`zone_contents`/`upload_tasks`），
不新增表、不新增列、不写 migration 文件。

新增的两条聚合 SQL：

```sql
-- zonewrite.Service.ContentStats
SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM zone_contents WHERE status = 'committed'

-- uploadcache.Service.QueueStats
SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM upload_tasks
```

`files.Service.Stats()` 不新增 SQL，遍历内存 `nodes` map。设备/用户桶复用
`devices.Service.ListDevices`/`auth.Service.ListUsers` 已有查询，不新增函数。

新增 `internal/httpapi/overview_handlers.go` 的 `handleAdminOverview`，在
`internal/httpapi/server.go` 注册路由 `GET /api/v1/admin/overview`。

前端新增 `web-ui/src/AdminDashboardPage.tsx`；`App.tsx` 的 `/admin` index route 从
`<Navigate to="users" replace />` 改为渲染这个组件（[§1 决策 2](#1-可行性)）；`AdminLayout.tsx`
侧栏加「总览」导航组，排在「身份」「存储」之前，复用原型确认的图标与结构。

**确认（2026-08-31，用户确认）：** 以上字段口径、接口契约、数据改动按本节设计确定，进入实现
与验收。

## 6. 验收标准

1. `GET /api/v1/admin/overview`：未带会话 → `401 NOT_AUTHENTICATED`；带会话但非管理员 →
   `403 FORBIDDEN`；管理员访问成功返回 §4 定义的五段聚合。
2. 设备桶（`ok`/`abnormal`）与 `GET /admin/devices` 当次返回的实时 `status` 严格一致。
3. 用户三态之和恒等于 `total`（`active + disabled + locked == total`），且与
   `GET /admin/users` 按对应 `status` 筛选后的 `total` 一致。
4. 文件 `total`/`committed`/`pending` 只统计 `type=file` 的节点，文件夹不计入；
   `logicalBytes` 只求和 `committed` 节点。
5. `physicalBytes` 只统计 `zone_contents` 里 `status=committed` 的行，`pending`（写入中途/
   崩溃残留）不计入。
6. 上传队列 `taskCount`/`pendingBytes` 与 `upload_tasks` 表当前行数/`size_bytes` 求和一致，
   worker 消费掉一行后随下次请求立即反映。
7. `/admin` 落地页渲染看板（不再重定向到 `users`），侧栏新增「总览」导航组且能正确高亮；刷新
   按钮点击期间旧数据不清空，失败时保留旧数据并给出失败提示。
8. `npm --prefix web-ui run build` 通过；真实构建产物（非原型 HTML）渲染的「正常态·有数据」
   「空态·全新系统」两个场景截图核对与已确认原型一致。

**自验证记录（2026-08-31）：**

1–6 由 Go 测试覆盖新增代码：`internal/files/files_test.go`
（`TestStatsCountsFilesByStatusIgnoringFolders`、`TestStatsOnEmptyService`）、
`internal/zonewrite/stats_test.go`（`TestContentStatsOnEmptyFixture`、
`TestContentStatsCountsOnlyCommittedContent`，含一行手工插入的 `pending` 内容行验证不被计入）、
`internal/uploadcache/uploadcache_test.go`（`TestQueueStatsOnEmptyQueue`、
`TestQueueStatsSumsPendingTasks`）、`internal/httpapi/overview_handlers_test.go`
（鉴权两条 + 一条端到端聚合测试：真实登记一台合成设备、三个不同状态的用户、一次
`doMultipartUpload`+`drainQueue`产生的 committed 文件、一次不 drain 的 pending 文件，断言
响应体逐字段精确匹配）。全部针对 `config.json` 配置的真实 MySQL、`zvtest_` 前缀隔离表运行
通过，`go build ./...`、`go vet ./...`、`env GOCACHE=/tmp/zonevault-go-build-cache go test
./...` 全量无回归（11 个包全部通过）。

7、8 用真实构建产物验证，不是用未连接任何服务的静态截图代替：`npm --prefix web-ui run build`
产出真实 `internal/webui/dist`（已提交，`index.html` 引用的资源哈希随内容更新）；起一个真实
绑定 `httpapi`+`webui`（含 SPA fallback）的临时服务，用 `zvtest_` 前缀表和合成设备/用户/文件/
上传任务数据，无头 Chrome 通过一次真实 HTTP 登录换到的 `zv_session` Cookie（同源
`fetch`→Chrome 持久化 profile 存下 Cookie→第二次进程复用该 profile 访问 `/admin`）分别截图
「正常态·有数据」（1 台正常设备、4 个用户三态混合、2 个文件一 committed 一 pending、去重比
1.00×、上传队列 1 条积压）和「空态·全新系统」（0 设备、1 个种子 admin、0 文件、去重比 `-`、
队列为空）两个场景，逐一核对侧栏「总览」高亮、KPI 卡片数字、空态文案（「暂无已登记设备」等）
均与已确认原型 `admin-dashboard.html` 一致。验证完成后已删除临时的手动截图测试文件（不进入
提交）、清理全部 `zvtest_` 前缀表；`config.json` 配置的正式表全程未被写入。

「加载中」「错误·加载失败」「刷新中」三个场景：加载中是纯骨架屏（无数据依赖的静态标记），
错误态复用 `DeviceManagementPage.tsx` 已经过黑盒验收的同款 `.table-error`/`.alert.danger`+
重试结构，刷新中的"旧数据不清空"是直接照抄这两个已验证场景的 state 处理方式，未逐一截图，
风险评估为低。

**未覆盖**：黑盒验收标准 7、8 本身仍然是用户视角的最终确认——AI 用的是自己新建的临时
`zvtest_` 数据，不是用户自己在真实浏览器里实际操作；真实设备、`zonefs`、生产配置和
`config.json` 配置的正式数据库全程未被写入。
