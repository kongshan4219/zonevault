# 切片 38：停用账号阻断已有会话

状态：验收通过，已合并 `main`（`e782f8a`）。
分支：`feature/slice-38-disabled-account-session-revocation`。

## 0. 背景

[03-session-restore.md §5 决策 4](03-session-restore.md) 当时明确记录过一个已知缺口：
`GET /api/v1/auth/session`（以及后来复用同一次查询的 `requireAuthenticated`/
`requireAdmin` 系列鉴权辅助函数）只校验会话是否存在、未过期，不检查 `users.state`。
管理员在后台把一个用户禁用后，这个用户如果当时已经登录，现有会话在自然过期（12 小时）
前一直有效，禁用操作对他不产生实际效果。当时的结论是"留给需要这个能力时的后续切片"。

2026-09-10，用户明确要求现在补上这个缺口，并直接给出了方案：在校验 Cookie 时增加一步
读取用户状态，用户处于停用态时鉴权直接失败。

## 1. 可行性

### 1.1 解决的问题

管理员禁用一个账号，应该立刻让这个账号不能继续使用系统——不只是不能再登录。

### 1.2 项目边界

不新增表、不新增字段、不新增 HTTP 接口，只改一处已有的内部校验逻辑，不触及第 1 节
项目边界的任何一条。

### 1.3 方案

`internal/auth.Service.CheckSession` 是全站唯一的会话校验入口——`GET /api/v1/
auth/session`、`requireAuthenticated`、`requireAdmin`、`requireAdminIdentity`、
`requireSuperAdmin`、`requireAnySession` 六个调用点全部经过这一个函数（见
`internal/httpapi/*_handlers.go`）。在这里的查询里把 `users.state` 一起读出来，
非 `ACTIVE` 时返回既有的 `CodeAccountDisabled`（登录路径已经在用的同一个错误码，
不新增错误码），单点改动即覆盖全部受保护接口，不需要逐个 handler 改。

HTTP 层 `mapSessionError` 补一个 `case auth.CodeAccountDisabled`，映射到
`403 ACCOUNT_DISABLED`，文案复用登录失败时的同一句"该账号已被停用，请联系管理员
重新开通"。

不做的事：不主动删除被禁用用户的 `sessions` 行（不需要——下一次带这个 Cookie 的请求
会被 `CheckSession` 拦下来，效果一致，且保留 `CheckSession` 是纯只读校验的既有约定，
不产生"顺手删除别的表的行"这种超出职责范围的副作用）；不新增"实时推送登出"能力
（用户没有要求，属于产品范围外的更大改动）。

## 2. 原型

无 UI 变化——被禁用用户下一次发起任意请求时会收到既有的 `403 ACCOUNT_DISABLED`
错误信封，前端已有的错误处理（比如触发跳转登录页）不需要新增分支即可覆盖这个新
场景，和 [17-deep-gc.md §2](17-deep-gc.md) 同样跳过独立的 `/design` 阶段。

## 3. 字段与状态

不新增字段。`SessionResult` 不新增导出字段——`state` 只在 `CheckSession` 内部用来
判分支，调用方不需要知道具体状态值，拿到错误码已经足够。

## 4. 接口

不新增接口。行为变化：`GET /api/v1/auth/session`，以及所有经过
`requireAuthenticated`/`requireAdmin`/`requireAdminIdentity`/`requireSuperAdmin`/
`requireAnySession` 的既有接口，在会话对应的用户当前 `state=DISABLED` 时，
一律返回 `403 { "error": { "code": "ACCOUNT_DISABLED" } }`，不再返回原本的
`200`/其它错误。这条错误码此前只出现在登录接口的失败响应里，回写文档时需要在
`docs/HTTP_API.md` 里补上"会话校验/受保护接口同样适用"的说明。

## 5. 数据

不新增表、不新增字段、不新增迁移。只是在 `CheckSession` 已有的 `SELECT` 里多选一列
`u.state`，读的仍是 [01-login.md §6](01-login.md) 已确认的 `users` 表。

## 6. 实现与验收

### 实现

- `internal/auth/auth.go`：`CheckSession` 的 `SELECT` 增加 `u.state`，扫描后非
  `StateActive` 时返回 `&LoginError{Code: CodeAccountDisabled}`。
- `internal/httpapi/auth_handlers.go`：`mapSessionError` 增加
  `case auth.CodeAccountDisabled` 分支，`403` + 复用 `mapLoginError` 同款文案。

### 验收标准

- 已登录用户被管理员禁用后，下一次任意受保护接口请求（不限于 `GET /api/v1/
  auth/session`）立刻返回 `403 ACCOUNT_DISABLED`，前端表现为跳回登录页。
- 未被禁用的正常会话行为不变（回归）。
- 会话不存在/已过期的既有 `401 NOT_AUTHENTICATED` 行为不变（回归）。
- `sessions` 表的行不因为这次校验被删除——纯只读校验的既有约定不变。
