# 切片 19：Web 端修改密码

状态：验收通过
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

高保真原型（`/design`，2026-09-01 确认；随后按 `designs/zonevault/README.md` 的既有约定
补齐成本仓库的持续演进原型，唯一源码见下方两处，`claude.ai/design` 项目 ZoneVault 是其只读
镜像）：

- **主动改密弹窗**：不单独建页——它挂在已有的
  [designs/zonevault/pages/file-browser.html](../../designs/zonevault/pages/file-browser.html)
  里（用户下拉菜单新增"修改密码"项，`?scenario=change-password` 系列场景直达），因为它在真实
  产品里就是文件浏览器页面弹出的一个对话框，不是独立页面；和该文件里"新建文件夹"/"移动"/
  "删除"三个既有弹窗同一个模式（复用 `dialog-mask`/`dialog-panel`/`form-field` 样式，场景条
  按钮直达每个状态）。覆盖场景：空态、正常态·可提交、提交中、错误·当前密码不正确、错误·新密码
  过短、错误·两次不一致、成功；当前密码的正确值在原型里固定为 `correctpass`，用于演示真实点击
  提交后的校验路径，不止是预设好的静态错误态。
- **强制改密全屏页**：这是独立路由（`must_change_password=true` 时整页替换，不是任何页面的
  子状态），单独建页：
  [designs/zonevault/pages/forced-change-password.html](../../designs/zonevault/pages/forced-change-password.html)。
  视觉沿用 `LoginPage` 的卡片布局（品牌区 + zone-rail 装饰），文案说明
  "管理员刚刚重置了你的密码，请设置一个只有你自己知道的新密码后继续"，保留"登出切换账号"
  出口；同样八个场景，成功态展示自动跳转文案（"正在进入系统…"），不是可点击的按钮——这一步
  不需要用户再操作。

确认的文案要点：
- 强制改密页说明"在设置新密码之前，除了登出，其它任何功能都无法使用"，向用户交代第 1 节的
  服务端强制拦截行为，不是纯 UI 提示。
- 两处都提示"改密后，你在其它设备/浏览器上的登录会被自动退出"，呼应第 1 节已确认的会话处理。

## 3. 字段与状态

**表单字段**（两个入口共用同一套）：`currentPassword`（当前密码，密码框，必填）、
`newPassword`（新密码，密码框，必填）、`confirmPassword`（确认新密码，密码框，必填，只用于
前端本地比对，不出现在请求体里）。密码字段不做首尾空白裁剪——和 01-login 对用户名的处理不同，
空白本身可能是密码的一部分，原样比较。

**提交按钮的启用条件（就绪态）**：三个字段均非空即可点击提交；新旧密码是否一致、新密码长度是否
达标，都不提前禁用按钮，放到点击提交之后校验——这是延续 `HomeShell.tsx` 里"新建文件夹"/"移动"
弹窗的校验时机（点击时校验、用 `field-error` 展示，不预先禁用），而不是登录页那种只在"任一字段
为空"这一种情况下禁用的风格。二者在原型里都已经这样呈现（错误态场景下按钮不是被禁用后强行点开
的，是一次真实提交返回错误后的结果）。

**提交时的校验顺序**：

1. 客户端本地比对：`confirmPassword !== newPassword` → 不发请求，直接在"确认新密码"字段下方
   显示"两次输入的新密码不一致。"（`confirmPassword` 从始至终只留在浏览器里）。
2. 调 `POST /api/v1/auth/change-password`（请求体 `{currentPassword, newPassword}`）：
   - 旧密码不匹配 → `400 OLD_PASSWORD_INCORRECT`，"当前密码"字段清空、标红，下方显示
     "当前密码不正确，请重新输入。"（沿用登录页"密码错误清空重填"的处理方式）。
   - 新密码短于 8 位 → `400 INVALID_REQUEST`——复用 04-admin-console 创建用户时"密码短于 8 位"
     的同一个错误码；到达服务端时三个字段已经确认非空（前端已挡掉空值），这个接口上
     `INVALID_REQUEST` 只可能由这一种情况触发，前端据此把它展示在"新密码"字段下方："新密码至少
     需要 8 位。"
   - 网络错误 / 其它未预期的 5xx → 弹窗或全屏页顶部的通用 `alert.danger`："无法连接到服务器，
     请检查网络后重试。"
   - 成功 → `200 {}`。

**客户端状态机**（两个入口共用，"成功"和"退出"的具体表现见下方入口差异）：

| 状态 | 触发条件 | 表现 |
| :--- | :--- | :--- |
| 空态 | 三个字段任一为空 | 提交按钮禁用，无错误提示 |
| 就绪态 | 三个字段均非空 | 提交按钮启用 |
| 提交中 | 已点击提交，等待响应（或本地比对已通过，正在等服务端） | 三个输入框禁用，提交按钮显示 spinner |
| 错误·当前密码不正确 | 响应 `OLD_PASSWORD_INCORRECT` | "当前密码"字段清空、标红、下方错误文案 |
| 错误·新密码过短 | 响应 `INVALID_REQUEST` | "新密码"字段标红、下方错误文案；不清空，方便用户在原基础上修改 |
| 错误·两次不一致 | 本地比对不通过（不发请求） | "确认新密码"字段标红、下方错误文案；不清空 |
| 错误·服务不可用 | 网络错误 / 未知 5xx | 顶部通用 `alert.danger`，三个字段保留原值 |
| 成功 | 响应 `200` | 见下方入口差异 |

**两个入口的差异**：

- **主动改密弹窗**：成功后弹窗内容切换为一条 `alert.success`（"密码已修改，你在其它设备/浏览器
  上的登录已经退出，只保留当前这次登录。"），底部只留一个"好的"按钮，点击关闭弹窗回到文件浏览器
  （不需要刷新页面或重新拉取会话——当前这个会话本来就没被第 1 节的"清理其它会话"影响到）。
  "取消"/右上角"×"在空态/就绪态/错误态下可用，点击直接重置表单并关闭；提交中禁用。
- **强制改密全屏页**：成功后不展示可点击按钮，展示"密码已更新，正在进入系统…"（带 spinner 的自动放行文案），前端把本地 `session.mustChangePassword` 直接置为 `false`（不重新调
  `GET /api/v1/auth/session`），随即正常渲染路由，用户落地到"我的文件"首页。"登出切换账号"链接在
  空态/就绪态/错误态下可用，提交中禁用；点击即走现有登出流程（`POST /api/v1/auth/logout`，这个
  接口不受 `mustChangePassword` 拦截影响，见第 1 节）。

**会话级状态（`mustChangePassword`）**：

- `LoginResult`（登录成功响应）和 `SessionResult`（`GET /api/v1/auth/session`）都新增
  `mustChangePassword: boolean` 字段，前端 `Session`（`App.tsx`）同步加这个字段。
- `App.tsx`：`session.mustChangePassword === true` 时不挂载 `<BrowserRouter>` 的路由树，直接渲染
  强制改密全屏页，和当前"未登录 → 渲染 `LoginPage`"是同一层级的分支，不是某个路由下的子页面。
- **已知不处理的边界情况**：如果用户已经打开一个标签页在正常使用（`mustChangePassword=false`），
  管理员这时才把 TA 的密码重置，这个已打开的标签页不会主动感知变化——下一次它调用任何不在白名单
  内的接口会拿到 `403 PASSWORD_RESET_REQUIRED`，按该页面已有的通用错误展示处理（例如
  `HomeShell` 现有的"文件列表加载失败"提示），不特殊识别这个错误码、不自动跳转到强制改密页。
  这是可接受的已知限制，留给用户下一次刷新页面（届时会话校验会带回最新的 `mustChangePassword`）
  自然解决，本切片不为这个小概率的并发场景单独处理。

## 4. 接口

### `POST /api/v1/auth/change-password`

新增接口。鉴权：需要有效会话（任意登录用户，不要求 `is_admin`），但**不**经过
`requireAuthenticated`——用一个新的、不做 `mustChangePassword` 拦截的辅助函数
`requireAnySession`（放在 `auth_handlers.go`，逻辑等同于本切片改动前的 `requireAuthenticated`：
校验 Cookie 对应的会话有效即可），否则会自锁：账号一旦需要改密，就永远调不通这个把它解锁的
接口。

请求：

```json
{ "currentPassword": "••••••••", "newPassword": "••••••••••" }
```

成功响应：`200 {}`。服务端在同一个事务里：校验 `currentPassword`、写入新的 `password_hash`、
把 `must_change_password` 置 `FALSE`、删除该用户在 `sessions` 表里除当前这一行以外的所有行
（第 1 节已确认的"改密后清理其它会话"）。

失败响应：

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `currentPassword`/`newPassword` 去除空值校验后为空（服务端独立校验，不依赖前端就绪态），或 `newPassword` 短于 8 位（复用 04-admin-console 创建用户时同一条"密码至少 8 位"规则和错误码——见下方"复用的理由"） |
| 400 | `OLD_PASSWORD_INCORRECT` | `currentPassword` 与当前 `password_hash` 不匹配（新增错误码，专属这一个接口） |
| 401 | `NOT_AUTHENTICATED` | 没有有效会话，和其它受保护接口一致 |
| 500 | `INTERNAL_ERROR` | 数据库等意外故障 |

**复用 `INVALID_REQUEST` 而不是新建一个"密码过短"专属码的理由**：到达这个接口时，前端已经保证
三个字段非空（§3 就绪态），所以服务端在这里只可能因为"改完之后小于 8 位"这一种原因触发
`INVALID_REQUEST`（空值这条路径理论上只会在绕过前端直接调接口时触发，属于同一个码本来就该覆盖
的"请求不合法"范畴）；前端据此把收到的 `INVALID_REQUEST` 展示在"新密码"字段下方。

**不做的事（已确认，避免过度设计）**：这个接口不做失败次数锁定——`Login` 的锁定机制是为了防止
没有任何凭据的人在线暴力猜密码；而这里发起请求的前提是已经有一个有效会话，锁定只会误伤真正的
账号主人，拿到会话的攻击者也不会在意被锁，起不到防御作用，所以不引入。

### `POST /api/v1/auth/login`、`GET /api/v1/auth/session`（在原有基础上修改）

- 登录：`must_change_password=TRUE` 不再提前返回 `403 PASSWORD_RESET_REQUIRED`——正常走完锁定/
  停用判断后签发会话，成功响应体新增 `mustChangePassword` 字段：

  ```json
  { "isAdmin": false, "isSuperAdmin": false, "mustChangePassword": true }
  ```

  `docs/slices/01-login.md` §5 原有的"`403 PASSWORD_RESET_REQUIRED`：凭据正确但
  `must_change_password=true`"这一行失败响应，从登录接口的行为里移除（登录不再因为这个原因
  失败）；`PASSWORD_RESET_REQUIRED` 这个错误码本身保留，含义转移到下面的"受保护接口的强制改密
  拦截"。
- 会话校验成功响应体同样新增这个字段：

  ```json
  { "username": "alice", "isAdmin": false, "isSuperAdmin": false, "mustChangePassword": true }
  ```

### 受保护接口的强制改密拦截（`requireAuthenticated`/`requireAdmin` 内部改动，不是新接口）

`requireAuthenticated`（`file_handlers.go`）和 `requireAdmin`/`requireAdminIdentity`/
`requireSuperAdmin`（`admin_handlers.go`）在 `CheckSession` 成功之后新增一步：若
`result.MustChangePassword == true`，直接返回 `403 PASSWORD_RESET_REQUIRED`（错误信封
`message` 用"该账号需要先修改密码后才能继续"），不再往下走各自原有的鉴权判断。受影响范围是
`/api/v1/files/*` 和 `/api/v1/admin/*` 这两组已有接口的全部现有路径，本切片不新增/不修改它们各自
的请求/响应结构。`POST /api/v1/auth/change-password`、`POST /api/v1/auth/logout`、
`GET /api/v1/auth/session` 不经过这两个函数（各自直接读 Cookie 校验），天然不受这条新增判断
影响，不需要额外的白名单列表。

## 5. 数据

**不新增表、不新增字段、不加 Migration。** 本切片只读写 `users`/`sessions` 两张已确认表里已经
存在的列（`0001_users.up.sql`/`0003_sessions.up.sql`，见 `docs/slices/01-login.md` §6）：

- `users.password_hash`：`ChangePassword` 先 `SELECT password_hash FROM users WHERE id = ?
  FOR UPDATE`（`FOR UPDATE` 和 `Login` 的加锁读一致，防止同一账号并发改密时互相覆盖），
  `bcrypt.CompareHashAndPassword` 校验 `currentPassword`，通过后 `UPDATE users SET
  password_hash = ?, must_change_password = FALSE, updated_at = ? WHERE id = ?`。
- `users.must_change_password`：只写不读——不需要先判断它当前是 `TRUE` 还是 `FALSE` 再决定要不要
  改（主动改密时它本来就是 `FALSE`，强制改密时是 `TRUE`），改密成功后统一置 `FALSE`，两种入口
  用同一条 `UPDATE` 语句，不分支。`CheckSession` 的 `SELECT` 新增读这一列（在原有
  `id, username, is_admin, expires_at` 基础上加 `must_change_password`），填进
  `SessionResult.MustChangePassword`；`Login` 已经在读这一列（既有代码），不需要改 `SELECT`
  语句本身，只是不再让它提前 return。
- `sessions`：改密成功的同一个事务里执行 `DELETE FROM sessions WHERE user_id = ? AND
  token_hash != ?`（当前这次请求用的 `token_hash` 排除在外），复用已有表结构和索引
  （`idx_sessions_user_id`），不需要新列。

`docs/SCHEMA.md` 里超出以上范围的草稿字段（如果有）不在本切片范围内。
