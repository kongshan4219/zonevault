# 切片 38：停用账号阻断已有会话

状态：验收通过，已合并 `main`。

账号禁用后，已有会话的下一次请求也被阻断；校验不主动删除会话行。

## 0. 背景

账号禁用必须让已有 Cookie 的下一次业务请求也被阻断，不能只禁止重新登录。

## 1. 设计依据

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

不新增独立原型；沿用相关页面。设计产物与维护约定见[原型说明](../prototypes/README.md)。


## 3. 字段与状态

不新增字段。`SessionResult` 不新增导出字段——`state` 只在 `CheckSession` 内部用来
判分支，调用方不需要知道具体状态值，拿到错误码已经足够。


## 4. 接口

当前接口契约：[3. `GET /api/v1/auth/session`](../http-api/03-session.md)、[5. 后台管理接口(`/api/v1/admin/*`)](../http-api/05-admin-users.md)。


## 5. 数据

当前表结构：[`users`](../schema/users.md)、[`sessions`](../schema/sessions.md)。迁移约定见[结构变更](../schema/changes.md)。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
