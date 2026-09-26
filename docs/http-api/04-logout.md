# 4. `POST /api/v1/auth/logout`

切片 [01-login](../slices/01-login.md)。无请求体。

删除 Cookie 对应的会话记录(若存在),下发已过期的 `zv_session` Cookie。成功统一返回 `200 {}`,
不区分"本来就没有会话"和"正常登出"。

失败响应:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

[返回HTTP API 目录](../HTTP_API.md)
