# 切片 04：后台管理控制台

状态：实现完成，待用户黑盒验收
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

**场景切换条覆盖的状态**（10 个，比最初设计多了重置密码的两步弹窗——见 §3 决策 4）：

1. 正常态 · 用户列表（含一行已停用、一行锁定中、一行从未登录，混合展示所有状态；
   当前登录账号 `admin` 那一行的"停用"/"取消管理员"按钮呈禁用态，见 §3 决策 5）
2. 空态 · 只有内置管理员一个账号（全新系统的初始状态）
3. 空态 · 搜索无结果
4. 加载中
5. 错误 · 列表加载失败（`.alert.danger` + 重试按钮，风格对齐首页导航壳的"错误·加载失败"场景）
6. 弹窗 · 新建用户
7. 弹窗 · 停用用户二次确认（危险操作，参考同类确认弹窗的克制程度，不做多余的二次输入）
8. 弹窗 · 重置密码确认（第一步：确认要重置，说明原密码立即失效）
9. 弹窗 · 重置密码结果（第二步：只展示一次生成的新密码，原型里是示例值，真实密码由后端生成）
10. 即将开放 · 设备与 Zone 占位页（点击侧栏对应项时的内容区展示，非独立场景按钮，随导航联动）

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

前三条见 §1 方案对比表。原型走查确认后，设计字段与状态时又浮现三个原型没有覆盖到的真实
产品决策（原型里"重置密码"按钮当时没有接任何弹窗，"设为/取消管理员"也只是静态展示），
逐一请用户拍板：

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 4 | 重置密码怎么做 | 系统生成随机密码，弹窗只展示一次（2026-08-28，用户确认） | **管理员手动输入新密码**：管理员会知道且可能代填一个弱密码，随机生成规避这个风险；弹窗"只展示一次"是因为密码只在响应体里出现这一次，服务端不落明文、不二次展示 |
| 5 | 防自锁保护 | 需要：不允许当前登录管理员停用自己的账号、或取消自己的管理员身份（2026-08-28，用户确认） | **不做限制**：内置只有一个管理员账号时，一次误操作会把所有人挡在后台外面，且没有其它恢复入口（`zonevaultd set-admin-password` 只改密码，不改 `is_admin`/`state`）；见 §4 关于"如何保证系统至少有一个启用中的管理员"的推导 |
| 6 | 是否加"解锁"操作 | 本轮不做（2026-08-28，用户确认） | **本轮加上**：现有锁定策略从 [01-login.md §4](01-login.md) 起就是"失败 5 次自动锁 15 分钟，到期自动解除"，系统里从未有过人工解锁的能力；本轮只做用户生命周期最基本的动作（新建/停用/启用/改密/角色），解锁是一个新能力，留给真有需求时的后续切片 |

## 4. 字段与状态

### 4.1 列表筛选与分页（客户端状态）

| 状态 | 说明 |
| :--- | :--- |
| `search`（字符串） | 用户名子串匹配，去首尾空白；和登录用户名匹配一样按字节精确比较（`utf8mb4_bin`），不做大小写折叠 |
| `statusFilter` | `all`/`active`/`disabled`/`locked` 四选一，默认 `all` |
| `page`/`pageSize` | 默认第 1 页、每页 20 条 |

### 4.2 每行的派生状态

`locked`（是否锁定中）不是存储字段，是 `locked_until IS NOT NULL AND locked_until > 当前时间`
的派生值。为避免浏览器和服务器时钟不一致导致前端误判，这个布尔值由**服务端计算好**随行数据
下发（`locked` 字段），前端不用 `lockedUntil` 自己和本地时间比较；`lockedUntil` 仍然下发，
只用于展示"锁定中 · 至 HH:mm"。

`state`（`ACTIVE`/`DISABLED`）与"是否锁定"是两个独立维度（[SCHEMA.md §3.2](../SCHEMA.md)
本就如此）：一个 `DISABLED` 账号也可能同时 `locked_until` 未过期，界面上优先展示"已停用"
标签（停用是管理员主动动作，优先级高于自动锁定这个被动状态）。

### 4.3 新建用户

字段：`username`（非空去空白）、`password`（明文，长度 ≥ 8 位——原型输入框提示"至少 8 位"，
本切片新定这条最小密码策略，此前系统没有任何地方校验密码长度）、`isAdmin`（默认 `false`）、
`mustChangePassword`（默认 `true`，对应原型弹窗默认勾选）。用户名唯一性由数据库唯一键兜底
（见 §6），不在应用层重复查重。

### 4.4 停用 / 启用

`state` 在 `ACTIVE`/`DISABLED` 间切换，只改这一个字段。**不做的事**：不清理
`failed_login_count`/`locked_until`——停用/启用和登录失败计数是两件独立的事，账号重新启用后
如果之前有残留的失败次数，按现有规则本来就会在下次登录成功或锁定过期后清零，本切片不额外
处理。

### 4.5 角色切换（设为管理员 / 取消管理员）

`is_admin` 直接置反，只改这一个字段。

### 4.6 重置密码

点击后端弹出确认弹窗 → 确认后服务端生成一个随机密码（`crypto/rand`，62 进制字符集
`[A-Za-z0-9]`，16 位），bcrypt 哈希后写入 `password_hash`，同时把 `must_change_password`
强制置为 `true`（不管重置前是什么值——这是一次性密码，必须逼着换成本人自己设的密码）。
生成的明文密码只在这一次 HTTP 响应体里出现，不落库、不写日志，前端弹窗展示一次后不再能
找回，和创建用户时的初始密码属于同一类"一次性凭据"处理方式。

### 4.7 防自锁保护如何生效

只守住两个入口，不需要额外的"系统里还剩几个管理员"计数逻辑，因为可以推出充分性：任何时刻
要让系统降到 0 个管理员，必然要有某一次操作"取消最后一个管理员的 `is_admin`"，而这次操作
的执行者要么是这个最后的管理员本人（会被"不能取消自己的管理员身份"挡住），要么是另一个还
在职的管理员（说明当时系统还有 ≥2 个管理员，取消后仍 ≥1 个）。所以只要"不能停用/取消自己"
这条规则在——不管是前端隐藏按钮还是后端拒绝请求——系统就始终保有至少一个启用中的管理员账号。

**前端**：`opsCell` 渲染时若这一行的 `username` 等于当前登录用户名，"停用"和"取消管理员"
按钮渲染为禁用态并带 `title` 提示（已在原型里体现，见 `admin-console.html`）。
**后端必须重复这条校验**（不能只靠前端隐藏按钮，见 §1 决策 3 的连带影响 2）：请求的目标
`id` 等于当前会话 `user_id` 时，停用接口和"设为管理员=false"的角色接口直接拒绝。

## 5. 接口

新增一组后台管理接口，前缀 `/api/v1/admin/`，复用 [HTTP_API.md §1](../HTTP_API.md) 已确认
的通用约定（JSON、统一错误信封、`zv_session` Cookie 鉴权）。**这组接口在通过既有会话校验
之外，额外要求 `users.is_admin = TRUE`**——见 §1 决策 3 的连带影响 1：现有三个接口都不校验
`is_admin`，这组新接口是第一批要做这件事的。

鉴权失败的统一响应（所有 `/api/v1/admin/*` 接口共用）：

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未带 `zv_session` Cookie，或会话不存在/已过期（判断逻辑复用 [03-session-restore.md §5](03-session-restore.md) 已有的会话查询） |
| 403 | `FORBIDDEN` | 会话有效但 `users.is_admin = FALSE` |

用户资源用 `users.id`（`BIGINT`）定位，不用 `username`——`username` 允许任意 Unicode
（[SCHEMA.md §3.2](../SCHEMA.md)），塞进 URL 路径要处理编码和特殊字符（例如包含 `/` 的
用户名），`id` 本来就是"所有关联/更新都以此为键"的既定约定。

### `GET /api/v1/admin/users`

查询参数：`q`（用户名子串，可省略）、`status`（`all`/`active`/`disabled`/`locked`，默认
`all`）、`page`（默认 1）、`pageSize`（默认 20，上限 100）。

成功响应 `200`：

```json
{
  "items": [
    { "id": 1, "username": "admin", "isAdmin": true, "state": "ACTIVE",
      "locked": false, "lockedUntil": null,
      "lastLoginAt": "2026-08-28T01:12:00Z", "createdAt": "2026-08-20T00:00:00Z" }
  ],
  "total": 5
}
```

### `POST /api/v1/admin/users`（新建用户）

请求：`{ "username": "lucy", "password": "at-least-8-chars", "isAdmin": false, "mustChangePassword": true }`

成功响应：`201`，响应体是新建用户的行（形状同列表项，不含密码）。

失败响应：

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | 用户名去空白后为空，或密码短于 8 位，或请求体不是合法 JSON |
| 409 | `USERNAME_TAKEN` | 用户名已存在（`uq_users_username` 唯一键冲突） |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### `POST /api/v1/admin/users/{id}/disable`、`POST /api/v1/admin/users/{id}/enable`

无请求体。成功 `200 {}`。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `CANNOT_MODIFY_SELF` | 仅 `disable`：`{id}` 等于当前会话所属用户 |
| 404 | `USER_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | — |

### `POST /api/v1/admin/users/{id}/role`（设为管理员 / 取消管理员）

请求：`{ "isAdmin": false }`。成功 `200 {}`。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `CANNOT_MODIFY_SELF` | `isAdmin=false` 且 `{id}` 等于当前会话所属用户 |
| 404 | `USER_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | — |

### `POST /api/v1/admin/users/{id}/reset-password`

无请求体。成功响应：`200 { "password": "k7Qm2xF9pR4t..." }`——生成的明文密码只在这一次响应里
出现（见 §4.6）。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `USER_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | — |

## 6. 数据

零 schema 改动。全部读写 [SCHEMA.md §3.2](../SCHEMA.md) 已确认的 `users` 表现有列
（`id`/`username`/`password_hash`/`state`/`must_change_password`/`is_admin`/
`failed_login_count`/`locked_until`/`last_login_at`/`created_at`/`updated_at`），不新增列、
不新增表、不写 migration 文件。

**列表查询**（`GET /api/v1/admin/users`）：

```sql
SELECT id, username, is_admin, state, locked_until, last_login_at, created_at
FROM users
WHERE (? = '' OR username LIKE CONCAT('%', ?, '%'))
  AND (
    ? = 'all'
    OR (? = 'active'   AND state = 'ACTIVE'  AND (locked_until IS NULL OR locked_until <= ?))
    OR (? = 'disabled' AND state = 'DISABLED')
    OR (? = 'locked'   AND state = 'ACTIVE'  AND locked_until IS NOT NULL AND locked_until > ?)
  )
ORDER BY created_at ASC, id ASC
LIMIT ? OFFSET ?
```

`locked` 派生字段由应用层拿同一个"当前时间"（复用 [03-session-restore.md](03-session-restore.md)
已有的 `auth.Service.Now` 时钟抽象）和 `locked_until` 比较得出，不新写一条 SQL。配一条
`SELECT COUNT(*) ... WHERE <同一组条件>` 取 `total`。

**新建**：

```sql
INSERT INTO users
  (username, password_hash, state, must_change_password, is_admin,
   failed_login_count, created_at, updated_at)
VALUES (?, ?, 'ACTIVE', ?, ?, 0, ?, ?)
```

`password_hash` 复用 [01-login.md](01-login.md) 已确认的 bcrypt 方式生成。唯一键冲突
（`uq_users_username`）映射为 `409 USERNAME_TAKEN`。

**停用/启用**：`UPDATE users SET state = ?, updated_at = ? WHERE id = ?`。

**角色切换**：`UPDATE users SET is_admin = ?, updated_at = ? WHERE id = ?`。

**重置密码**：`UPDATE users SET password_hash = ?, must_change_password = TRUE, updated_at = ? WHERE id = ?`，
新密码明文只存在于内存和这一次的 HTTP 响应体里，函数返回后不再持有。

## 7. 验收标准

以下是实现阶段的验收标准草案，实现完成后如有偏差以实际提交为准：

1. 未带 `zv_session` Cookie 或会话失效时访问任意 `/api/v1/admin/*` 接口 → `401 NOT_AUTHENTICATED`。
2. 带有效会话但 `is_admin = FALSE` 时访问任意 `/api/v1/admin/*` 接口 → `403 FORBIDDEN`。
3. `GET /api/v1/admin/users`：`q`/`status`/`page`/`pageSize` 四个查询参数分别验证过滤和分页
   正确；`locked` 字段和 `locked_until` 是否过期的实际情况一致。
4. `POST /api/v1/admin/users`：正常创建成功；用户名重复 → `409 USERNAME_TAKEN`；用户名为空
   或密码短于 8 位 → `400 INVALID_REQUEST`。
5. `POST .../disable`、`.../enable`：正常切换 `state` 成功；`{id}` 不存在 → `404
   USER_NOT_FOUND`；`disable` 目标是当前登录账号自己 → `400 CANNOT_MODIFY_SELF`（Go 测试和
   黑盒各覆盖一次，黑盒验证前端按钮确实是禁用态、无法触发这条路径，Go 测试直接打接口验证
   服务端独立拒绝）。
6. `POST .../role`：正常切换 `is_admin` 成功；`isAdmin=false` 且目标是自己 →
   `400 CANNOT_MODIFY_SELF`。
7. `POST .../reset-password`：响应体带一个新生成的明文密码；用这个密码能成功登录该账号，
   且登录响应/后续访问都要求先改密（`must_change_password` 已被置 `true`）。
8. Go 测试覆盖 1–7 全部分支，`internal/webui/webui.go` 加了 SPA fallback 后，直接访问
   `/admin/users` 深链能正确渲染而不是 404（见 §1 决策 3 连带影响 1）。
9. `npm --prefix web-ui run build` 通过；构建产物截图确认列表/新建/停用/重置密码/角色切换
   在真实 React 实现里的渲染和交互和已确认原型一致。
10. 黑盒验收：管理员账号登录后台，走一遍"新建用户 → 用新用户登录（普通用户身份，看不到
    后台管理入口）→ 回后台重置该用户密码 → 用新密码登录 → 停用该用户 → 该用户登录被拒绝"
    完整链路；用内置 `admin` 账号验证"停用/取消管理员"按钮对自己那一行确实禁用。

**自验证记录（2026-08-29）：**

1–8 由 Go 测试覆盖：`internal/auth/admin_test.go`、`internal/httpapi/admin_handlers_test.go`、
`internal/webui/webui_test.go` 新增 20+ 个用例，针对 `config.json` 配置的真实 MySQL、
`zvtest_` 前缀隔离表运行通过；`go test ./...` 全量无回归。`npm --prefix web-ui run build`/
`npm run lint` 通过，零警告（和改动前基线一致）。

验收标准 9、10 描述的"真实交互"和"完整黑盒链路"，本轮没有用未连接任何服务的静态截图代替
（那是 [03-session-restore.md](03-session-restore.md) 在没有可用验证手段时的退让），而是用
`zvtest_` 前缀表起了一个真实绑定 `httpapi` + `webui`（含 SPA fallback）的临时服务，无头
Chrome 走了一遍完整交互：登录 → 后台用户列表（真实数据）→ 深链硬刷新 `/admin/users`（验证
SPA fallback 在真实内嵌服务器里生效，不是只在隔离的 Go test 里）→ 搜索过滤 → 新建用户 →
重置密码（响应体是后端真实生成的随机密码，不是写死的示例值）→ 自锁校验（`admin` 自己那一行
的"停用"/"取消管理员"按钮确认为禁用态且带提示文案）→ 停用用户（行状态实时更新）→ 设备与
Zone 占位页 → 登出 → 非管理员账号（`ops`）直接访问 `/admin/users` 被退回首页。全程截图核对，
过程中发现并修好一个真实 bug：表格行内按钮最初用一次性 `document.querySelectorAll` 绑定点击
事件，晚于 `renderRows` 动态渲染出来的行，导致真实点击完全没反应（只有场景栏按钮能触发），
已改成事件委托。验证完成后已清理全部 `zvtest_verify_` 前缀表；只读确认过验证前后
`config.json` 里真实的 `users`（1 行,种子 `admin`）/`sessions` 表行数未受影响。

**未覆盖**：黑盒验收标准 10 本身仍然是用户视角的最终确认——AI 用的是自己新建的 `zvtest_`
临时账号，不是用户自己在生产环境里实际操作；真实设备、`zonefs`、生产配置和 `config.json`
配置的正式数据库全程未被写入。
