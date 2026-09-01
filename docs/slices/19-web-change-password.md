# 切片 19：Web 端修改密码

状态：原型已确认，进入字段与状态
分支：`feature/slice-19-web-change-password`

## 1. 可行性

**解决的问题。** 目前唯一能修改密码的方式是服务器本机 CLI（`zonevaultd set-admin-password`，
且只能改 `admin` 一个账号），或管理员在后台给别人重置成随机密码
（docs/slices/04-admin-console.md §4.6）。任何已登录用户想自己主动换一个密码——无论是怀疑泄露、
还是单纯定期轮换——都做不到。这是 01-login 决策 3 明确拆出去、留给"下一个切片"的功能
（docs/slices/01-login.md §3 决策 3、§5 第 136 行），一直没有切片认领。

**项目边界。** 纯后端 Go + 前端 React 改动，复用已有的 `users` 表和 bcrypt 依赖，不引入新技术栈、
新元数据后端或新管理入口，符合第 1 节。

**已发现的死锁（用户 2026-09-01 指出，纳入本切片一并解决）。** `users.must_change_password` 和
登录时的 `403 PASSWORD_RESET_REQUIRED` 分支不是纯粹的假设性预留——04-admin-console 的"管理员
重置密码"从切片 04 起就会把目标账号的 `must_change_password` 置 `TRUE`（`internal/auth/admin.go`
的 `ResetUserPassword`）。而现在的登录逻辑是：`must_change_password=TRUE` 时直接在登录阶段返回
403，**不下发会话 Cookie**（`internal/auth/auth.go` 的 `Login` 函数）。两者叠加的结果是：任何
被管理员用 Web 后台重置过密码的非 `admin` 账号，从此永久进不了 Web——`set-admin-password` CLI
硬编码只认 `username='admin'`，救不了别的账号；再被另一个管理员重置一次也只是换一个新的临时密码，
`must_change_password` 仍然是 `TRUE`，死循环。这是已合并代码里的真实缺陷，不是本切片才引入的
新问题，但只有在做"Web 修改密码"时才有地方接住它，所以一并解决。

**解锁死锁的方案（已确认）：**

1. 登录时 `must_change_password=TRUE` 不再拒发会话——正常签发 `zv_session`，响应体和
   `GET /api/v1/auth/session` 的响应体都新增 `mustChangePassword` 字段。前端检测到这个字段为
   `true` 时强制跳转到改密页，改密页的"当前密码"就是刚才登录用的那个临时密码，改密接口复用本
   切片下面新增的 `POST /api/v1/auth/change-password`，成功后把 `must_change_password` 置回
   `FALSE`。
2. 在改密完成之前，服务端在 `requireAuthenticated`/`requireAdmin` 里拦截：一旦当前会话对应账号
   `must_change_password=TRUE`，除 `POST /api/v1/auth/change-password`、
   `POST /api/v1/auth/logout`、`GET /api/v1/auth/session` 这三个不经过这两个函数的接口外，其它
   任何 `/api/v1/*` 请求一律 `403 PASSWORD_RESET_REQUIRED`——即使绕过前端直接带着有效 Cookie
   调接口也一样，真正兑现"必须先改密"，不是只在前端做视觉引导。`handleChangePassword` 自己需要
   一个不带这道拦截的"只要会话有效就放行"辅助函数来定位当前用户（否则会自锁：不让通过就永远
   改不了密码）。

否决方案：只在前端拦截、后端所有接口照常放行。理由：`must_change_password` 字段名和现有验收标准
（04-admin-console.md §7 第 7 条"登录响应/后续访问都要求先改密"）本来就是"强制"语义，纯前端拦截
下用户可以绕过前端直接调接口继续用临时密码，"强制"名不副实。

**技术方案（改密接口本身）：**

| 方案 | 说明 | 结论 |
| :--- | :--- | :--- |
| 新增自助改密接口，要求旧密码 | `POST /api/v1/auth/change-password`，登录态校验用上面提到的"不带强制改密拦截"的辅助函数（任意已登录账号，不要求 `is_admin`），请求体 `{oldPassword, newPassword}`；服务端用 `bcrypt.CompareHashAndPassword` 校验旧密码，通过后更新 `password_hash` 并把 `must_change_password` 置 `FALSE`。 | **推荐**。和 04-admin-console 的 `ResetUserPassword`（管理员重置他人密码，不校验旧密码）是两条不同规则的路径，命名区分开，不复用同一个接口靠参数分支。 |
| 复用管理员的 `reset-password` 接口，让用户也能调 | 让普通用户对自己调 `POST /api/v1/admin/users/{id}/reset-password`。 | 否决：那个接口生成随机密码、不校验旧密码，语义是"管理员重置他人"，让普通用户对自己调用意味着旧密码校验形同虚设，任何拿到有效会话（含被盗会话）的人都能直接清空原密码，安全性不如要求旧密码。 |
| 用 CLI 支持任意用户名解锁死锁 | 把 `set-admin-password` 改成接受 `--username` 参数，管理员被重置的账号锁死后由运维在服务器本机跑 CLI 解围。 | 否决：这样"管理员在 Web 后台重置密码"这个自助功能就变得毫无意义——每次重置完还要有人能登录服务器本机跑命令，普通多用户场景下大概率没有这个条件；只是把死锁挪了个位置，没有真正解决"Web 自助改密"要解决的问题。 |

**改密成功后的会话处理（已确认）：** 让该账号在其它设备/浏览器上的现有会话全部失效，只保留当前
这次改密请求所用的会话——`DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`。这只是
"改密"这一个动作的副作用（清理这一个用户名下的其它会话行），不引入 03-session-restore 决策 4
明确排除的通用"管理员踢人下线"能力，不需要新表、新接口或后台入口。

**密码策略：** 复用 04-admin-console 已经定的"至少 8 位"（`internal/auth/admin.go` 的
`minPasswordLength`），不新增更复杂的强度规则。

**UI 入口，两处：**

1. **主动改密**：用户下拉菜单（`HomeShell.tsx` 里"后台管理"/"登出"所在的 `user-dropdown`）新增
   一项"修改密码"，点击弹出弹窗（复用现有 `dialog-mask`/`dialog-panel` 样式，和"新建文件夹"/
   "移动"弹窗同一套交互模式），字段：当前密码、新密码、确认新密码。
2. **强制改密**：登录响应/会话校验带 `mustChangePassword: true` 时，`App.tsx` 不渲染
   `HomeShell`/`AdminLayout` 等任何正常路由，改渲染一个独占全屏的强制改密页（结构上更接近
   `LoginPage` 那种全屏卡片，而不是弹窗——用户此时还没有"看得到"的主界面可以在背后弹窗）；表单
   字段和提交逻辑与①共用同一个改密接口，成功后才放行进入正常主界面。这个页面上仍保留"登出"
   出口，方便用户放弃、换个账号登录。

两处都是新交互，需要走第 2 步原型确认（正常态、空态、错误态：旧密码错误、新密码过短、两次新
密码不一致、服务不可用）。

**结论：建议做，方案如上；等待用户确认后进入原型设计。**

## 2. 原型

高保真原型（`/design`，2026-09-01 确认）：
<https://claude.ai/code/artifact/bb5222c6-4918-484f-a6ab-2eb1a618d29d>

两个画板：

1. **主动改密弹窗**：背景是简化的文件浏览器外壳，用户下拉菜单新增"修改密码"项，弹窗复用现有
   `dialog-mask`/`dialog-panel`/`form-field` 样式。顶部场景条覆盖：空态、正常态·可提交、提交中、
   错误·当前密码不正确、错误·新密码过短、错误·两次不一致、错误·服务不可用、成功。
2. **强制改密全屏页**：视觉沿用 `LoginPage` 的卡片布局（品牌区 + zone-rail 装饰），文案说明
   "管理员刚刚重置了你的密码，请设置一个只有你自己知道的新密码后继续"，保留"登出切换账号"
   出口；同样八个场景，成功态展示自动跳转文案（"正在进入系统…"），不是可点击的按钮——这一步
   不需要用户再操作。

确认的文案要点：
- 强制改密页说明"在设置新密码之前，除了登出，其它任何功能都无法使用"，向用户交代第 1 节的
  服务端强制拦截行为，不是纯 UI 提示。
- 两处都提示"改密后，你在其它设备/浏览器上的登录会被自动退出"，呼应第 1 节已确认的会话处理。
