# ZoneVault HTTP API

本文件记录**当前事实**:已验收切片实际实现的 HTTP 接口。随切片增长,不预先写全,也不收录尚未
确认的接口。前后端共同遵守本文件描述的契约。

## 1. 通用约定

- 所有接口路径以 `/api/v1/` 为前缀。
- 请求体和响应体一律 JSON,`Content-Type: application/json; charset=utf-8`。
- 失败响应统一走同一个错误信封:

  ```json
  { "error": { "code": "INVALID_CREDENTIALS", "message": "用户名或密码不正确" } }
  ```

  `code` 是稳定的 ASCII 值,前端按 `code` 分支处理;`message` 是人类可读文案,仅作兜底展示。
  部分错误在 `error` 对象里附加额外字段(例如 `ACCOUNT_LOCKED` 附 `lockedUntil`)。
- 认证方式是单一 Session Cookie(`zv_session`),`HttpOnly; Secure; SameSite=Lax`;`GET
  /api/v1/auth/session`(见 §3)可以校验这个 Cookie 当前是否能定位到未过期会话。
- 请求体大小上限 4096 字节,超出的请求按格式错误处理。

## 2. `POST /api/v1/auth/login`

切片 [01-login](slices/01-login.md)、[02-home-shell](slices/02-home-shell.md)。

请求:

```json
{ "username": "admin", "password": "••••••••" }
```

成功响应:`200 { "isAdmin": true }`(`isAdmin` 对应 `users.is_admin`,决定 Web 端是否展示
"后台管理"入口,见 [02-home-shell.md](slices/02-home-shell.md)),同时下发:

| Cookie | 属性 |
| :--- | :--- |
| `zv_session` | `HttpOnly; Secure; SameSite=Lax; Path=/; Max-Age=43200`(12 小时,不支持刷新) |

失败响应:

| HTTP 状态 | `error.code` | 触发条件 | `error` 附加字段 |
| :--- | :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | 用户名或密码去首尾空白后为空,或请求体不是合法 JSON | — |
| 401 | `INVALID_CREDENTIALS` | 用户名不存在,或密码不匹配(且未触发本次锁定) | — |
| 401 | `ACCOUNT_LOCKED` | 账号处于锁定期,或本次失败恰好使连续失败次数达到 5 | `lockedUntil`(ISO 8601 UTC) |
| 403 | `ACCOUNT_DISABLED` | 账号 `state=DISABLED` | — |
| 403 | `PASSWORD_RESET_REQUIRED` | 凭据正确但账号待改密 | — |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 | — |

不存在的用户名和密码错误返回同一个 `INVALID_CREDENTIALS`,不区分,防止用户名枚举。
`username` 按原样字节精确匹配(不做大小写折叠或 Unicode 规范化)。锁定策略、失败计数重置规则
见 [01-login.md §4](slices/01-login.md#4-字段与状态)。

## 3. `GET /api/v1/auth/session`

切片 [03-session-restore](slices/03-session-restore.md)。无请求体、无查询参数,身份完全来自
`zv_session` Cookie。

用于前端刷新页面后无感恢复登录态:纯只读校验,不刷新/延长会话过期时间,不检查
`users.state`/`must_change_password`(见 [03-session-restore.md §5](slices/03-session-restore.md)
"不做的事")。

成功响应:`200 { "username": "admin", "isAdmin": true }`——比登录成功响应多一个 `username`
字段(登录时前端已经有表单输入的用户名,这个接口是刷新场景下前端唯一能拿到用户名的地方)。

失败响应:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未带 `zv_session` Cookie,或 Cookie 对应的会话不存在/已过期 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

## 4. `POST /api/v1/auth/logout`

切片 [01-login](slices/01-login.md)。无请求体。

删除 Cookie 对应的会话记录(若存在),下发已过期的 `zv_session` Cookie。成功统一返回 `200 {}`,
不区分"本来就没有会话"和"正常登出"。

失败响应:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |
