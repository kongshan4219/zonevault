# 3. `GET /api/v1/auth/session`

切片 [03-session-restore](../slices/03-session-restore.md)、
[19-web-change-password](../slices/19-web-change-password.md)。无请求体、无查询参数,身份完全
来自 `zv_session` Cookie。

用于前端刷新页面后无感恢复登录态:纯只读校验,不刷新/延长会话过期时间。切片 38
([38-disabled-account-session-revocation](../slices/38-disabled-account-session-revocation.md))
起会检查 `users.state`,账号处于 `DISABLED` 时返回 `403 ACCOUNT_DISABLED`——这个检查在
`auth.Service.CheckSession` 内部完成,是全站唯一的会话校验入口,§5/§6/§7(以及经由 §7 同一档
的 §13/§14/§17)和 §12 的 `requireAnySession` 全部经过这里,一处修改即覆盖,不是本接口
独有的行为。
切片 19 起额外读取 `users.must_change_password` 并原样下发(仍然是只读,不做拦截判断——
拦截发生在 §5/§7 的受保护接口,见 §12)。

成功响应:
`200 { "username": "admin", "isAdmin": true, "isSuperAdmin": true, "mustChangePassword": false }`
——比登录成功响应多一个 `username` 字段(登录时前端已经有表单输入的用户名,这个接口是刷新
场景下前端唯一能拿到用户名的地方)。`isSuperAdmin`/`mustChangePassword` 含义同 §2。

失败响应:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未带 `zv_session` Cookie,或 Cookie 对应的会话不存在/已过期 |
| 403 | `ACCOUNT_DISABLED` | Cookie 对应会话有效,但账号 `state=DISABLED`(切片 38) |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

[返回HTTP API 目录](../HTTP_API.md)
