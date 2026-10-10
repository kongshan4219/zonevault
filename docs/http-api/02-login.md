# 2. `POST /api/v1/auth/login`

切片 [01-login](../slices/01-login.md)、[02-home-shell](../slices/02-home-shell.md)、
[19-web-change-password](../slices/19-web-change-password.md)。

请求:

```json
{ "username": "admin", "password": "••••••••" }
```

密码不裁剪首尾空白，与新建用户、主动及强制改密保持同一字节语义；纯空白密码也按原值比较。
登录不额外施加新密码长度要求，保留历史密码认证。

成功响应:`200 { "isAdmin": true, "isSuperAdmin": false, "mustChangePassword": false }`
(`isAdmin` 对应 `users.is_admin`,决定 Web 端是否展示"后台管理"入口,见
[02-home-shell.md](../slices/02-home-shell.md);`isSuperAdmin` 是
`username == "admin"`,唯一超级管理员专属能力的判断依据,见
[07-device-format.md §1](../slices/07-device-format.md);`mustChangePassword` 对应
`users.must_change_password`,为 `true` 时前端强制跳转到改密页,见
[19-web-change-password.md §1](../slices/19-web-change-password.md)),同时下发:

| Cookie | 属性 |
| :--- | :--- |
| `zv_session` | `HttpOnly; SameSite=Lax; Path=/; Max-Age=43200`（12 小时，不支持刷新；`Secure` 见下文） |

Cookie 传输策略（切片 30）：`config.json` 的 `cookie_secure` 缺省或
`false` 时支持普通 HTTP；显式 `true` 或 Go 收到直接 TLS 请求时附加 `Secure`。
登录和退出清除 Cookie 使用相同策略，不根据 `X-Forwarded-Proto` 判断。
Nginx HTTPS 部署须设为 `true`；HTTP 开发须设为 `false`。

`users.must_change_password=TRUE` **不影响能否登录**——正常签发会话,只是响应体里
`mustChangePassword` 为 `true`(切片 19 之前这里会返回 `403 PASSWORD_RESET_REQUIRED`
且不发会话;这个旧行为已废弃,见下方失败响应表和 §12)。

失败响应:

| HTTP 状态 | `error.code` | 触发条件 | `error` 附加字段 |
| :--- | :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | 用户名去首尾空白后为空或密码为空字符串,或请求体不是合法 JSON | — |
| 401 | `INVALID_CREDENTIALS` | 用户名不存在,或密码不匹配(且未触发本次锁定) | — |
| 401 | `ACCOUNT_LOCKED` | 账号处于锁定期,或本次失败恰好使连续失败次数达到 5 | `lockedUntil`(ISO 8601 UTC) |
| 403 | `ACCOUNT_DISABLED` | 账号 `state=DISABLED` | — |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 | — |

不存在的用户名和密码错误返回同一个 `INVALID_CREDENTIALS`,不区分,防止用户名枚举。
`username` 去首尾空白后按字节精确匹配(不做大小写折叠或 Unicode 规范化)。锁定策略、失败计数重置规则
见 [01-login.md §4](../slices/01-login.md#4-字段与状态)。

[返回HTTP API 目录](../HTTP_API.md)
