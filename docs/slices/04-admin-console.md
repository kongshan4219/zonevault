# 切片 04：后台管理控制台

状态：原型已确认，待设计字段与状态
分支：`feature/slice-04-admin-console`

## 1. 可行性

**解决的问题。** 切片 02 把「后台管理」入口做成了一个真实可跳转的占位页
（`web-ui/src/AdminPlaceholder.tsx`：标题「后台管理即将推出」+ 说明文字 +「返回我的文件」
按钮），当时明确记录这是占位、不承载真实产品设计意图
（[02-home-shell.md §3 决策 3](02-home-shell.md)）。管理员点进去除了一句话什么都做不了。
同时，系统目前只有内置 `admin` 一个账号，`zonevaultd set-admin-password` 只能改这一个账号
的密码，没有任何创建、停用、解锁其它账号的手段——这也是切片 02 验收标准 7 留下的遗留问题：
「`isAdmin=false`（普通用户）分支的黑盒验收：当前唯一真实账号是种子 `admin`
（`is_admin=TRUE`），没有账号管理功能可以创建普通用户」。本切片把这个占位换成真实的后台
管理控制台，第一个真实页面就是用户管理，顺带补上这个测试缺口。

**项目边界。** Web UI 是唯一的管理入口（AGENTS.md §1），用户管理属于本地 Web 存储管理系统
自带的职责范围，不引入新的元数据后端、不新增管理入口、不改变核心技术选型（除路由，见下方
决策 3，已获用户明确同意）。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 本轮切片范围 | 控制台外壳 + **用户管理**一个真实页面（2026-08-28，用户确认） | **外壳 + 设备/Zone 管理**：存储后端（HM-SMR/ZBD、`zonefs`）尚未实现，设备页只能摆假数据，违反 AGENTS.md §4 的垂直切片原则，参考 [02-home-shell.md](02-home-shell.md) 里「文件存储后端还没有实现，本切片不做真实的文件列表」同一条边界。**只做外壳 + 概览 Dashboard**：当前只有 `users`/`sessions` 两张表，Dashboard 能放的真实指标很少（用户数、在线会话数），容易变成为填版面而造指标，不如直接做一个有真实交互的功能页 |
| 2 | 视觉方向 | 只借鉴 `smr-manager`（本地参考项目 `/home/kongshan/Documents/project/java/smr-manager`）的**布局骨架**，颜色、字体全部沿用 ZoneVault 现有 `designs/zonevault/styles.css` token（2026-08-28，用户确认） | **后台整体换用 smr-manager 的深色 + 青色品牌**（画布 `#0a0a0b`、品牌色 `#22d3ee`）：ZoneVault 前台网盘和后台管理是同一个产品的两个入口，不是两个产品，换一套色板会让用户在两个界面之间感到"不是同一个系统"，也违反 AGENTS.md §1"不得引入用户未批准的替代技术栈"里对视觉一致性的隐含要求 |
| 3 | 前端路由 | 引入 **react-router-dom**（2026-08-28，用户明确同意；实现步骤才真正安装依赖） | **继续本地 state 切换**：`web-ui/src/App.tsx` 目前用 `View` 联合类型在 `checking`/`login`/`home`/`admin-placeholder` 间切换（[01-login.md §3 决策 8](01-login.md)、[02-home-shell.md §3 决策 1](02-home-shell.md)）。后台会有多个子页面（用户管理、之后可能的设备/审计），继续叠加本地 state 会让"深链、浏览器前进后退、地址栏分享"都无法支持，用户管理页本身也需要"新建用户"这类弹窗状态与页面路由分层，不适合再用一层 state 硬撑。**自写 hash 路由**：零依赖但要自己处理深链解析、404、query 参数等边界情况，工作量不比接入成熟库小，价值也低于直接用社区方案 |

**决策 3 的两个连带影响（本轮只记录，不在本轮处理，留给「接口」「实现」步骤）：**

1. `internal/webui/webui.go` 目前是裸 `http.FileServer(http.FS(sub))`，注释写明
   「因为没有前端路由（见 docs/slices/01-login.md §3 决策 8），一个普通的静态文件服务器就
   够了：这个应用不会请求任何构建产物里没有的路径」。引入前端路由后这个前提不再成立，
   深链例如 `/admin/users` 直接访问会 404，**实现步骤必须给这个 handler 加 SPA fallback**
   （找不到对应文件时回落到 `index.html`）。
2. 现有三个接口（`POST /auth/login`、`GET /auth/session`、`POST /auth/logout`）都不校验
   `is_admin`。后台管理相关的新接口属于管理操作，**服务端必须自己做鉴权**，不能只靠前端
   隐藏导航入口——非管理员如果直接构造请求，接口层必须拒绝。

**结论：做。** 本轮只走到 AGENTS.md §4 的第 2 步（原型），确认后再进入字段/接口/数据/实现。

## 2. 原型

新增原型页面 `designs/zonevault/pages/admin-console.html`，延续 `designs/zonevault/` 已有的
纯 HTML/CSS/原生 JS 原型形式（无构建、无外部网络依赖），复用 `styles.css` 里已确认的全部
token 和 `.brand-row`/`.alert`/`.badge`/`.proto-bar` 共享类，不新起一套设计语言。

**外壳结构**（骨架借自 smr-manager 的 `AdminLayout`，尺寸和颜色见下方"骨架取舍"）：

```
侧栏（232px，与首页导航壳同宽）
  品牌块：Z 角标 + "ZoneVault" + "管理控制台"
  分组导航：
    身份    用户管理（本切片唯一真实页面，激活态）
    存储    设备与 Zone（真实可点击，带"即将开放"徽章，点击后内容区切到占位视图；
             不做成禁用态死链接——沿用 [02-home-shell.md §3 决策 3](02-home-shell.md)
             的先例，"后台管理"入口本身当初就是因为用户要求"点击后要有真实反应"
             才从禁用按钮改成真实占位视图，这里是同一优先级的顶层入口，同样处理）
  侧栏底部：「返回我的文件」入口
顶栏（56px 定高）
  左：当前页面标题「用户管理」
  右：复用首页导航壳已确认的用户下拉（头像 + 用户名 + 角色 + 登出）
内容区（padding 24px）
  用户管理页
```

**用户管理页结构**（骨架借自 smr-manager 每个列表页统一的组成：`PageHeader` → 可选页面级
`.alert` → 一张卡片包住"筛选条 + 表格 + 分页" → 脚注 → 弹窗）：

页头「用户管理」+ 副标题「管理登录账号、角色与锁定状态」+ 右上「新建用户」主按钮；
工具条含用户名搜索框 + 状态筛选（全部/正常/已停用/锁定中）。

表格列全部来自 `users` 表已有字段（[SCHEMA.md §3.2](../SCHEMA.md)），不发明任何新列：

| 列 | 来源字段 | 展示形式 |
| :--- | :--- | :--- |
| 用户名 | `username` | 等宽字体（`.mono`） |
| 角色 | `is_admin` | 标签：「管理员」（accent-soft）/「普通用户」（中性） |
| 状态 | `state` + `locked_until` | 标签：「正常」（success-soft）/「已停用」（danger-soft）/`locked_until` 在未来时叠加「锁定中」（warning-soft） |
| 最近登录 | `last_login_at` | `NULL` 显示「从未登录」（muted） |
| 创建时间 | `created_at` | — |
| 操作 | — | 停用/启用、重置密码、设为管理员/取消管理员 |

新建用户弹窗字段同样只用现有列：用户名、初始密码、是否管理员（`is_admin`）、是否要求
首次登录改密（`must_change_password`——切片 01 就有的字段和 `403 PASSWORD_RESET_REQUIRED`
分支，一直没有 Web 入口能触发，这里是第一次真正用上）。

**场景切换条覆盖的状态**（8 个）：

1. 正常态 · 用户列表（含一行已停用、一行锁定中、一行从未登录，混合展示所有状态）
2. 空态 · 只有内置管理员一个账号（全新系统的初始状态）
3. 空态 · 搜索无结果
4. 加载中
5. 错误 · 列表加载失败（`.alert.danger` + 重试按钮，风格对齐首页导航壳的"错误·加载失败"场景）
6. 弹窗 · 新建用户
7. 弹窗 · 停用用户二次确认（危险操作，参考同类确认弹窗的克制程度，不做多余的二次输入）
8. 即将开放 · 设备与 Zone 占位页（点击侧栏对应项时的内容区展示，非独立场景按钮，随导航联动）

**从 smr-manager 借的骨架特征（精确值）：**

| 元素 | smr-manager 实测值 | 本原型采用 |
| :--- | :--- | :--- |
| 侧栏宽 | `--sidebar-width: 232px` | 232px，与 `.sidebar { flex: 0 0 232px }` 一致，未作改动 |
| 侧栏底色/分隔线 | `--bg-card` + 右侧 1px 分隔线 | `var(--surface)` + `border-right: 1px solid var(--border)`，同现有首页壳 |
| 品牌块 | `.brand { padding:16px; border-bottom }`，mark 32px/圆角8 + 两行文字（14px/600 + 11px muted） | 沿用现有 `.sidebar-brand .mark`（30px/圆角9/mono 14px）+ 加一行 12px muted 副标题「管理控制台」 |
| 分组导航（本轮核心借入项） | `.nav-group { margin-bottom:14px }` + `.nav-label { font-size:11px; padding:4px 10px; letter-spacing:.05em }` | 同结构，颜色换 `var(--text-muted)` |
| 导航项 | `.nav-item { height:34px; padding:0 10px 0 14px; border-radius:7px; font-size:13px }` | 同尺寸；hover `var(--bg-well)`；激活态 `background:var(--accent-soft); color:var(--accent)` |
| 激活态左侧色条 | `.accent { position:absolute; left:0; top:8px; bottom:8px; width:3px; border-radius:2px }` | 借入，激活时 `background:var(--accent)` |
| 侧栏底部 | `.sidebar-foot` 放环境徽章 | 改放「返回我的文件」入口——后台必须有明确的回前台路径 |
| 顶栏 | `.topbar { height:56px; padding:0 24px; border-bottom }` | 56px 定高（首页导航壳的 `.top-row` 是 `padding:16px 28px` 不定高，后台走更紧凑的定高顶栏） |
| 用户区 | `.admin-chip` + 240px 下拉菜单 | 不借用，直接复用首页导航壳已确认的 `.user-trigger`/`.user-dropdown`（232px/圆角12），只把菜单里「后台管理」项换成「返回我的文件」，视觉和交互与前台完全一致 |
| 内容区 | `.content { flex:1; overflow-y:auto; padding:24px }` | 同值 |
| 页头 | `.page-header` + `.page-title{20px/600}` + `.page-subtitle` + 右侧 `.actions` | 借入，字号沿用 |
| 表格 | 表头 `12px/500 muted`，数据行 `padding:10px 12px`，行 hover `var(--bg-well)`，无斑马纹、无表头填色 | 借入，颜色换 ZoneVault token |
| 标签 | `.tag { height:22px; padding:0 8px; border-radius:6px; font-size:12px; font-weight:500 }` | 借入，配 `--success-soft`/`--warning-soft`/`--danger-soft`/`--accent-soft` |
| 空态/加载态 | `.empty-state`/`.loading-state`，渲染在表头下方而不是替换整张表 | 借入 |
| 筛选条 | `flex; align-items:flex-end; gap:12px`，输入控件压到 32px 高，固定带"查询"+"重置" | 借入 |
| 分页 | 左侧"共 N 条"，右侧窗口化页码按钮（28px） | 借入 |
| 弹窗 | 遮罩 `rgba(0,0,0,.6)`，顶部对齐（`padding:8vh 16px 16px`），面板默认宽 520px | 借入，圆角改用 ZoneVault 的 12px，阴影改用 `var(--shadow)` |

**刻意不照抄的两点：**

- **导航项保留图标。** smr-manager 后台侧栏是纯文字 + 色条、没有图标；但 ZoneVault 现有首页
  导航壳的 `.side-nav-item` 用 17px 描边 SVG（`stroke-width:1.6`），前后台图标语汇需要一致，
  后台导航沿用同样的 17px 图标 + 色条组合，不是纯文字。
- **不引入 Toast 组件族。** smr-manager 用右上角 toast 承载操作反馈；ZoneVault 目前只有
  `.alert` 一种反馈组件（登录页、首页导航壳都在用）。本原型的操作反馈统一走页面级
  `.alert`，不为这一个切片新增一整套组件。

**原型确认结论（2026-08-28，用户确认）：** 用户走查 `admin-console.html` 全部 8 个场景
（正常列表、两种空态、加载中、加载失败、新建用户弹窗、停用确认弹窗、设备与 Zone 占位页）后
回复「验收通过」，无修改意见。外壳骨架（分组侧栏、定高顶栏、用户下拉复用）、用户管理页的列
和信息架构按本节设计确定，进入下一步（字段与状态）。

## 3. 已确认的决策

见 §1 方案对比表的三条决策。

## 4. 字段与状态

待定——本轮只做到原型确认，字段与状态设计留给下一步。

## 5. 接口

待定——本轮只做到原型确认，接口设计留给下一步。

## 6. 数据

待定。预计零 schema 改动：`users` 表现有列（`username`/`is_admin`/`state`/`locked_until`/
`last_login_at`/`created_at`/`must_change_password`）已覆盖用户管理页所需的全部字段
（见 [SCHEMA.md §3.2](../SCHEMA.md)），具体待接口设计阶段确认。

## 7. 验收标准

待定——本轮只做到原型确认，验收标准留给实现步骤前最终确定。
