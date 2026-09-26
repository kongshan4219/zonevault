# 6. 设备发现与登记接口(`/api/v1/admin/devices/*`)

切片 [06-device-discovery](../slices/06-device-discovery.md)。前缀 `/api/v1/admin/devices`,
和 §5 一样在 §1 的会话校验之外,额外要求 `users.is_admin = TRUE`。设备资源用 `id`
(UUID 字符串)定位。

每个接口都可能返回下面两种鉴权失败,以下各节不再重复列出:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未带 `zv_session` Cookie,或会话不存在/已过期(判断逻辑同 §3) |
| 403 | `ACCOUNT_DISABLED` | 会话有效但账号 `state=DISABLED`(判断逻辑同 §3,切片 38) |
| 403 | `FORBIDDEN` | 会话有效但 `users.is_admin = FALSE` |

- [6.1 `GET /api/v1/admin/devices/scan`](06-devices/01.md)
- [6.2 `GET /api/v1/admin/devices/probe`](06-devices/02.md)
- [6.3 `GET /api/v1/admin/devices`](06-devices/03.md)
- [6.4 `POST /api/v1/admin/devices`(登记)](06-devices/04.md)
- [6.5 `GET /api/v1/admin/devices/{id}`](06-devices/05.md)
- [6.6 `DELETE /api/v1/admin/devices/{id}`(取消登记)](06-devices/06.md)
- [6.7 `POST /api/v1/admin/devices/{id}/format`(格式化)](06-devices/07.md)

[返回 HTTP API 目录](../HTTP_API.md)
