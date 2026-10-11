# 5. 后台管理接口(`/api/v1/admin/*`)

创建用户、启停、角色、重置密码、解锁在同一 IMMEDIATE 写事务内复核发起者当前角色、
ACTIVE 状态和强制改密标志，再检查目标权限并写入。发起者在会话查询后被撤权、停用或要求改密，
分别沿用 `403 FORBIDDEN`、`403 ACCOUNT_DISABLED`、`403 PASSWORD_RESET_REQUIRED`；已不存在时
返回 `401 NOT_AUTHENTICATED`。并发角色提升不能被旧授权结果覆盖。保护规则及错误码不变，详见[切片 05](../slices/05-super-admin-protection.md)。


切片 [04-admin-console](../slices/04-admin-console.md)。这组接口在 §1 的会话校验之外,额外要求
`users.is_admin = TRUE`;用户资源用 `users.id`(UUID 字符串)定位,不用 `username`(`username`
允许任意 Unicode,不适合塞进 URL 路径)。

每个接口都可能返回下面两种鉴权失败,以下各节不再重复列出:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未带 `zv_session` Cookie,或会话不存在/已过期(判断逻辑同 §3) |
| 403 | `ACCOUNT_DISABLED` | 会话有效但账号 `state=DISABLED`(判断逻辑同 §3,切片 38) |
| 403 | `FORBIDDEN` | 会话有效但 `users.is_admin = FALSE` |

### 5.1 `GET /api/v1/admin/users`

查询参数:`q`(用户名子串,可省略)、`status`(`all`/`active`/`disabled`/`locked`,默认
`all`)、`page`(默认 1)、`pageSize`(默认 20,上限 100)。

成功响应 `200`:

```json
{
  "items": [
    { "id": "01926e42-7c9a-7b21-8f3d-1a2b3c4d5e6f", "username": "admin", "isAdmin": true, "state": "ACTIVE",
      "locked": false, "lockedUntil": null,
      "lastLoginAt": "2026-08-28T01:12:00Z", "createdAt": "2026-08-20T00:00:00Z" }
  ],
  "total": 5
}
```

`locked` 是派生字段(`locked_until` 是否仍在服务端当前时间之后),由服务端算好下发,不是
`state` 的一部分;`state=DISABLED` 和 `locked=true` 是两个独立维度,可以同时成立。

**可见范围**([15-admin-list-scope](../slices/15-admin-list-scope.md)):唯一超级管理员
`admin` 登录时,`items`/`total` 覆盖所有账号;其它管理员(`is_admin=true` 但不是 `admin`)
登录时,`items`/`total` 只包含"自己"这一行和所有 `is_admin=false` 的行——`admin` 本人和
其它管理员账号不会出现在响应里。`q`/`status` 筛选和这条可见范围规则是 `AND` 关系。
`GET /api/v1/admin/overview` 的用户总数/在线/禁用/锁定统计不受这条规则影响,始终是系统
全量口径。

### 5.2 `POST /api/v1/admin/users`(新建用户)

请求:`{ "username": "lucy", "password": "at-least-8-chars", "isAdmin": false, "mustChangePassword": true }`

成功响应:`201`,响应体是新建用户的行(形状同 §5.1 的 `items[]` 元素,不含密码)。

失败响应:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | 用户名去空白后为空,或密码短于 8 位,或请求体不是合法 JSON |
| 400 | `CANNOT_GRANT_ADMIN` | `isAdmin=true`,且发起者不是唯一超级管理员 `admin`(切片 [05-super-admin-protection](../slices/05-super-admin-protection.md);授予管理员权限只有 `admin` 能做) |
| 409 | `USERNAME_TAKEN` | 用户名已存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### 5.3 `POST /api/v1/admin/users/{id}/disable`、`POST /api/v1/admin/users/{id}/enable`

无请求体。成功 `200 {}`。`{id}` 不等于当前会话所属用户时,`disable`/`enable` 都要走下面
`CANNOT_MODIFY_SUPER_ADMIN`/`CANNOT_MODIFY_ADMIN` 的管理员权限保护(切片
[05-super-admin-protection](../slices/05-super-admin-protection.md);`enable` 也纳入,是因为
唯一超级管理员 `admin` 可以停用其它管理员,如果 `enable` 不受限,一个不相干的管理员就能把
`admin` 刚停用的账号重新启用)。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `CANNOT_MODIFY_SELF` | 仅 `disable`:`{id}` 等于当前会话所属用户(防自锁,见切片文档 §4.7) |
| 400 | `CANNOT_MODIFY_SUPER_ADMIN` | 目标用户是唯一超级管理员 `admin`,且发起者不是 `admin` 本人 |
| 400 | `CANNOT_MODIFY_ADMIN` | 目标用户 `isAdmin=true` 但不是 `admin`,且发起者既不是目标本人、也不是 `admin` 本人——管理员之间不能互相操作,只有 `admin` 能管其它管理员 |
| 404 | `USER_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### 5.4 `POST /api/v1/admin/users/{id}/role`(设为管理员 / 取消管理员)

请求:`{ "isAdmin": false }`。成功 `200 {}`。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `CANNOT_MODIFY_SELF` | `isAdmin=false` 且 `{id}` 等于当前会话所属用户 |
| 400 | `CANNOT_MODIFY_SUPER_ADMIN` | 目标用户是唯一超级管理员 `admin`,且发起者不是 `admin` 本人;不论请求体 `isAdmin` 是什么值 |
| 400 | `CANNOT_MODIFY_ADMIN` | 目标用户 `isAdmin=true` 但不是 `admin`,且发起者既不是目标本人、也不是 `admin` 本人;不论请求体 `isAdmin` 是什么值 |
| 400 | `CANNOT_GRANT_ADMIN` | 请求体 `isAdmin=true` 且目标当前 `isAdmin=false`(真正的"授予"),且发起者不是 `admin` 本人 |
| 404 | `USER_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### 5.5 `POST /api/v1/admin/users/{id}/reset-password`

无请求体。成功响应:`200 { "password": "k7Qm2xF9pR4t..." }`——服务端生成一个随机密码
(16 位,字母+数字),写回 `password_hash` 并把 `must_change_password` 强制置为
`true`;明文密码只在这一次响应体里出现,不落库、不写日志。该账号用这个临时密码仍能正常
登录(§2),但在调用 §12 完成改密之前,除登出/查会话/改密本身外的所有请求都会被拦截
(§12 末尾)。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `CANNOT_MODIFY_SUPER_ADMIN` | 目标用户是唯一超级管理员 `admin`,且发起者不是 `admin` 本人;`admin` 给自己重置密码不受影响 |
| 400 | `CANNOT_MODIFY_ADMIN` | 目标用户 `isAdmin=true` 但不是 `admin`,且发起者既不是目标本人、也不是 `admin` 本人 |
| 404 | `USER_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

`CANNOT_MODIFY_SUPER_ADMIN`/`CANNOT_MODIFY_ADMIN`/`CANNOT_GRANT_ADMIN` 三个错误码是切片
[05-super-admin-protection](../slices/05-super-admin-protection.md)新增的"管理员权限保护":
唯一超级管理员 `admin` 不能被除自己之外的任何人操作;管理员之间(都不是 `admin`)不能互相
停用、启用、取消角色或重置密码;授予管理员权限(新建时勾选,或把已有账号设为管理员)只有
`admin` 能做。`admin` 本人不受这三条限制,保留对其它所有账号(含其它管理员)的管辖权。

### 5.6 `POST /api/v1/admin/users/{id}/unlock`

切片 [12-admin-unlock](../slices/12-admin-unlock.md)。无请求体。成功 `200 {}`,同时清零
`locked_until`(置 `NULL`)和 `failed_login_count`(置 `0`),与账号自然到期后的既有行为
一致。目标账号当前未锁定时同样成功(幂等空操作),不额外报错。

管理员权限保护规则和 §5.3/§5.4/§5.5 一致,但**没有** `CANNOT_MODIFY_SELF`——给自己解锁不
受限制(和 §5.5 重置密码同一先例:锁定只挡新的登录尝试,不会使已建立的会话失效,`admin`
若持有一个仍然有效的会话,可以用它给被并发暴力破解锁定的自己解锁)。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `CANNOT_MODIFY_SUPER_ADMIN` | 目标用户是唯一超级管理员 `admin`,且发起者不是 `admin` 本人 |
| 400 | `CANNOT_MODIFY_ADMIN` | 目标用户 `isAdmin=true` 但不是 `admin`,且发起者既不是目标本人、也不是 `admin` 本人 |
| 404 | `USER_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

[返回HTTP API 目录](../HTTP_API.md)
