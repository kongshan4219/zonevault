# 切片 12：管理员解锁

状态：实现完成，待用户黑盒验收
分支：`feature/slice-12-admin-unlock`

## 1. 可行性

**解决的问题。** 账号连续登录失败 5 次会自动锁定 15 分钟（[01-login.md §4](01-login.md)）。
切片 04 设计用户管理页时明确把「解锁」这个人工操作排除在外：「本轮不做（2026-08-28，用户
确认）……解锁是一个新能力，留给真有需求时的后续切片」（[04-admin-console.md §3 决策
6](04-admin-console.md)）。目前锁定账号只能干等 15 分钟自动解除，管理员没有任何立即恢复的
手段——误触发锁定（账号自己打错密码）或需要立即恢复业务访问时，这是一个真实的可用性缺口，
现在补上。

**项目边界。** 复用既有 `/api/v1/admin/*` 分组和用户管理页，不引入新技术栈、新管理入口、
不改变核心技术选型，符合 AGENTS.md §1。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 是否新走一轮 `/design` 原型 | **不需要**（2026-08-31，用户确认）——参照切片 05 先例（同样是给已确认表格加一个操作列按钮，"不需要新走一轮 `/design` 原型"），直接复用用户管理页已确认的操作列按钮/`.footnote` 视觉语言，本节 §2 即交互确认记录 | 新走原型：这是最小的一个按钮，复用风险低，走全套原型属于过度流程 |
| 2 | 解锁清哪些字段 | 同时清 `locked_until = NULL` **且** `failed_login_count = 0`（2026-08-31，用户确认）——和账号自然到期后的既有行为完全一致（`internal/auth/auth.go` 现有逻辑：锁定过期后下一次登录尝试处理前会先把两个字段一起清零，"相当于重新获得完整 5 次机会"，见 [01-login.md §4](01-login.md)） | 只清 `locked_until`，保留 `failed_login_count`：保留计数会导致解锁后只要再错一次就可能立即重新触发锁定，用户体感上不算"真正解锁"，和自然到期的心智不一致 |
| 3 | 是否对齐切片 05 的管辖权规则 | **对齐**（2026-08-31，用户确认）：目标账号 `is_admin = TRUE` 且发起者既不是目标本人、也不是唯一超级管理员 `admin` 时，拒绝（`CANNOT_MODIFY_SUPER_ADMIN` / `CANNOT_MODIFY_ADMIN`，规则复用 [05-super-admin-protection.md §1 决策 2 的修订](05-super-admin-protection.md)）；目标是普通用户不受限制 | 解锁不受管辖权规则限制（任何管理员可解锁任何账号）：会破坏切片 05 刚建立的"管理员之间互不管辖"一致性；对齐后唯一的已知代价（见下方说明）已经有现成兜底，不值得为一个操作破例 |
| 4 | 接口幂等性 | `POST /api/v1/admin/users/{id}/unlock`，无请求体，成功 `200 {}`；目标账号当前未锁定时同样返回成功（幂等空操作），不额外报错（2026-08-31，用户确认）——和现有 `disable`/`enable` 对"已是目标状态"的宽松处理一致 | 未锁定时报错：徒增一个新错误码，前端本来就只在锁定行渲染按钮，防御价值低 |

**决策 3 的一个澄清（自己解锁自己）：** 目标账号等于发起者本人时**不**走决策 3 的管辖权判断，
直接放行——对齐 `ResetUserPassword` 现有先例（自己给自己重置密码不受管辖权限制）。这不只是
理论场景：锁定只挡"新的登录尝试"，不会使已建立的会话失效；如果 `admin` 本人当前持有一个仍然
有效的会话（例如另一个标签页/浏览器早于被暴力破解锁定之前就已登录），它是可以在这个会话里把
自己解锁的。真正无解的情况收窄为"`admin` 完全没有任何有效会话时被锁"，此时确实只能等 15
分钟自然过期——这是既有兜底，本切片不新增 CLI 逃生通道。

**结论：做。**

## 2. 交互（复用已确认模式，本节即原型交互确认记录）

用户管理页表格（`web-ui/src/UserManagementPage.tsx`）操作列新增「解锁」按钮：

- **只在"锁定中"状态行渲染**（`u.locked === true`），其它状态行不出现这个按钮——这是内容
  相关性的展示条件，不是权限禁用。
- **权限判断复用已有的 `disabledForAdminTarget` 表达式**（`u.isAdmin && !isSelf &&
  !viewerIsSuperAdmin`，见 [05-super-admin-protection.md](05-super-admin-protection.md) 实现），
  命中时按钮渲染为禁用态并带 `title={ADMIN_TARGET_HINT}`，和"停用"/"重置密码"当前的处理
  方式完全一致；未命中时可点击。
- **不加二次确认弹窗**，点击直接调用接口——解锁是恢复性、良性操作，参照现有"启用"（同样
  没有确认弹窗）而不是"停用"/"重置密码"（有确认弹窗，因为它们更不可逆）的先例。成功后该行
  从"锁定中"状态消失，回到"正常"或"已停用"（两个维度独立展示的既有逻辑，[04-admin-console.md
  §4.2](04-admin-console.md)），失败复用页面级 `.alert`（沿用列表加载失败同款结构）。
- 页面底部 `.footnote` 说明文字（"连续登录失败 5 次自动锁定 15 分钟，到期自动解除，本轮不
  提供人工解锁"）需要同步更新，去掉"本轮不提供人工解锁"，改为说明管理员可直接解锁、解锁会
  同时清零失败次数。

## 3. 字段与状态

不新增客户端状态。行级 `locked` 派生字段（[04-admin-console.md §4.2](04-admin-console.md)）
不变，解锁只是让下一次同一份数据刷新时这个派生值变为 `false`。

## 4. 接口

新增 `POST /api/v1/admin/users/{id}/unlock`，前缀延续 [HTTP_API.md §5](../HTTP_API.md) 已确认
的 `/api/v1/admin/` 分组约定，鉴权同组内其它用户管理接口（`requireAdmin`：401
`NOT_AUTHENTICATED`/403 `FORBIDDEN`）。无请求体，成功 `200 {}`。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `CANNOT_MODIFY_SUPER_ADMIN` | 目标是唯一超级管理员 `admin`，且发起者不是它自己 |
| 400 | `CANNOT_MODIFY_ADMIN` | 目标是其它管理员账号，且发起者既不是目标本人也不是 `admin` |
| 404 | `USER_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

没有 `CANNOT_MODIFY_SELF`——和 `reset-password` 一样，对自己解锁不受限制（见 §1 决策 3 的
澄清）。错误码复用 `internal/auth` 已有常量，`mapAdminError` 已经覆盖这两个新触发路径的
文案，不需要新增映射。

## 5. 数据

零 schema 改动，复用 [SCHEMA.md §3.2](../SCHEMA.md) 已确认的 `users` 表现有列
（`locked_until`/`failed_login_count`/`updated_at`），不新增列、不新增表、不写 migration
文件。

```sql
UPDATE users SET failed_login_count = 0, locked_until = NULL, updated_at = ? WHERE id = ?
```

行不存在（0 行受影响）映射为 `404 USER_NOT_FOUND`，复用 `internal/auth/admin.go` 已有的
`checkRowsAffected` 辅助函数（和 `SetUserEnabled`/`SetUserRole` 同一套判断）。

新增 `internal/auth/admin.go` 的 `UnlockUser(ctx, actingUserID, targetID)`，结构对齐
`ResetUserPassword`：`targetID != actingUserID` 时先走 `checkAdminAuthorityByID`，其余不变。
新增 `internal/httpapi/admin_handlers.go` 的 `handleUnlockUser`，在
`internal/httpapi/server.go` 注册路由 `POST /api/v1/admin/users/{id}/unlock`。

前端 `web-ui/src/api.ts` 新增 `unlockUser(id)`，结构对齐 `setUserEnabled`；
`UserManagementPage.tsx` 按 §2 加操作列按钮和 `.footnote` 文案更新。

## 6. 验收标准（实现阶段的验收标准草案，实现完成后如有偏差以实际提交为准）

1. `POST /api/v1/admin/users/{id}/unlock`：未带会话 → `401 NOT_AUTHENTICATED`；带会话但非
   管理员 → `403 FORBIDDEN`。
2. 正常解锁：目标账号 `locked_until` 变 `NULL`、`failed_login_count` 变 `0`；用该账号原本
   因锁定被拒的凭据（假设密码本身正确）随即能重新登录成功。
3. 目标是唯一超级管理员 `admin` 且发起者不是它自己 → `400 CANNOT_MODIFY_SUPER_ADMIN`；
   `admin` 对自己发起解锁 → 成功（不受限制）。
4. 目标是其它管理员账号且发起者既不是目标本人也不是 `admin` → `400 CANNOT_MODIFY_ADMIN`；
   `admin` 对其它管理员解锁 → 成功。
5. `{id}` 不存在 → `404 USER_NOT_FOUND`。
6. 目标账号当前未锁定时调用解锁接口 → 仍返回 `200`（幂等空操作），不报错。
7. 黑盒：用户管理页"锁定中"行出现「解锁」按钮，点击后无需二次确认直接生效，行状态实时变回
   "正常"；管辖权保护命中时按钮禁用态 + 提示文案，和"停用"/"重置密码"按钮一致。
8. `npm --prefix web-ui run build` 通过；真实构建产物截图确认解锁按钮的正常态/权限禁用态
   与本文档 §2 描述一致。

**自验证记录（2026-08-31）：**

1–6 由 Go 测试覆盖新增代码：`internal/auth/admin_test.go` 新增 6 个用例
（`TestUnlockUserClearsLockedUntilAndFailedCount`、`TestUnlockUserUnknownIDIsNotFound`、
`TestUnlockUserIsIdempotentWhenNotLocked`、`TestUnlockUserCannotTargetSuperAdminByOtherAdmin`、
`TestUnlockUserSuperAdminCanUnlockSelf`、`TestUnlockUserAdminsCannotUnlockEachOther`）、
`internal/httpapi/admin_handlers_test.go` 新增 6 个用例（含一条端到端登录回归：解锁前用正确
密码登录仍被 `ACCOUNT_LOCKED` 拒绝，解锁后同一密码登录成功；另有一条模拟"`admin` 用早于被
并发锁定前就已建立的会话给自己解锁"的场景，验证 §1 决策 3 澄清里的推理），并把新路由纳入
`TestAdminRoutesAreRegisteredOnTheRealMux`（真实 `ServeMux`，不是直接调用 handler）。全部针对
`config.json` 配置的真实 MySQL、`zvtest_` 前缀隔离表运行通过；`go vet ./...`、`env
GOCACHE=/tmp/zonevault-go-build-cache go test ./...` 全量无回归（11 个包全部通过）。

7、8 用真实构建产物验证：`npm --prefix web-ui run build` 产出真实 `internal/webui/dist`（已
提交）；用一个临时的、不进入提交的 Go 程序起一个真实绑定 `httpapi`+`webui` 的服务，`zvtest_
verify12_` 前缀表和四个合成账号（`admin`、`second-admin`、一个锁定中的普通用户、一个锁定中
的其它管理员），服务端直接调用真实 `Login` 换取 `zv_session` Cookie（同源 Set-Cookie，不是
伪造），无头 Chrome 加载真实构建产物截图：

- 以 `second-admin`（非唯一超级管理员）身份查看列表：两行"锁定中"账号都出现「解锁」按钮，
  普通用户那行按钮可点击，另一个管理员那行按钮渲染为禁用态 + `title` 提示，和同一行的
  "停用"/"重置密码"/"取消管理员"按钮状态一致，与本文档 §2 描述完全吻合。
- 直接用 `second-admin` 的会话对普通用户那个 `{id}` 发 `POST .../unlock`，返回 `200`；对另一
  个管理员的 `{id}` 发同样的请求，返回 `400 CANNOT_MODIFY_ADMIN`（和按钮禁用态呈现的限制
  一致）；换 `admin` 的会话对该管理员解锁，返回 `200`。
- 用 `admin` 身份重新截图：两行账号都变回"正常"，`锁定中` 标签和「解锁」按钮消失。

验证完成后已删除临时验证程序（`cmd/verify12`，未提交）、构建产物（`build/verify12`）、截图
和 Chrome profile；额外发现并清理了几张与本切片无关、此前测试运行残留的 `zvtest_<pid>_<seq>_`
前缀表（不是本切片新产生的残留，一并顺手清掉）。`config.json` 配置的正式 `users` 表全程未被
写入(验证前后行数一致，4 行)。

**未覆盖**：黑盒验收标准 7、8 本身仍然是用户视角的最终确认——AI 用的是自己新建的临时账号，
不是用户自己在真实浏览器里实际操作；真实设备、`zonefs`、生产配置和 `config.json` 配置的正式
数据库全程未被写入。
