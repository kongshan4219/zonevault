# 12. `POST /api/v1/auth/change-password`

切片 [19-web-change-password](../slices/19-web-change-password.md)。修复"管理员用 §5.5
重置密码后,该账号因为 `must_change_password=TRUE` 永久登不进 Web"的死锁(旧行为:登录阶段
直接 403,见 §2 的历史说明),同时提供自助改密入口。

鉴权只要求会话有效(不要求 `is_admin`,也**不**做下面提到的强制改密拦截)——账号本身处于
"待改密"状态时必须还能调通这一个接口,否则永远解不开。这里说的"不做强制改密拦截"只是
不在 `requireAnySession` 之外额外加一层判断;`requireAnySession` 本身仍然调用和 §3/§5/
§7 同一个 `CheckSession`,账号 `state=DISABLED` 时同样会在会话校验这一步就被拒绝
(切片 38),不存在"账号已停用还能靠改密接口继续用"的例外。

请求:

```json
{ "currentPassword": "••••••••", "newPassword": "••••••••••" }
```

成功响应 `200 {}`。服务端在同一个事务里:校验 `currentPassword` 匹配当前
`users.password_hash`、写入新的 `password_hash`、把 `must_change_password` 置 `FALSE`、
`DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`(清理该账号在其它设备/浏览器上
的登录,只保留这次改密请求所用的会话)。

失败响应:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `currentPassword` 为空,或 `newPassword` 短于 8 位(和 §5.2 创建用户同一条密码策略) |
| 400 | `OLD_PASSWORD_INCORRECT` | `currentPassword` 与当前密码不匹配 |
| 401 | `NOT_AUTHENTICATED` | 未登录/会话失效 |
| 403 | `ACCOUNT_DISABLED` | 会话有效但账号 `state=DISABLED`(判断逻辑同 §3,切片 38) |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

不做失败次数锁定:发起请求的前提是已经持有有效会话,锁定只会误伤账号本人,拦不住已经拿到
会话的攻击者。

**受保护接口的强制改密拦截(§5/§7 的既有改动,不是新接口)**:`requireAuthenticated`
(§7)和 `requireAdmin`/`requireAdminIdentity`/`requireSuperAdmin`(§5)在会话校验通过之后
新增一步——若该会话对应账号 `must_change_password=TRUE`,直接 `403
PASSWORD_RESET_REQUIRED`("该账号需要先修改密码后才能继续"),不再往下走各自原有的鉴权
判断。`/api/v1/files/*`(§7)和 `/api/v1/admin/*`(§5、§6、§8–§11)的全部现有路径受此影响;
本接口、§4 登出、§3 会话校验不经过这两组辅助函数,不受影响。

[返回HTTP API 目录](../HTTP_API.md)
