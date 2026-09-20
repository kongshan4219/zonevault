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
- 认证方式是单一 Session Cookie(`zv_session`),`HttpOnly; SameSite=Lax`（`Secure` 由下述传输策略决定）;`GET
  /api/v1/auth/session`(见 §3)可以校验这个 Cookie 当前是否能定位到未过期会话。
- 请求体大小上限 4096 字节,超出的请求按格式错误处理。

## 2. `POST /api/v1/auth/login`

切片 [01-login](slices/01-login.md)、[02-home-shell](slices/02-home-shell.md)、
[19-web-change-password](slices/19-web-change-password.md)。

请求:

```json
{ "username": "admin", "password": "••••••••" }
```

成功响应:`200 { "isAdmin": true, "isSuperAdmin": false, "mustChangePassword": false }`
(`isAdmin` 对应 `users.is_admin`,决定 Web 端是否展示"后台管理"入口,见
[02-home-shell.md](slices/02-home-shell.md);`isSuperAdmin` 是
`username == "admin"`,唯一超级管理员专属能力的判断依据,见
[07-device-format.md §1](slices/07-device-format.md);`mustChangePassword` 对应
`users.must_change_password`,为 `true` 时前端强制跳转到改密页,见
[19-web-change-password.md §1](slices/19-web-change-password.md)),同时下发:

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
| 400 | `INVALID_REQUEST` | 用户名或密码去首尾空白后为空,或请求体不是合法 JSON | — |
| 401 | `INVALID_CREDENTIALS` | 用户名不存在,或密码不匹配(且未触发本次锁定) | — |
| 401 | `ACCOUNT_LOCKED` | 账号处于锁定期,或本次失败恰好使连续失败次数达到 5 | `lockedUntil`(ISO 8601 UTC) |
| 403 | `ACCOUNT_DISABLED` | 账号 `state=DISABLED` | — |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 | — |

不存在的用户名和密码错误返回同一个 `INVALID_CREDENTIALS`,不区分,防止用户名枚举。
`username` 按原样字节精确匹配(不做大小写折叠或 Unicode 规范化)。锁定策略、失败计数重置规则
见 [01-login.md §4](slices/01-login.md#4-字段与状态)。

## 3. `GET /api/v1/auth/session`

切片 [03-session-restore](slices/03-session-restore.md)、
[19-web-change-password](slices/19-web-change-password.md)。无请求体、无查询参数,身份完全
来自 `zv_session` Cookie。

用于前端刷新页面后无感恢复登录态:纯只读校验,不刷新/延长会话过期时间。切片 38
([38-disabled-account-session-revocation](slices/38-disabled-account-session-revocation.md))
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

## 4. `POST /api/v1/auth/logout`

切片 [01-login](slices/01-login.md)。无请求体。

删除 Cookie 对应的会话记录(若存在),下发已过期的 `zv_session` Cookie。成功统一返回 `200 {}`,
不区分"本来就没有会话"和"正常登出"。

失败响应:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

## 5. 后台管理接口(`/api/v1/admin/*`)

切片 [04-admin-console](slices/04-admin-console.md)。这组接口在 §1 的会话校验之外,额外要求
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

**可见范围**([15-admin-list-scope](slices/15-admin-list-scope.md)):唯一超级管理员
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
| 400 | `CANNOT_GRANT_ADMIN` | `isAdmin=true`,且发起者不是唯一超级管理员 `admin`(切片 [05-super-admin-protection](slices/05-super-admin-protection.md);授予管理员权限只有 `admin` 能做) |
| 409 | `USERNAME_TAKEN` | 用户名已存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### 5.3 `POST /api/v1/admin/users/{id}/disable`、`POST /api/v1/admin/users/{id}/enable`

无请求体。成功 `200 {}`。`{id}` 不等于当前会话所属用户时,`disable`/`enable` 都要走下面
`CANNOT_MODIFY_SUPER_ADMIN`/`CANNOT_MODIFY_ADMIN` 的管理员权限保护(切片
[05-super-admin-protection](slices/05-super-admin-protection.md);`enable` 也纳入,是因为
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
[05-super-admin-protection](slices/05-super-admin-protection.md)新增的"管理员权限保护":
唯一超级管理员 `admin` 不能被除自己之外的任何人操作;管理员之间(都不是 `admin`)不能互相
停用、启用、取消角色或重置密码;授予管理员权限(新建时勾选,或把已有账号设为管理员)只有
`admin` 能做。`admin` 本人不受这三条限制,保留对其它所有账号(含其它管理员)的管辖权。

### 5.6 `POST /api/v1/admin/users/{id}/unlock`

切片 [12-admin-unlock](slices/12-admin-unlock.md)。无请求体。成功 `200 {}`,同时清零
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

## 6. 设备发现与登记接口(`/api/v1/admin/devices/*`)

切片 [06-device-discovery](slices/06-device-discovery.md)。前缀 `/api/v1/admin/devices`,
和 §5 一样在 §1 的会话校验之外,额外要求 `users.is_admin = TRUE`。设备资源用 `id`
(UUID 字符串)定位。

每个接口都可能返回下面两种鉴权失败,以下各节不再重复列出:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未带 `zv_session` Cookie,或会话不存在/已过期(判断逻辑同 §3) |
| 403 | `ACCOUNT_DISABLED` | 会话有效但账号 `state=DISABLED`(判断逻辑同 §3,切片 38) |
| 403 | `FORBIDDEN` | 会话有效但 `users.is_admin = FALSE` |

### 6.1 `GET /api/v1/admin/devices/scan`

宽松扫描本机全部非分区整盘,不落库,无查询参数。永远返回 `200`,无其它失败响应:

```json
{
  "items": [
    { "devicePath": "/dev/sda", "type": "hm-smr", "model": "HSH721414ALN6M0",
      "capacityBytes": 14000519643136, "registered": true }
  ]
}
```

`type` 为 `hm-smr`/`nvme`/`sata`/`other`/`unknown` 之一。

### 6.2 `GET /api/v1/admin/devices/probe`

严格探测单个路径,查询参数 `devicePath`(必填),不落库:

```json
{
  "devicePath": "/dev/sde", "type": "hm-smr", "deviceId": "naa.5000cca274c1e7e2",
  "serial": "VFG45YYD", "model": "HSH721414ALN6M0", "vendor": "ATA",
  "capacityBytes": 14000000000000, "zoneSizeBytes": 268435456,
  "nrZones": 52156, "maxOpenZones": 128, "logicalBlockSize": 4096,
  "mountPoint": null, "registered": false
}
```

`type != "hm-smr"`,或 `deviceId`/`serial` 均取不到,不算错误,照常返回探测到的字段(此时
`hm-smr` 相关字段可能为 `0`/空字符串)。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `devicePath` 为空 |
| 404 | `DEVICE_NOT_FOUND` | `devicePath` 找不到对应设备 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### 6.3 `GET /api/v1/admin/devices`

已登记列表,无查询参数(物理设备数量受硬件约束,不做筛选/分页)。每一行的 `status` 和
`devicePath` 都是本次请求实时判定的结果,不是数据库里存的原样值:

```json
{
  "items": [
    { "id": "01926e42-8d3b-7c41-9a2e-2b3c4d5e6f70", "deviceId": "naa.5000cca274c1e7e1", "devicePath": "/dev/sda",
      "serial": "VFG45YYC", "model": "HSH721414ALN6M0", "vendor": "ATA",
      "capacityBytes": 14000519643136, "zoneSizeBytes": 268435456,
      "nrZones": 52156, "maxOpenZones": 128, "logicalBlockSize": 4096,
      "registeredAt": "2026-08-29T10:11:02.929Z", "status": "ok" }
  ]
}
```

`status` 是六值之一:`ok`/`unmounted`/`not-zonefs`/`bad-layout`/`not-writable`/
`missing`。`status = "missing"` 时 `devicePath` 回退展示登记时的路径,其它状态下展示
实时解析出的当前路径。失败响应仅 `500 INTERNAL_ERROR`。

### 6.4 `POST /api/v1/admin/devices`(登记)

请求:`{ "devicePath": "/dev/sde", "deviceId": "naa.5000cca274c1e7e2" }`——`deviceId`
取自 `GET .../devices/probe` 的响应,原样带回。服务端按 `devicePath` 重新探测,核对探测
到的 `deviceId` 是否等于请求携带的值(防止扫描/探测和点击登记之间设备被换过),按
`deviceId` 查重后写入。

成功响应:`201`,响应体形状同 §6.3 的 `items[]` 元素。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `devicePath` 或 `deviceId` 为空,或请求体不是合法 JSON |
| 404 | `DEVICE_NOT_FOUND` | 重新探测时 `devicePath` 找不到对应设备 |
| 400 | `NOT_HOST_MANAGED` | 重新探测得到 `queue/zoned != host-managed` |
| 400 | `DEVICE_ID_UNAVAILABLE` | 重新探测的 `deviceId` 和 `serial` 均取不到 |
| 409 | `DEVICE_IDENTITY_MISMATCH` | 重新探测得到的 `deviceId` 与请求携带的不一致 |
| 409 | `DEVICE_ALREADY_REGISTERED` | 该 `deviceId` 已登记过 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### 6.5 `GET /api/v1/admin/devices/{id}`

详情,在 §6.3 行形状基础上追加 `mountPoint` 和 `checks`(挂载状态/文件系统/zonefs 布局/
写入权限四项,每项 `{ "ok": true|false|null, "detail": "..." }`;`ok = null` 表示上一项
未通过、这一项不适用):

```json
{
  "id": "01926e42-8d3b-7c41-9a2e-2b3c4d5e6f70", "deviceId": "naa.5000cca274c1e7e1", "devicePath": "/dev/sda",
  "serial": "VFG45YYC", "model": "HSH721414ALN6M0", "vendor": "ATA",
  "capacityBytes": 14000519643136, "zoneSizeBytes": 268435456,
  "nrZones": 52156, "maxOpenZones": 128, "logicalBlockSize": 4096,
  "registeredAt": "2026-08-29T10:11:02.929Z", "status": "ok",
  "mountPoint": "/mnt/smr/sda",
  "checks": {
    "mounted":  { "ok": true, "detail": "已挂载于 /mnt/smr/sda" },
    "zonefs":   { "ok": true, "detail": "文件系统为 zonefs" },
    "layout":   { "ok": true, "detail": "seq/ 目录正常，cnv/ 目录正常" },
    "writable": { "ok": true, "detail": "seq/ 下至少一个 zone 文件对当前服务身份可写" }
  },
  "serviceUid": 1000,
  "serviceGid": 1000
}
```

`serviceUid`/`serviceGid`(切片 [07-device-format](slices/07-device-format.md))是运行
`zonevaultd` 的系统账号真实 uid/gid,格式化时固定用它们做 zone 文件属主(见 §6.7),这里
一并展示方便核对;不受 §6.7 的 `requireSuperAdmin` 限制,任何管理员都能看到。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `DEVICE_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### 6.6 `DELETE /api/v1/admin/devices/{id}`(取消登记)

无请求体。成功 `200 {}`。物理删除该行,不做软删除。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `DEVICE_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### 6.7 `POST /api/v1/admin/devices/{id}/format`(格式化)

切片 [07-device-format](slices/07-device-format.md)。**鉴权比本节其它接口更严**:除了
§6 开头的会话校验和 `is_admin = TRUE`,还要求 `isSuperAdmin = true`(即
`username == "admin"`,唯一超级管理员),否则返回:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 403 | `FORBIDDEN` | 已登录且是管理员,但不是唯一超级管理员(消息"只有超级管理员能执行此操作") |

请求:

```json
{ "label": "zonevault-sdc" }
```

`label` 是 `mkzonefs -L` 的卷标,trim 后长度需在 `[1, 32]`。`uid`/`gid`/`perm`/是否覆盖
已有文件系统均不接受客户端传入,服务端固定为运行 `zonevaultd` 的系统账号 uid/gid、
`perm=640`,且从不传 `-f`(检测到设备上已有文件系统时,由 `mkzonefs` 自身拒绝执行,
ZoneVault 不重复实现这层探测)。

执行前会按这台设备的 `deviceId` 重新定位当前物理路径和挂载状态,而不是相信请求发起前
详情页缓存的旧状态。成功响应:`200 {}`,不携带任何设备字段——格式化不写 `devices`
表任何一行,也不会自动挂载,详情页的 `status` 仍会是 `unmounted`。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `label` 为空/超过 32 字符,或请求体不是合法 JSON |
| 404 | `DEVICE_NOT_FOUND` | `{id}` 不存在 |
| 409 | `DEVICE_NOT_ELIGIBLE_FOR_FORMAT` | 重新探测后设备当前不是 `unmounted`(`error.message` 区分"已挂载"和"定位不到设备"两种原因) |
| 500 | `MKZONEFS_NOT_FOUND` | 宿主机 `PATH` 上找不到 `mkzonefs`(需要安装 `zonefs-tools`) |
| 500 | `FORMAT_FAILED` | `mkzonefs` 执行退出码非 0,`error.message` 是截断到 2000 字节的 `stderr` 原文 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

## 7. 文件管理接口(`/api/v1/files/*`)

切片 [08-file-browser](slices/08-file-browser.md)/[09-upload-cache](slices/09-upload-cache.md)/
[10-zone-write](slices/10-zone-write.md)/[16-defer-file-commit](slices/16-defer-file-commit.md)。
目录树落在 MySQL `files` 表(节点表,`id` 跨重启稳定),不是进程内存重建;上传接口收到字节后
先落本地磁盘缓存目录(按内容+用户隔离命名)、只插一行 `upload_tasks` 排队,真正的 `files`
节点要等后台 worker 把字节写完 zone(或命中跨用户去重)之后才会创建——创建时内容已经确定,
不存在"还在写入中"的中间态,下载只要能查到节点就一定能读到真实字节。

鉴权是 `requireAuthenticated`:只要求 `zv_session` 会话有效,不要求 `is_admin`——是
ZoneVault 第一组任意登录用户都能用、不限管理员的接口。§1 的"请求体大小上限 4096 字节"
不适用于 §7.3 的上传接口(它是 `multipart/form-data`,不是 JSON)。每个接口都可能返回
下面这两条鉴权失败,以下各节不再重复列出:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未带 `zv_session` Cookie,或会话不存在/已过期 |
| 403 | `ACCOUNT_DISABLED` | 会话有效但账号 `state=DISABLED`(判断逻辑同 §3,切片 38) |

节点(文件或文件夹)用服务端生成的 UUID 字符串 `id` 定位,`parentId` 为 `null` 表示直属根目录;
根目录本身不作为一个节点存在或返回。

### 7.1 `GET /api/v1/files`

查询参数 `parentId`(可选,省略表示列出根目录)、`page`(可选,默认 1)、`pageSize`
(可选,[20-file-list-pagination](slices/20-file-list-pagination.md))、`search`/
`type`/`sortBy`/`sortDir`(均可选,[42-file-list-search-sort-filter](slices/42-file-list-search-sort-filter.md)):

```json
{
  "folder": { "id": "01926e42-9e4c-7d51-ab3f-3c4d5e6f7081", "name": "项目文档", "parentId": null },
  "items": [
    { "id": "01926e42-af5d-7e61-bc40-4d5e6f708192", "name": "2026-Q3", "type": "folder", "sizeBytes": 0, "modifiedAt": "2026-08-20T10:00:00Z", "share": null },
    { "id": "01926e42-c06e-7f71-cd51-5e6f708192a3", "name": "会议纪要.docx", "type": "file", "sizeBytes": 90112, "modifiedAt": "2026-08-20T16:10:00Z", "share": null },
    { "id": "01926e42-d17f-7081-de62-6f708192a3b4", "name": "架构图.png", "type": "file", "sizeBytes": 1150000, "modifiedAt": "2026-08-18T11:30:00Z",
      "share": { "url": "https://vault.example.com/public/s/a13f9c2e7d0b4185a6f230de9c7b1a4e5d8c0f1a2b3c4d5e6f7081920a3b4c5d", "expiresAt": null } }
  ],
  "total": 3
}
```

根目录时 `"folder": null`。节点不带 `status` 字段——文件节点只在后台 worker 真正写完 zone
之后才会出现在这里(见 §7.3),能列出来的文件必然可以下载,不存在"还在写入中"的中间态。

`share`(切片 [33-file-share-links](slices/33-file-share-links.md)
§3.3,替代切片 29 的 `isPublic`/`publicUrl` 两个平铺字段;切片
[34-folder-share-links](slices/34-folder-share-links.md) 放开到文件夹):
未分享、分享已过期(读时判定,不等实际清理)恒为 `null`;有活跃分享时是
一个对象,`url` 是后端按请求的 scheme/host 拼好的完整地址,文件是
`/public/s/{token}`、文件夹是 `/shared/{token}`(§16),`expiresAt` 为
`null` 表示永久有效,否则是 RFC3339 绝对时间。这个字段出现在所有返回
"节点形状"的接口里,不止列表接口——§7.2 新建文件夹、§7.6 移动/重命名、
§7.8/§7.11 批量移动/还原都是同一个响应元素形状。

`total` 是当前目录下的条目总数。`pageSize` 省略或 `<=0` 时**不分页**,`items` 是目录下全部
条目,`total === items.length`,和分页功能上线前的行为完全一致(是 §7.3
`uploadLanded`——即前端反复拉取本接口判断上传是否落地——等零改动调用点的兼容前提,不能
理解成"省略时套用默认页大小")。只有显式传了 `pageSize` 才会分页:`pageSize > 200` 静默
截断到 200,`page <= 0` 按 1 处理,超出末页返回空 `items`(`total` 仍是目录总数),都不报
错。排序沿用文件夹在前、其余按 `name` 升序的既有规则,分页只是在这份已排序结果上切片。

`search`/`type`/`sortBy`/`sortDir`(切片 42)只作用于当前目录的直接子项,不递归子
文件夹;全部省略时行为和这四个参数引入前完全一致。`search` 对 `name` 做大小写不
敏感的子串匹配,空或省略＝不过滤。`type` 为 `folder`/`file` 时只返回对应类型,其它
值(含省略)＝不筛选;和 `search` 是"与"关系。`sortBy` 为 `name`(默认)/`size`/
`modified`,`sortDir` 为 `asc`(默认)/`desc`,不认识的值都按默认值处理,不报错——
和 `page`/`pageSize` 同一套"省略/非法值走默认,不单独报 400"的容错风格。文件夹恒
排最前,且文件夹彼此之间恒按 `name` 升序排列,不受 `sortBy`/`sortDir` 影响(大小/
修改时间对文件夹没有意义)。过滤/分页组合使用时,`total` 是**过滤后**的条目数,
分页基于过滤+排序后的结果集,不是目录原始条目数;过滤把结果滤空时正常返回
`items: []`、`total: 0`,不报错。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `parentId` 不是合法 UUID |
| 404 | `NOT_FOUND` | `parentId` 不存在、不属于当前用户,或指向一个文件而非文件夹 |

### 7.2 `POST /api/v1/files/folders`(新建文件夹)

请求:`{ "parentId": null, "name": "项目文档" }`。成功 `201`,响应体形状同 §7.1
`items[]` 元素。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `name` 为空或超过 255 字符,或请求体不是合法 JSON |
| 404 | `PARENT_NOT_FOUND` | `parentId` 不存在或不属于当前用户 |
| 409 | `DUPLICATE_NAME` | 目标目录下已存在同名文件或文件夹 |

### 7.3 `POST /api/v1/files/upload`(上传)

`multipart/form-data`,字段顺序有要求(服务端用流式解析器,不能回看):`sha256`(十六进制
小写,64 位,客户端在本地算出的内容哈希)、`parentId`(可选,省略表示根目录)必须排在
`file`(文件本体)之前。

服务端准入控制:按请求 `Content-Length` 与"缓存目录已用+在途预占字节数"比对,超过配置的
`upload_cache.max_bytes` 直接拒绝(`CACHE_BUSY`)。通过准入后真实流式接收 `file` part,
边写本地缓存目录边计算服务端自己的 sha256,和客户端声明的 `sha256` 字段比对,不一致拒绝
(`CHECKSUM_MISMATCH`),不会写入任何持久记录。校验通过后按内容+用户隔离落盘(同一用户
重复上传相同内容物理上只留一份),做一次前置校验(目标目录存在、当前没有同名节点、没有
其它任务已经排队去同一个虚拟路径),通过后写入一行 `upload_tasks`,`sizeBytes` 是真实收到
的字节数。不设单独的文件大小上限,唯一约束是准入控制。

**成功 `202 Accepted`**(不是 `201`——这一刻还没有真正的节点,真正的 `files` 行要等后台
worker 把字节写完 zone 之后才会创建,见 [16-defer-file-commit.md §3](slices/16-defer-file-commit.md)):

```json
{ "name": "部署手册.pdf", "parentId": null, "sizeBytes": 2097152 }
```

只回显请求参数,确认"已经排队等待写入"。前端要看到真正的文件,需要在稍后重新
`GET /api/v1/files`(本轮不推送、不提供进度查询)。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | 请求不是合法的 `multipart/form-data`,缺少 `file`/`sha256` 字段,`sha256` 格式不对,或 `parentId` 不是合法 UUID |
| 404 | `PARENT_NOT_FOUND` | `parentId` 不存在或不属于当前用户 |
| 409 | `DUPLICATE_NAME` | 目标目录下已存在同名文件或文件夹,或已经有其它任务排队指向同一个虚拟路径 |
| 422 | `CHECKSUM_MISMATCH` | 服务端计算的 sha256 与客户端声明值不一致 |
| 503 | `CACHE_BUSY` | 缓存目录剩余容量不足以容纳这次声明的大小,请稍后重试 |

### 7.4 `POST /api/v1/files/upload/commit`(免传快速路径)

```json
{ "sha256": "5e884898da28047151d0e56f8dc6292773603d0d6aabbdd62a11ef721d1542d", "parentId": "01926e42-9e4c-7d51-ab3f-3c4d5e6f7081", "name": "员工手册.pdf" }
```

客户端已经在本地算出 `sha256`,先用这个接口试探"这个用户"是否已经在缓存里有这份内容——
命中就不需要真的传一个字节。判定按 `(当前用户, sha256)` 严格隔离,不会因为别的用户传过
同样内容就让这次命中(防止只靠哈希就"拥有"别人上传过的内容)。成功 `202`,响应体形状同
§7.3(只回显请求参数),同样要等后台 worker 消费才会出现真正的节点。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `sha256` 不是 64 位十六进制,或 `name` 为空/超长 |
| 404 | `PARENT_NOT_FOUND` | `parentId` 不存在或不属于当前用户 |
| 404 | `CACHE_MISS` | 这个用户在缓存里没有这份内容;客户端收到后应静默回退到 §7.3 的完整上传,不展示给用户 |
| 409 | `DUPLICATE_NAME` | 目标目录下已存在同名文件或文件夹,或已经有其它任务排队指向同一个虚拟路径 |

### 7.5 `GET /api/v1/files/{id}/content`(下载)

仅当 `{id}` 指向一个属于当前用户的文件节点时可用。成功 `200`,
`Content-Type: application/octet-stream`,`Content-Disposition: attachment; filename="download";
filename*=UTF-8''<真实文件名>`(RFC 5987,正确携带中文文件名),`Content-Length` 为真实
字节数。**响应体是真实 zone 内容**,按 `content_id` 从 zonefs 读出。能被列出/查到的文件
节点必然已经写完 zone(§3),不存在"内容还没写完"的失败态。

支持标准 HTTP Range 请求(切片 [28-range-reads](slices/28-range-reads.md)):带
`Range: bytes=...` 头(单段或多段)时返回 `206 Partial Content` + `Content-Range`
(多段返回 `multipart/byteranges`),越界返回 `416 Range Not Satisfiable`;同时支持
`If-Range`/`If-Match`/`If-None-Match`/`If-Modified-Since`/`If-Unmodified-Since` 等条件
请求头(可能返回 `304`/`412`)。响应始终带 `Accept-Ranges: bytes`。这些都是标准库
`net/http.ServeContent` 提供的行为,不是 ZoneVault 自定义扩展;不带这些头的请求行为不变。
`HEAD` 请求同样受支持(只返回响应头,不传输响应体)。

**这个接口下发 `ETag` 响应头**(切片 [52-web-download-etag](slices/52-web-download-etag.md)):
值是内容 md5 的小写十六进制、双引号包裹的强校验器(不带 `W/` 前缀),和 §15 的 S3
`GetObject` 取同一个值——同一份内容从两个入口拿到的 `ETag` 一致。因此实体标签条件头可以
正常使用:`If-None-Match` 命中返回 `304`(无响应体)、未命中返回 `200` 完整内容;
`If-Match` 命中正常返回、未命中返回 `412`;实体标签形式的 `If-Range` 命中返回 `206`、
未命中退化成 `200` 完整内容。`*` 仍按标准库特判(`If-Match: *` 返回 `200`、
`If-None-Match: *` 返回 `304`)。按日期比较的 `If-Modified-Since`/`If-Unmodified-Since`
以 `Last-Modified` 为基准,行为不变。预览(`?disposition=inline`,见下)和下载返回**同一个**
`ETag` 值:两者是不同的 URL,缓存与条件请求都按完整 URL 键控。

**唯一的例外是升级前写入的历史内容**(`zone_contents.md5` 为 NULL):这部分内容不带 `ETag`
响应头,实体标签条件头按切片 [28 §9](slices/28-range-reads.md) 实测的方式退化——
`If-Match: "<任意值>"` 恒返回 `412`,`If-None-Match: "<任意值>"` 恒返回 `200`、永远拿不到
`304`。§15 的 `GetObject` 对这类内容同样不带 `ETag`,两边仍然一致。

**预览**(查询参数 `?disposition=inline`,切片 [35-file-preview](slices/35-file-preview.md)):
不带这个参数,或值不是 `inline`,行为和上面完全一致(向后兼容)。`disposition=inline`
时,按真实文件名后缀查一张服务端白名单:

| 类别 | 扩展名 | 返回的 `Content-Type` |
| :--- | :--- | :--- |
| 图片 | jpg jpeg png gif webp bmp ico | 对应真实图片类型(如 `image/png`) |
| 视频 | mp4 webm | 对应真实视频类型(如 `video/mp4`) |
| 音频 | mp3 wav ogg m4a | 对应真实音频类型(如 `audio/mpeg`) |
| PDF | pdf | `application/pdf` |
| 文本/代码 | txt md log json csv yaml yml xml go py js ts java c cpp h sh conf toml css ini | 统一 `text/plain; charset=utf-8`,不按语言/格式细分 |

命中以上任一类别时 `Content-Disposition` 换成 `inline; filename*=UTF-8''<真实文件名>`。
**未命中白名单的扩展名(含 `html`/`htm`/`xhtml`/`svg`)一律忽略 `disposition=inline`
请求,按现状返回**(`application/octet-stream` + `attachment`)——html/svg 即使内容
本身无害,浏览器也会把 inline 返回的 `text/html`/`image/svg+xml` 当成可执行文档解析,
存在越权调用同源接口的风险,所以服务端不依赖前端白名单作为唯一防线,直接拒绝这两类的
inline 请求。文本类的预览大小上限(2MB)只在前端请求前做判断,服务端不做任何基于大小
的限制或拒绝。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `NOT_FOUND` | `{id}` 不存在、不属于当前用户,或指向一个文件夹 |
| 503 | `CONTENT_UNAVAILABLE` | 内容所在的设备当前不可用(未登记/未挂载/状态异常) |
| 416 | (无 JSON 错误体,标准 `Content-Range: bytes */<total>`) | 请求的 Range 超出内容实际长度 |

### 7.6 `POST /api/v1/files/{id}/move`(移动 / 重命名)

同一个操作同时覆盖改名和换目录:

```json
{ "name": "架构图.png", "parentId": "01926e42-9e4c-7d51-ab3f-3c4d5e6f7081" }
```

成功 `200`,响应体形状同 §7.1 `items[]` 元素。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `name` 为空或超过 255 字符,或请求体不是合法 JSON |
| 404 | `NOT_FOUND` | `{id}` 或 `parentId` 不存在,或不属于当前用户 |
| 409 | `DUPLICATE_NAME` | 目标目录下已存在同名文件或文件夹(排除自身) |
| 409 | `CANNOT_MOVE_INTO_DESCENDANT` | `{id}` 指向文件夹,且 `parentId` 是它自己或自己的子孙 |

### 7.7 `DELETE /api/v1/files/{id}`(删除,移入回收站)

切片 [23-recycle-bin](slices/23-recycle-bin.md)第二版设计:节点连同其子树**物理**从
`files` 表移出,原位置立刻可以重新创建/上传同名节点——回收站和正常目录树在数据层面
完全解耦,不存在"同名占位"的问题。子树里的文件各自在回收站(`trashed_files` 表)写一行,
记录各自当时的完整路径;文件夹本身不留任何行。递归删除一个内容全空的文件夹时,不产生
任何回收站行——这个文件夹删除后既不在 §7.10 的回收站列表里出现,也无法还原,这是这版
设计接受的代价。无请求体,成功 `204`,响应形状不变(切片 23 之前就是 204,行为变化对
调用方透明)。**只影响 `files` 表节点,不联动缓存文件或 `upload_tasks` 行**(切片 09 §1
决策 10)。这条在切片 [16-defer-file-commit](slices/16-defer-file-commit.md) 之后已经
没有实际代价:还在排队的上传根本没有 `files` 节点可删(节点要等 worker 把字节写进 zone
之后才第一次创建),而已经落地的文件,它的 `upload_tasks` 行在这次任务处理完的那一刻
就被 `internal/zonewrite` 删掉了,缓存文件同时删除并把容量释放回去(只有同一份内容还有
别的行在排队时才留给最后处理的那一行删),删除节点时两边都没有残留可联动。彻底释放
存储需要先 §7.12 彻底删除(或 §7.13 清空回收站),再走既有的浅/深 GC 流程。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `NOT_FOUND` | `{id}` 不存在或不属于当前用户 |

### 7.8 `POST /api/v1/files/batch/move`(批量移动)

切片 [22-batch-file-operations](slices/22-batch-file-operations.md)。把 `ids` 里的每一项
移动到同一个目标目录下,不改名(和 §7.6 单条目移动不同,批量移动没有 `name` 字段)。全部合法
才生效——`ids` 中任一项不存在/不属于当前用户/会形成自我嵌套/与目标目录下现有项重名,整批
都不生效,不做部分成功。

```json
{ "ids": ["01926e42-af5d-7e61-bc40-4d5e6f708192", "01926e42-f391-72a1-f084-8192a3b4c5d6"], "parentId": "01926e42-e280-7191-ef73-708192a3b4c5" }
```

`parentId` 为 `null` 或省略表示移到根目录。成功 `200`,响应体是节点数组,每个元素形状同
§7.1 `items[]` 元素,顺序对应请求 `ids` 去重后的顺序。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `ids` 为空数组,或请求体不是合法 JSON |
| 404 | `NOT_FOUND` | `ids` 中任一项或 `parentId` 不存在,或不属于当前用户 |
| 409 | `DUPLICATE_NAME` | 目标目录下已存在同名文件或文件夹;`error.message` 点名具体冲突的文件/文件夹名(和 §7.6 的通用文案不同,这是批量接口独有的行为) |
| 409 | `CANNOT_MOVE_INTO_DESCENDANT` | `ids` 中某一项指向文件夹,且 `parentId` 是它自己或自己的子孙 |

### 7.9 `POST /api/v1/files/batch/delete`(批量删除,移入回收站)

和 §7.7 一样把 `ids` 里的每一项(及其全部子孙,如果是文件夹)物理移入回收站,每个请求到
的 id 各自独立生成一条回收站条目,不会因为在同一次调用里被一起删除就合并成一条。批量删除
天然幂等——`ids` 中已被同批次其它项(作为其祖先文件夹)级联移除的 id、以及不存在/不属于
当前用户的 id,都视为已完成,不报错,不影响其余项继续处理。和 §7.7 一样不联动缓存文件或
`upload_tasks` 行。

```json
{ "ids": ["01926e42-af5d-7e61-bc40-4d5e6f708192", "01926e42-f391-72a1-f084-8192a3b4c5d6"] }
```

无响应体,成功 `204`(行为变化对调用方透明)。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `ids` 为空数组,或请求体不是合法 JSON |

### 7.10 `GET /api/v1/files/trash`(回收站列表)

切片 [23-recycle-bin](slices/23-recycle-bin.md)第二版设计。回收站和正常目录树完全解耦
(见 §7.7):删除一个文件夹时,它子树里的每个文件在 `trashed_files` 表里各写一行,共享同一
个 `batch_id`(取值就是这个文件夹删除前的节点 id);本接口按 `batch_id` 分组,同一批产生的
多行文件合并显示成一条,`id` 字段就是这个 `batch_id`。查询参数 `page`/`pageSize`,容错规则
同 §7.1(省略或 `<=0` 表示不分页,`pageSize > 200` 静默截断到 200)。

```json
{
  "items": [
    {
      "id": "01926e42-c06e-7f71-cd51-5e6f708192a3", "name": "2026-Q3", "type": "folder", "sizeBytes": 90112,
      "modifiedAt": "2026-08-20T16:10:00Z", "deletedAt": "2026-09-01T09:00:00Z",
      "parentPath": "/项目文档"
    }
  ],
  "total": 1
}
```

`type=folder` 的条目是"合并显示"的结果:`name` 是被删除文件夹自己的名字,`sizeBytes` 是
这一批全部文件大小之和,`modifiedAt` 取批内最大值;`type=file` 的条目对应单独删除的一个
文件。按 `deletedAt` 倒序(最近删除的排最前面)排列,同一时间戳按 `id`(即 `batch_id`)倒序
兜底——和 §7.1"文件夹在前 + 名称升序"是两套不同的排序,回收站更贴近"找回刚删掉的东西"这个
场景。`parentPath` 是删除那一刻所在目录的虚拟路径(不是回收站内的路径,回收站没有目录
层级):`type=file` 时是这个文件自己的父目录,`type=folder` 时是被删除文件夹本身的父目录;
根目录下的项是 `"/"`。**递归删除时子树里如果混着独立更早删除的文件,它已经作为自己独立的
一条(`batch_id` = 它自己的原 id)出现在回收站里,不会被后来的文件夹删除合并或顶掉**——
这正是这版设计要修复的原始问题(切片 23 早期版本曾经把两者搞混,见
[23-recycle-bin.md](slices/23-recycle-bin.md))。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `page`/`pageSize` 不是合法数字时按 §7.1 同样的容错规则处理,不报错 |

### 7.11 `POST /api/v1/files/trash/restore`(还原)

把 `ids`(即 §7.10 的 `batch_id`)对应的每一批回收站记录,按各自当时的完整路径在 `files`
表里重新建出所需的目录结构——路径上某一段当前有同名存活文件夹就复用,没有就新建;同一次
请求里后面处理的批次如果用得到前面刚建的目录会直接复用,不重复建。**还原出来的是全新的
节点行,`id` 和删除前不是同一个**——原来的目录结构在删除时已经被物理清空,这里是按记录的
路径字符串重新搭建,不是"撤销删除"。全部合法才生效——`ids` 中任一项不存在/不属于当前
用户,或者路径上任何一段该是文件夹的位置被同名的存活文件占用、或最终落地位置已被占用,
整批都不生效,不做部分成功。**中间目录段"有同名存活文件夹就复用"这条规则意味着:如果
删除后原位置又长出了一个同名的新文件夹,还原 `type=folder` 的批次不会报冲突,而是把
内容合并还原进这个新文件夹——只有最终落地的文件/子文件夹本身在目标位置已存在时才算
真正冲突。**

```json
{ "ids": ["01926e42-c06e-7f71-cd51-5e6f708192a3"] }
```

成功 `200`,响应体是节点数组,顺序对应请求 `ids` 去重后的顺序;每个元素是这个批次的
"代表节点"(`type=folder` 的批次是重建出来的那个文件夹本身,不是里面某个文件;`type=file`
的批次就是那一个文件),形状同 §7.1 `items[]` 元素——被一并还原的子文件/子目录不出现在
响应里,和第一版设计的响应约定保持一致。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `ids` 为空数组,或请求体不是合法 JSON |
| 404 | `NOT_FOUND` | `ids` 中任一项不存在或不属于当前用户 |
| 409 | `DUPLICATE_NAME` | 重建路径上某一段冲突,或最终位置已存在同名文件或文件夹;`error.message` 点名具体冲突的文件/文件夹名(和 §7.8 批量移动同一套行为) |

### 7.12 `POST /api/v1/files/trash/purge`(彻底删除)

物理删除回收站里 `ids`(即 §7.10 的 `batch_id`)对应的每一批记录,不可撤销。天然幂等——
不存在/不属于当前用户的 `batch_id` 静默跳过,不报错。彻底删除一批不影响回收站里其它独立
的批次(包括曾经是同一棵子树、但已经各自拆分成独立记录的文件)。不联动 `zone_contents`/
GC——底层内容引用消失之后由既有的浅/深 GC 流程(§9/§11)按既定节奏回收。

```json
{ "ids": ["01926e42-c06e-7f71-cd51-5e6f708192a3"] }
```

无响应体,成功 `204`。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `ids` 为空数组,或请求体不是合法 JSON |

### 7.13 `POST /api/v1/files/trash/empty`(清空回收站)

无条件物理删除当前用户回收站里的**全部**项,不可撤销。回收站本来就是空的也一样成功
(幂等)。无请求体,无响应体,成功 `204`。除 §7 开头的鉴权失败外没有其它失败态。

### 7.14 `POST /api/v1/files/{id}/share`(生成或重新生成分享链接,切片
[33-file-share-links](slices/33-file-share-links.md),替代切片 29 的
`POST .../public`;切片 [34-folder-share-links](slices/34-folder-share-links.md)
放开到文件夹)

请求体可选:

```json
{ "expiresAt": "2026-09-15T14:30:00Z" }
```

省略请求体、`{}`、或 `expiresAt` 为 `null` 都表示永久有效。`expiresAt` 只接受
绝对时间(RFC3339),不接受"1 天"这类预设——预设是前端下拉框的语义糖,由前端
自己用"当前时间 + 偏移量"算出绝对时间再发送。

`{id}` 可以指向文件或文件夹(切片 34 前只对文件生效),但文件夹如果是某个 S3
桶的根目录(`buckets.root_file_id`)返回 `400 FOLDER_BOUND_AS_BUCKET`——桶的
公开访问已经有专门机制(§15),不允许目录分享和桶公开读同时作用于同一批数据。
**不是幂等 no-op**:不管调用前是否已有活跃分享,每次调用都会生成一个新 token
并按请求体设置/覆盖 `expiresAt`,旧 token(如果有)立刻失效——这个接口同时
承担"生成"和"重新生成"两个交互,前端的"生成链接"(未分享→已分享)和"重新
生成"(已分享,换新链接)按钮调的是同一个接口,后者只是把当前的 `expiresAt`
原样传回去。

成功 `200`,响应体形状同 §7.1 `items[]` 元素(含新算出的 `share` 字段)。
`share.url` 按 `{id}` 的类型分两种形态(§16):文件是
`{scheme}://{host}/public/s/{token}`(直接指向内容本身);文件夹是
`{scheme}://{host}/shared/{token}`(指向可浏览的前端页面)。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `NOT_FOUND` | `{id}` 不存在或不属于当前用户 |
| 400 | `INVALID_REQUEST` | `expiresAt` 不是合法 RFC3339,或不晚于当前时间 |
| 400 | `FOLDER_BOUND_AS_BUCKET` | `{id}` 指向的文件夹是某个 S3 桶的根目录 |

### 7.15 `DELETE /api/v1/files/{id}/share`(取消分享,替代切片 29 的
`DELETE .../public`;切片 34 同样放开到文件夹)

无请求体,成功 `204`。幂等:没有活跃分享(含从没分享过、分享已过期)时再
调用同样直接成功。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `NOT_FOUND` | `{id}` 不存在或不属于当前用户 |
| 400 | `FOLDER_BOUND_AS_BUCKET` | `{id}` 指向的文件夹是某个 S3 桶的根目录 |

### 7.16 `GET /api/v1/files/search`(全局跨目录搜索,切片
[43-global-file-search](slices/43-global-file-search.md))

和 §7.1 的 `search` 参数是两个独立入口:这里搜索这个用户名下**全部**存活节点(不含回收站,
不限于某个父目录),不支持 §7.1 的 `type`/`sortBy`/`sortDir`。查询参数 `q`(可选,对 `name`
做大小写不敏感的子串匹配,省略或 trim 后为空＝直接返回空结果,不报 400)。

```json
{
  "items": [
    { "id": "01926e42-d17f-7081-de62-6f708192a3b4", "name": "架构图.png", "type": "file", "parentId": "01926e42-9e4c-7d51-ab3f-3c4d5e6f7081", "path": "/项目文档" }
  ],
  "total": 3
}
```

`items` 最多返回 8 条(固定值,不可通过参数调整),排序规则同 §7.1:文件夹恒排最前、彼此
之间按 `name` 升序,其余按 `name` 升序(不支持切换排序字段/方向)。`total` 是**未截断**的
真实命中数,`total > items.length` 时前端据此提示"还有 N 项匹配"。`path` 是命中项所在
**父目录**的虚拟路径(不含它自己的名字),根目录下的项是 `"/"`。响应元素不带 `share`/
`sizeBytes`/`modifiedAt`——下拉面板不展示这些,和 §7.1 `items[]` 是不同的形状。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未登录 |

### 7.17 `GET /api/v1/files/stats`(当前用户的存储用量统计,切片
[44-storage-stats-and-trash-retention](slices/44-storage-stats-and-trash-retention.md))

不接受任何查询参数,只返回当前登录用户自己的用量,不能查别人。

```json
{ "usedBytes": 137904488550 }
```

`usedBytes` 是当前用户名下**存活文件**(`type=file`,不含文件夹、不含回收站)的
`sizeBytes` 求和,算法和 §8.1 `storage.logicalBytes` 一致,只是按当前用户过滤,不是全用户
聚合。这是一个纯统计展示(不做配额上限,不影响上传/写入行为)。

回收站保留策略(固定 30 天,超期条目由后台协程每小时扫描一次自动物理删除)不新增任何
HTTP 接口,是纯后台行为。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未登录 |

## 8. 后台看板接口(`/api/v1/admin/overview`)

切片 [11-admin-dashboard](slices/11-admin-dashboard.md)。前缀延续 §5 的 `/api/v1/admin/`
分组,鉴权同组内其它接口(`requireAdmin`:401 `NOT_AUTHENTICATED`/403
`ACCOUNT_DISABLED`/403 `FORBIDDEN`),无查询参数。

### 8.1 `GET /api/v1/admin/overview`

成功响应 `200`:

```json
{
  "devices": { "total": 2, "ok": 1, "abnormal": 1 },
  "users": { "total": 5, "active": 3, "disabled": 1, "locked": 1 },
  "files": { "total": 120 },
  "storage": { "logicalBytes": 137904488550, "physicalBytes": 96959283200 },
  "uploadQueue": { "taskCount": 3, "pendingBytes": 134701056 },
  "trash": { "itemCount": 4, "bytes": 20971520 }
}
```

`devices.abnormal` 是除 `ok` 以外五种设备状态(`unmounted`/`not-zonefs`/`bad-layout`/
`not-writable`/`missing`,见 §6.3)合并的一个桶,不逐一区分。`users` 三态之和恒等于
`total`。`files.total` 只统计 `type=file` 且**未被软删除**的节点,文件夹不计入,回收站里
的文件也不计入——不再拆分 `committed`/`pending`([16-defer-file-commit](slices/16-defer-file-commit.md):
`files` 表不再有非落地完成的中间态,拆分恒为"全部完成",没有信息量;"还有多少在途"由旁边的
`uploadQueue` 承担)。`storage.logicalBytes` 同样只统计存活文件的 `size_bytes` 求和(同一份
内容被多个文件引用会重复计入),`storage.physicalBytes` 是 `zone_contents` 表 `status=committed`
行 `size_bytes` 求和(去重后的真实占用,和软删除状态无关——被软删除的文件在彻底删除/清空
回收站之前仍然占用底层 zone 内容);去重比由前端用两者相除计算,后端不下发算好的比值。
`uploadQueue` 是 `upload_tasks` 表当前积压的任务数与字节数。`trash`([23-recycle-bin](slices/23-recycle-bin.md))
是全部用户回收站的合计占用——`itemCount` 同时计入文件夹和文件,`bytes` 只有文件类型节点
贡献非零值,和上面 `files`/`storage` 的"只算存活"口径互斥,不重复计数。

每次请求都重新计算,不缓存,和 §6.3 `GET /admin/devices` 同一个"实时值,不落库"的路数。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 500 | `INTERNAL_ERROR` | 数据库查询失败,或设备实时探测出错 |

## 9. 浅 GC 接口(`/api/v1/admin/gc/run`)

切片 [13-shallow-gc](slices/13-shallow-gc.md)。前缀延续 §5 的 `/api/v1/admin/` 分组,
鉴权是 `requireSuperAdmin`(401 `NOT_AUTHENTICATED`/403 `ACCOUNT_DISABLED`/403
`FORBIDDEN`)——切片
[17-deep-gc](slices/17-deep-gc.md) §1 决策 6 把浅 GC 和深 GC 统一收紧到唯一超级管理员
才能执行:两者都是真实设备写入/擦除类操作,不再按"浅 GC 只处理已确认没有存活引用的内容,
风险更低"区分鉴权档位(切片 13 验收时的原始结论,本次修订)。

### 9.1 `POST /api/v1/admin/gc/run`

管理员手动触发一次浅 GC:一个 zone 里涉及的全部内容都已经没有任何存活 `files` 引用时,
才对整个 zone 执行 Reset(物理 `truncate` 到 0);只要 zone 里还有一份存活内容,这个
zone 本轮不被回收。无请求体,执行仍是一次同步阻塞调用,但响应体自切片
[45-gc-execution-progress](slices/45-gc-execution-progress.md)起从一次性 JSON 改成
分块 NDJSON 流,边执行边下发进度(不做异步任务/轮询——请求的生命周期就是这次 GC
执行的生命周期)。

**没有 zone 需要处理时**(死内容清理完之后没有触及任何 zone),走一次性 JSON,响应形状
和切片 45 之前完全一样,`Content-Type: application/json`:

```json
{ "zonesReclaimed": 0, "bytesReclaimed": 0 }
```

**有 zone 需要处理时**,响应变成 `200` + `Content-Type: application/x-ndjson` 的分块
流,每行一个 JSON 对象、`\n` 分隔,依次是:

- `{ "type": "scanning" }` —— 清理死内容阶段,touched zone 总数还未知,只出现一次,
  最先。
- `{ "type": "progress", "done": 0, "total": 3 }` —— touched zone 总数确定后的第一条
  (`done` 从 0 开始建立分母),之后每处理完一个 zone(不管是否真的被物理 Reset)再来
  一条,`done` 递增。
- 终止行,只出现一次,永远是最后一行:
  - 成功:`{ "type": "result", "zonesReclaimed": 3, "bytesReclaimed": 805306368 }`
    (字段含义同上面的一次性 JSON 形状)。
  - 中途失败:`{ "type": "error", "code": "GC_FAILED", "message": "…", "zonesReclaimed": 1, "bytesReclaimed": 268435456 }`
    —— `zonesReclaimed`/`bytesReclaimed` 是失败前已经真实回收的部分,不整体回滚;
    `message` 截断到 2000 字节的错误原文。

**一旦流式响应已经开始(已经写出过第一行),HTTP 状态码就锁定在 200**,下表的
409/500 只会出现在流式模式开始之前(等价于走上面"没有 zone 需要处理"一次性 JSON
路径之前的同一批前置检查):

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 409 | `NO_WRITABLE_DEVICE` | 零个或多个 `status=ok` 已登记设备,不区分具体是哪种 |
| 409 | `GC_ALREADY_RUNNING` | 已经有一个浅/深 GC 在执行中(不区分种类),2026-09-13 补充:进程内一个 `atomic.Bool` 标记,抢不到立刻返回,不会排队等锁 |
| 500 | `INTERNAL_ERROR` | 账本清理阶段的数据库错误,发生在真实处理任何 zone 之前 |

物理 Reset 某个 zone 失败(真实设备 I/O 错误等)不再体现为 HTTP 500——这一步已经在
流式模式里,通过上面终止行的 `{ "type": "error", "code": "GC_FAILED", … }` 表达。

## 10. Zone 用量接口(`/api/v1/admin/zones/usage`)

切片 [14-zone-usage](slices/14-zone-usage.md)。前缀延续 §5 的 `/api/v1/admin/` 分组,
鉴权 `requireAdmin`(401 `NOT_AUTHENTICATED`/403 `ACCOUNT_DISABLED`/403 `FORBIDDEN`)
——纯只读展示接口,风险低于浅 GC,不要求超级管理员。

### 10.1 `GET /api/v1/admin/zones/usage`

唯一可写设备当前的 zone 用量只读快照:现场扫描 `<mountPoint>/seq/`(不含
`<mountPoint>/cnv/`)每个 zone 文件的真实大小算出写入进度三分类,外加一条纯 SQL 查询
预测"如果现在跑一次浅 GC 会回收哪些 zone"。不做任何设备 I/O 之外的写操作,不获取写入/
GC 用的全局锁。无请求体,无查询参数。

成功响应 `200`,两种形状:

```json
{
  "available": true,
  "devicePath": "/dev/sda",
  "totalZones": 52156,
  "idleZones": 12000,
  "partialZones": 1,
  "fullZones": 40155,
  "reclaimableZones": 128,
  "reclaimableBytes": 34359738368,
  "invalidZones": 163,
  "invalidBytes": 48978542592,
  "gcInProgress": false
}
```

```json
{ "available": false, "gcInProgress": false }
```

`gcInProgress`(切片 [45-gc-execution-progress](slices/45-gc-execution-progress.md)
2026-09-13 补充)是"现在有没有一个浅/深 GC 在执行中",和 `available` 是两件独立的事,
两种响应形状都带这一个字段——直接读进程内存里的原子标记,不做设备/数据库 I/O,不受
`available=false` 影响。前端据此把 §9.1/§11.2 的两个执行按钮都禁用,防止在另一个页面
发起的 GC 还没跑完时重复发起(§9.1/§11.2 的 `409 GC_ALREADY_RUNNING` 是服务端兜底)。

`available=false` 对应零个或多个 `status=ok` 已登记设备,是正常空态,不是错误,`200`
状态码,除 `gcInProgress` 外不下发其它字段(不是全零)。`available=true` 时:
`idleZones + partialZones + fullZones = totalZones`,`totalZones` 只统计
`<mountPoint>/seq/` 下的 zone 文件,比设备登记时的 `devices.nr_zones` 通常少 1(`mkzonefs`
默认排除末尾不完整的 runt zone)且不含 `cnv/` 目录的 conventional zone。`devicePath` 是
`storage.CheckDeviceStatus` 现场探测出的当前路径,和 §6.3 `GET /admin/devices` 的既有
惯例一致。`reclaimableBytes = reclaimableZones × devices.zone_size_bytes`,和 §9.1
`bytesReclaimed` 同一个口径。

`invalidZones`/`invalidBytes`(切片
[32-zone-invalid-data-visibility](slices/32-zone-invalid-data-visibility.md))是字节
精确统计的无效数据:`invalidZones` 是至少存在一段死内容(`zone_content_segments` 对应
的 `zone_contents` 已经没有任何存活 `files` 引用,不含回收站中的文件)的 zone 数,不要求
整 zone 都死;`invalidBytes` 是这些死内容段的 `length` 总和。`reclaimableZones` 是
`invalidZones` 的子集——一个整 zone 都死透的 zone 必然也计入 `invalidZones`/
`invalidBytes`,**两者不可相加**。`invalidBytes` 不代表"现在能立刻收回多少物理空间":
只有 `reclaimableZones` 对应的整 zone 部分可以通过 §9.1 手动回收拿回;混在存活 zone
里的死字节要等深 GC(§11)把存活内容搬走后才能真正回收物理空间。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 500 | `INTERNAL_ERROR` | `<mountPoint>/seq/` 扫描失败(设备在两次检查之间被拔出/卸载等竞态)、数据库查询失败等服务端内部错误 |

## 11. 深 GC 接口(`/api/v1/admin/gc/deep/*`)

切片 [17-deep-gc](slices/17-deep-gc.md)。前缀延续 §5 的 `/api/v1/admin/` 分组,和 §9
浅 GC 同一个 `/gc/` 命名空间下新增两个接口。**两者都要求 `requireSuperAdmin`**(401
`NOT_AUTHENTICATED`/403 `ACCOUNT_DISABLED`/403 `FORBIDDEN`,后者消息统一为"只有超级
管理员能执行此操作")。

深 GC 弥补浅 GC"zone 里只要还剩一份存活内容就永远回收不了"的局限:管理员先按存活率
阈值查询有多少个已写满(`full`)的 zone 低于这个阈值(候选),再指定本次执行数量,同步
把选中 zone 里仍然存活的段搬到别处腾空后 Reset。切片
[18-orphan-zone-reclaim](slices/18-orphan-zone-reclaim.md)起,候选池还包含任何存在
"孤儿字节"(zone 真实物理大小超过 DB 已知最高水位,不管是否已写满)的 zone,不受
`threshold` 限制、无条件候选——管理员对此无感,查询/执行接口的请求响应形状不变。

### 11.1 `GET /api/v1/admin/gc/deep/candidates`

只读查询:给定存活率阈值,返回符合条件的候选 zone 数量和预计释放空间。不获取写入/GC
用的全局锁(和 §10 Zone 用量同一个"纯展示,不值得排队等一次真实写入"的理由)。

查询参数:

| 参数 | 说明 |
| :--- | :--- |
| `threshold` | 必填,1–99 之间的整数百分比。候选 = 已写满且"现存存活字节 ÷ zone 容量"严格低于这个阈值的 zone,**并集**任何存在孤儿字节的 zone(不受这个阈值限制,见 [18-orphan-zone-reclaim](slices/18-orphan-zone-reclaim.md)) |

成功响应 `200`,两种形状:

```json
{ "available": true, "candidateZones": 340, "estimatedBytes": 91268055040 }
```

```json
{ "available": false }
```

`available=false` 对应零个或多个 `status=ok` 已登记设备,是正常空态(和 §10 同一个语义),
不是错误,响应体只有这一个字段。`estimatedBytes = candidateZones × devices.zone_size_bytes`,
和 §9.1 `bytesReclaimed`/§10.1 `reclaimableBytes` 同一个口径:回收拿回的是整个 zone 的
容量。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_THRESHOLD` | `threshold` 缺失、不是整数,或不在 1–99 范围内 |
| 401 | `NOT_AUTHENTICATED` | 未登录/会话失效 |
| 403 | `FORBIDDEN` | 已登录但不是超级管理员 |
| 500 | `INTERNAL_ERROR` | 设备扫描或数据库查询失败 |

### 11.2 `POST /api/v1/admin/gc/deep/run`

执行一次深度回收:给定存活率阈值和本次执行数量,同步跑完账本清理→重新计算候选池→
逐个迁移的三步算法,返回执行结果。响应体自切片
[45-gc-execution-progress](slices/45-gc-execution-progress.md)起从一次性 JSON 改成
分块 NDJSON 流,边执行边下发进度,和 §9.1 浅 GC 同一套机制。

请求体:

```json
{ "threshold": 50, "count": 20 }
```

`threshold` 规则同 §11.1;`count` 必填,≥1 的整数,不设上限——耗时由管理员通过这个数字
自己控制,超过实际候选数不是错误,按实际候选数处理。

**本次实际要处理的候选数量为 0 时**(候选池为空,或还没进入第 3 步就已经确定没有候选
需要处理),走一次性 JSON,响应形状和切片 45 之前完全一样,`Content-Type:
application/json`:

```json
{ "reclaimed": 0, "bytesReclaimed": 0, "failed": false }
```

**实际要处理的数量大于 0 时**,响应变成 `200` + `Content-Type: application/x-ndjson`
的分块流,每行一个 JSON 对象、`\n` 分隔:

- `{ "type": "progress", "done": 0, "total": 20 }` —— `total` 是服务端算出的实际处理
  数量(`min(count, 候选池大小)`,可能比请求里的 `count` 小,调用方要以这里报的
  `total` 为准),第一条 `done:0` 建立分母之后每处理完一个候选 zone(不管是否真的被
  物理 Reset)再来一条,`done` 递增。深 GC 不需要浅 GC 那种"scanning"不确定态——
  `count` 是管理员自己填的,一开始就知道分母。
- 终止行,只出现一次,永远是最后一行,字段和上面的一次性 JSON 形状完全一样:
  - 成功:`{ "type": "result", "reclaimed": 20, "bytesReclaimed": 5368709120, "failed": false }`
  - 中途失败(`reclaimed`/`bytesReclaimed` 是已经成功的部分,不整体回滚):
    `{ "type": "result", "reclaimed": 12, "bytesReclaimed": 3221225472, "failed": true, "failedAtIndex": 13, "errorMessage": "…" }`

`failedAtIndex`(候选池排序后第几个,1-based——孤儿 zone 分组排最前面,组内以及非孤儿候选
内部都按存活字节升序,见 [18-orphan-zone-reclaim](slices/18-orphan-zone-reclaim.md)
§3.1)/`errorMessage` 只在
`failed=true` 时下发(`omitempty`);`errorMessage` 截断到 2000 字节,和 §6.7 格式化接口
`FORMAT_FAILED` 同一个先例。深 GC 一旦进入第 3 步的处理循环,中途失败也只通过终止行的
`failed`/`failedAtIndex`/`errorMessage` 表达,不需要单独的 `"error"` type(和 §9.1
浅 GC 的区别——deep GC 从切片 17 起就没有"失败整体报 500"这条先例)。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_THRESHOLD` | 同 §11.1 |
| 400 | `INVALID_COUNT` | `count` 缺失、不是整数,或小于 1 |
| 401 | `NOT_AUTHENTICATED` | 未登录/会话失效 |
| 403 | `FORBIDDEN` | 已登录但不是超级管理员 |
| 409 | `NO_WRITABLE_DEVICE` | 零个或多个 `status=ok` 已登记设备——这一步之前(还没开始处理任何候选 zone)的前置检查 |
| 409 | `GC_ALREADY_RUNNING` | 已经有一个浅/深 GC 在执行中,同 §9.1(2026-09-13 补充) |
| 500 | `INTERNAL_ERROR` | 账本清理或候选池计算阶段的数据库错误,同样发生在真实处理任何候选 zone 之前 |

**一旦流式响应已经开始(已经写出过第一行进度),响应恒为 `200`**——只有在这之前的
失败才会体现为 400/401/403/409/500。

## 12. `POST /api/v1/auth/change-password`

切片 [19-web-change-password](slices/19-web-change-password.md)。修复"管理员用 §5.5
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

## 13. 失败消息通知接口(`/api/v1/messages/*`)

切片 [24-write-failure-notifications](slices/24-write-failure-notifications.md)/
[37-s3-scheduled-sync](slices/37-s3-scheduled-sync.md)。`zonevaultd` 在
`internal/zonewrite` 静默丢弃写入/落地失败(DEPLOYMENT.md §2.0)、或后台定时同步
(§17.10)失败时各插入一条消息,给触发失败的用户一个前台可见入口——之前只有服务器
日志能看到。

鉴权是 `requireAuthenticated`,和 §7 同一档:只要求会话有效,不要求 `is_admin`。每个用户
只能看到/操作自己的消息,不接受调用方指定别的用户;§7 开头列出的 `401 NOT_AUTHENTICATED`/
`403 ACCOUNT_DISABLED` 同样适用,以下各节不再重复列出。响应体不含原始系统错误文本——`kind="write_failure"`
只有路径和时间,前端固定拼"文件 `<path>` 上传失败，请重新上传"这句友好文案(第 1 节
决策);`kind="sync_failure"`(切片 37 新增)只有目标描述和时间,前端固定拼"同步目标
`<detail>` 自动同步失败，请前往"同步"页面查看详情"。两种 `kind` 的 `path`/`detail`
字段互斥出现(`omitempty`)。

### 13.1 `GET /api/v1/messages`

列出当前用户的全部消息(两种 `kind` 混在同一个列表里),按时间倒序,不分页(预期消息量
很小)。

```json
{
  "items": [
    { "id": "01926e43-37d5-76e1-b4c8-c5d6e7f8091a", "kind": "write_failure", "path": "/项目归档/2024Q3 季度报表.xlsx", "createdAt": "2026-09-04T02:32:00Z", "read": false },
    { "id": "01926e43-48e6-77f2-c5d9-d6e7f8091a2b", "kind": "sync_failure", "detail": "backup-nas ↔ my-offsite-backup", "createdAt": "2026-09-10T08:11:00Z", "read": false }
  ],
  "unreadCount": 2
}
```

### 13.2 `POST /api/v1/messages/read-all`

把当前用户全部未读消息标记已读,消息本身保留(不删除)。前端展开消息面板的瞬间调用。无
请求体,成功 `204`。

### 13.3 `DELETE /api/v1/messages`

删除当前用户的全部消息记录("清空"按钮)。当前没有任何消息也一样成功(幂等)。无请求体,
成功 `204`。

## 14. S3 密钥与桶管理接口(`/api/v1/s3/*`)

切片 [25-s3-endpoint-and-buckets](slices/25-s3-endpoint-and-buckets.md)。这一组接口和
第 1 节的通用约定完全一致(`/api/v1/` 前缀、JSON、同一个错误信封、`zv_session` Cookie 鉴权),
管理的是第 15 节原生 S3 协议端点要用到的访问密钥和桶绑定关系,两者是同一份数据的两个入口。

鉴权是 `requireAuthenticated`,和 §7/§13 同一档:只要求会话有效,不要求 `is_admin`。每个
用户只能看到/操作自己的密钥和桶,不接受调用方指定别的用户;§7 开头列出的 `401
NOT_AUTHENTICATED`/`403 ACCOUNT_DISABLED` 同样适用,以下各节不再重复列出。

### 14.1 `GET /api/v1/s3/credentials`

列出当前用户的全部密钥,按创建时间倒序。**响应体不含 `secretAccessKey` 字段**——secret
只在创建那一次的响应里出现一次,之后任何接口都不会再吐出它。

```json
{
  "items": [
    { "id": "01926e43-04a2-73b1-8195-92a3b4c5d6e7", "accessKeyId": "AKZV1A2B3C4D5E6F", "note": "备份服务器", "createdAt": "2026-09-04T02:32:00Z", "lastUsedAt": "2026-09-04T10:00:00Z" }
  ]
}
```

`lastUsedAt` 在从未被 SigV4 验签使用过之前是 `null`。

### 14.2 `POST /api/v1/s3/credentials`

生成一对新密钥,`note`(可选,≤64 字符)是备注。

```json
{ "note": "备份服务器" }
```

成功 `201`,响应体**唯一一次**包含明文 `secretAccessKey`:

```json
{ "id": "01926e43-04a2-73b1-8195-92a3b4c5d6e7", "accessKeyId": "AKZV1A2B3C4D5E6F", "secretAccessKey": "…64 位十六进制…", "note": "备份服务器", "createdAt": "2026-09-04T02:32:00Z" }
```

失败:`400 INVALID_REQUEST`(`note` 超过 64 字符)。

### 14.3 `DELETE /api/v1/s3/credentials/{id}`

撤销一个密钥,立即生效——第 15 节的独立监听器用这个密钥签名的后续请求会被拒绝。成功
`204`。失败:`404 NOT_FOUND`(`id` 不存在或不属于当前用户)。

### 14.4 `GET /api/v1/s3/buckets`

列出当前用户绑定的全部桶,按创建时间倒序。`rootPath` 是绑定目录**当前**的虚拟路径,实时
计算,不是建桶时的快照——绑定目录被改名/移动后(只要移动的不是目录本身,见 14.6 节的删除/
移动保护),这里会反映最新位置。

```json
{
  "items": [
    { "id": "01926e43-15b3-74c1-92a6-a3b4c5d6e7f8", "name": "backup-nas", "rootFileId": "01926e43-26c4-75d1-a3b7-b4c5d6e7f809", "rootPath": "/备份", "createdAt": "2026-09-04T02:32:00Z" }
  ]
}
```

### 14.5 `POST /api/v1/s3/buckets`

切片 31 为 §14.4 列表每项和本接口成功响应增加必填布尔字段
`publicRead`；创建响应固定为 `false`，列表返回当前值。其它字段保持不变。

把一个**已存在**的目录绑定成一个新桶。`rootFileId` 是该目录在"全部文件"里的 `files.id`。

```json
{ "name": "backup-nas", "rootFileId": "01926e43-26c4-75d1-a3b7-b4c5d6e7f809" }
```

成功 `201`:

```json
{ "id": "01926e43-15b3-74c1-92a6-a3b4c5d6e7f8", "name": "backup-nas", "rootFileId": "01926e43-26c4-75d1-a3b7-b4c5d6e7f809", "rootPath": "/备份", "createdAt": "2026-09-04T02:32:00Z" }
```

失败:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_BUCKET_NAME` | 桶名不满足格式规则:3–63 位,仅小写字母/数字/`.`/`-`,不能以 `.`/`-` 开头或结尾,不能形如 IP 地址 |
| 404 | `FOLDER_NOT_FOUND` | `rootFileId` 不存在、不属于当前用户,或不是文件夹 |
| 409 | `BUCKET_NAME_TAKEN` | 桶名已被占用(全局唯一,不分用户——原生协议是路径风格寻址,没有用户前缀) |
| 409 | `FOLDER_ALREADY_BOUND` | 该目录已经绑定给了另一个桶(一个目录最多绑一个桶) |
| 409 | `FOLDER_NESTED_CONFLICT` | 该目录和当前用户名下另一个已绑定目录存在包含关系(互为祖先/子孙) |

### 14.6 `DELETE /api/v1/s3/buckets/{id}`

解绑一个桶——**只删除绑定关系,不删除目录或目录里的文件,不要求目录为空**。解绑后目录和
文件在"全部文件"里原样可见。成功 `204`。失败:`404 NOT_FOUND`(`id` 不存在或不属于当前
用户)。

这个桶如果配置了 S3 同步目标(§17),在删除绑定关系的**同一个事务里**连带删除这个同步目标
及其全部同步基线(切片 [50-bucket-unbind-sync-cascade](slices/50-bucket-unbind-sync-cascade.md));
外部桶里的对象不受影响。连带删除失败时整个事务回滚、桶不会被解绑,按 `500 INTERNAL_ERROR`
返回。前端解绑弹窗打开时用 §17.1 按 `bucketId` 查出同步目标,在确认之前提示这一后果。

这条解绑接口和第 15 节原生协议的 `DeleteBucket` 是两个独立入口、语义刻意不同:原生协议
遵守 S3 规范,要求桶必须为空才能删除,非空返回标准错误码 `BucketNotEmpty`。

### 14.7 桶根目录的删除/移动保护

一个目录一旦被绑定成桶的根目录,`internal/files.Service` 就会拒绝任何会摧毁或移动这个
节点的操作:`POST /api/v1/files/{id}/move`、`POST /api/v1/files/batch/move`、
`DELETE /api/v1/files/{id}`、`POST /api/v1/files/batch/delete`(§7)对这个节点(或它的
祖先——递归删除会连带摧毁子树里的桶根目录)一律返回 `400 FOLDER_BOUND_AS_BUCKET`。必须
先用 14.6 节的接口解绑,才能删除或移动这个目录。移动操作只保护"被移动节点自己就是桶根"
这一种情况,不保护"移动一个桶根的祖先目录"这种更外层的场景(docs/slices/25 §3.4 已确认
的范围)。

切片 [34-folder-share-links](slices/34-folder-share-links.md) 把同一条保护复用到
`POST`/`DELETE /api/v1/files/{id}/share`(§7.14/§7.15):对桶根目录调用生成/取消分享
同样返回 `400 FOLDER_BOUND_AS_BUCKET`——桶已经有专门的公开读机制(§14.8),不允许
目录分享和桶公开读同时作用于同一批数据。

Web UI"全部文件"页面对桶根目录的删除/移动按钮呈禁用态并带提示,避免用户先在界面上尝试
再看到这个错误码。

### 14.8 `PUT /api/v1/s3/buckets/{id}/public-read`

[切片 31](slices/31-s3-bucket-public-read.md)。仅当前用户可设置自己桶的
公开读状态，沿用 Session Cookie 鉴权，不接受指定所有者。

请求：`{ "publicRead": true }`，关闭传 `false`。必须是单个 JSON 对象且仅含一个
`publicRead` 布尔字段；缺失、null、类型错误、未知/重复字段、尾随非空白内容、超出
4096 字节上限均返回 `400 INVALID_REQUEST`。

成功：`200 { "id": "<桶UUID>", "publicRead": true }`。明确设置目标值，重复设置幂等成功；
事务提交后才返回成功，不修改任何文件的单独公开标记。

失败：`401 NOT_AUTHENTICATED`（会话失效）、`404 NOT_FOUND`（ID 非法、桶不存在或不属于
当前用户）、`500 INTERNAL_ERROR`（内部错误），均使用 Web JSON 错误信封。网络失败或内部
错误时不能保证未保存，前端重新查询 §14.4 核对状态，重试仍提交同一目标。

## 15. S3 原生协议端点(独立监听器,非 `/api/v1/`)

切片 [25-s3-endpoint-and-buckets](slices/25-s3-endpoint-and-buckets.md)(桶级操作、
只读对象列表)、[26-s3-object-read-write](slices/26-s3-object-read-write.md)
(`PutObject`/`GetObject`/`HeadObject`/`DeleteObject`)和
[28-range-reads](slices/28-range-reads.md)(`GetObject`/`HeadObject` 的 Range/条件
请求支持)。**这一节描述的端点不遵守第 1
节的通用约定**:不在 `/api/v1/` 之下,监听在 `config.json` 的 `s3.listen_addr` 配置的
独立端口上(不配置则完全不监听,见 DEPLOYMENT.md §3),请求/响应体是 S3 标准 XML 信封而
不是 JSON,鉴权是 AWS Signature Version 4(SigV4)而不是 `zv_session` Cookie。目标是让
`aws-cli`/`rclone`/备份软件/应用 SDK 等标准 S3 客户端可以直接读写 ZoneVault。

**架构**:一个桶绑定一个已存在的目录(14.5 节),桶内对象就是该目录下的 `files` 树节点
本身——同一份数据,S3 客户端传进来的文件在 Web UI 里直接可见,反之亦然。

**签名鉴权**:`Authorization` 头按 SigV4 解出 `access key id` → 查 14.1 节的密钥表拿
`user_id`+`secret_access_key` 明文 → 按标准算法重算签名并比对。支持三种请求体声明形态:
`UNSIGNED-PAYLOAD`、直接给出内容 sha256 哈希、`STREAMING-AWS4-HMAC-SHA256-PAYLOAD`
(aws-chunked 分块编码,逐块验签)。**验签失败一律返回 `403 SignatureDoesNotMatch`**,不
区分空认证头/密钥不存在/签名不匹配等具体原因。完全没有认证信息的请求按下方
“桶级匿名公开读”规则处理（切片 31），不再一律报签名错误。

**只支持 `Authorization` 头签名，不支持预签名 URL（查询串签名）。** 带
`X-Amz-Algorithm`/`X-Amz-Credential`/`X-Amz-Signature`/`X-Amz-Expires` 等查询参数
（或旧式 `AWSAccessKeyId`/`Signature`/`Expires`）的请求一律返回
`403 SignatureDoesNotMatch`，`Message` 为 `Query authentication is not supported.`，
不会被降级当成匿名请求处理。这意味着 `aws s3 presign` 生成的链接、以及任何依赖预签名
分享单个对象的用法，对这个端点都不可用；要把单个对象公开出去，用
[31-s3-bucket-public-read](slices/31-s3-bucket-public-read.md) 的桶级匿名公开读，或
§16 的分享链接。查询参数验签需要单独实现，切片 31 §1 已确认当时不做。

错误信封(S3 标准形状,状态码按 `Code` 决定):

```xml
<?xml version="1.0" encoding="UTF-8"?>
<Error><Code>NoSuchBucket</Code><Message>The specified bucket does not exist.</Message><Resource>/mybucket</Resource></Error>
```

| 方法 + 路径 | 说明 |
| :--- | :--- |
| `GET /` | `ListBuckets`——仅列当前签名用户自己的桶 |
| `PUT /{bucket}` | `CreateBucket`——在当前用户根目录下新建一个同名文件夹并绑定;已存在且是自己的桶视为幂等成功。`400 InvalidBucketName`/`409 BucketAlreadyExists` |
| `HEAD /{bucket}` | `HeadBucket`——存在性探测,仅限当前用户自己的桶,否则 `404`(无响应体) |
| `DELETE /{bucket}` | `DeleteBucket`——**遵守 S3 规范,桶必须为空才能删除**,非空返回 `409 BucketNotEmpty`。和 14.6 节的 Web 解绑是两条独立入口,互不影响;和 14.6 节一样在同一个事务里连带删除这个桶的 S3 同步目标及其基线(切片 50),响应不变 |
| `GET /{bucket}?list-type=2` | `ListObjectsV2`——支持 `prefix`/`delimiter`/`max-keys`/`continuation-token`/`start-after`,按 UTF-8 字节序排序,目录节点产生 `CommonPrefixes`。不带 `list-type` 参数时按同一逻辑处理 |
| `GET /{bucket}?location` | `GetBucketLocation`——固定返回空 region(本地部署没有区域概念) |
| `GET /{bucket}?versioning` | `GetBucketVersioning`——固定返回"未启用"的合法空文档 |
| `GET /{bucket}?acl` 等其它子资源 | `acl`/`cors`/`lifecycle`/`policy`/`tagging`/`notification`/`replication`/`encryption`/`website`/`logging`/`requestPayment`/`accelerate`/`uploads`/`versions` 等统一返回标准 `501 NotImplemented`,不静默返回 200 空文档 |
| `PUT /{bucket}/{key}` | `PutObject`——见下方"对象写入模型"。目标路径中间目录不存在时隐式创建;`key` 校验规则见 14.5 节(`a//b`、开头 `/`、单段超 255 字符 `400 InvalidArgument`;和已存在的同名文件/文件夹冲突同样 `400 InvalidArgument`) |
| `GET /{bucket}/{key}` | `GetObject`——下载对象内容,响应头带 `ETag`/`Content-Length`/`Last-Modified`/`Accept-Ranges`。目标不存在或是一个目录前缀返回 `404 NoSuchKey`;内容所在设备当前不可用返回 `503 ServiceUnavailable`。**支持标准 HTTP Range/条件请求**(切片 [28-range-reads](slices/28-range-reads.md),单段/多段 Range、`If-Range` 等,详见 §7.5) |
| `HEAD /{bucket}/{key}` | `HeadObject`——同 `GetObject` 的错误/响应头语义,不返回响应体 |
| `DELETE /{bucket}/{key}` | `DeleteObject`——复用 Web UI 同一套回收站(`Files.Delete`),删除的对象可在 Web UI 里还原。目标 key 不存在按 S3 规范静默返回 `204`(天然幂等,不是 `404`) |
| `POST /{bucket}/{key}?uploads` | `InitiateMultipartUpload`(切片 39)——新建一次分段上传会话,返回 `UploadId`,详见下方"分段上传"小节 |
| `PUT /{bucket}/{key}?partNumber=N&uploadId=X` | `UploadPart`(切片 39)——上传一个分段,`handlePutObject` 按有没有这两个查询参数分流,不是独立路由,详见下方"分段上传"小节 |
| `POST /{bucket}/{key}?uploadId=X` | `CompleteMultipartUpload`(切片 39)——请求体是 XML 分段列表,按顺序拼接完成,详见下方"分段上传"小节 |
| `DELETE /{bucket}/{key}?uploadId=X` | `AbortMultipartUpload`(切片 39)——放弃一次进行中的分段上传,`handleDeleteObject` 按有没有 `uploadId` 分流,详见下方"分段上传"小节 |
| `GET /{bucket}?uploads`、`GET /{bucket}/{key}?uploadId=`(`ListMultipartUploads`/`ListParts`)及其它未识别的路径/方法组合 | 统一返回标准 `501 NotImplemented`(切片 39 §1.4 决策 3 已确认不做这两个只读列表接口) |

**对象写入模型(`PutObject`,切片 26 §1.4 决策 1)**:请求体流式落本地上传缓存(边落盘边
算 `sha256`/`md5`)、插入 `upload_tasks` 队列任务(`overwrite=true`,见 SCHEMA.md §3.5)
后立即对客户端
返回 `200`+`ETag`,**不等待后台 worker 真正把字节写进 zone**——把"字节落进本地缓存"视为
S3 协议层面的写入成功。这意味着紧接着的 `GetObject`/`HeadObject`/`ListObjectsV2` 存在一个
短暂(通常 1-2 秒,理论上在队列积压时无上界)的读己之写不一致窗口:写完之后立刻读可能还看
不到刚写的内容。这是已知的、明确记录的权衡(复用既有异步队列,不新增同步写入路径),不是
bug;`aws-cli`/`rclone` 等同步/备份场景的典型使用方式不依赖立即读到刚写的内容。同一个窗口
里对刚 `PUT`、还没落地的 key 发 `DeleteObject`,会按上表的幂等规则静默返回 `204` 而实际删
不到任何东西(那一刻这个 key 还解析不到对象),该对象随后照常落地并留在桶里——"上传后立刻
删除"这种用法要等对象可见(`HeadObject` 返回 `200`)之后再删。PUT 覆盖一
个已存在的 key 时,被覆盖的旧内容不进回收站,直接变成孤儿内容交给既有 GC 机制回收。

`ListObjectsV2`/`PutObject`/`GetObject`/`HeadObject` 的 `ETag` 都是内容的 MD5(小写十六
进制,双引号包裹,`zone_contents.md5` 列,切片 25 §2.1 遗留的空 ETag 缺口已在切片 26 补
上);升级前已存在的历史内容没有 md5,`ListObjectsV2` 输出空字符串 `""` 作为 `ETag`,
`GetObject`/`HeadObject` 则不带 `ETag` 响应头(不是带空字符串)。

### 分段上传(切片 39)

支持 `InitiateMultipartUpload`/`UploadPart`/`CompleteMultipartUpload`/
`AbortMultipartUpload` 四个核心动作,让超过 `s3.max_object_bytes`(默认 5 GiB)的大
文件也能上传成功,`aws-cli`/`rclone`/`restic` 等标准客户端会自动在超限时切换到分段
上传。`ListMultipartUploads`/`ListParts` 两个只读列表接口不做,继续落到上表最后一行
的 `501 NotImplemented`(切片 [39-s3-multipart-upload](slices/39-s3-multipart-upload.md)
§1.4 决策 3)。

- **分段暂存**:每个分段各自流式落到 `upload_cache.dir` 下专属的暂存子目录,不参与
  现有按内容寻址的去重机制,配额仍复用同一个 `upload_cache.max_bytes` 记账。单个分段
  大小上限复用 `s3.max_object_bytes`,**分段上传对象的总大小不受这个值限制**;真正的
  上限是 S3 协议本身(单次最多 10000 个分段)和磁盘配额背压。
- **完成时的拼接**:`CompleteMultipartUpload` 按分段号顺序重新读取全部分段、拼成一个
  逻辑流,复用和 `PutObject` 完全相同的落缓存→入队→异步写 zone 三步(见上方"对象写入
  模型"),包括同样的读己之写窗口。成功后对象的 `ETag` 是拼接后内容的真实 MD5(不是
  真实 S3 规范里的复合 ETag 格式,切片 39 §1.4 决策 2 已确认的取舍),和非分段上传的
  对象完全一致。
- **会话不跨重启存活**:`zonevaultd` 启动时清空全部进行中的分段上传会话(元数据行和
  暂存文件),客户端对一个重启前的 `uploadId` 操作会收到标准 `404 NoSuchUpload`,标准
  客户端的应对是重新发起一次 `InitiateMultipartUpload`。
- **配额峰值**:`Complete` 阶段"已上传的全部分段"和"正在拼接的新文件"会短暂同时计入
  配额,峰值接近对象大小的 2 倍,不是 1 倍——`upload_cache.max_bytes` 需要按这个量级
  留余量,见 DEPLOYMENT.md §3 的运维提示。
- **错误码新增**:`NoSuchUpload`(404,`uploadId` 不存在或和当前签名用户/桶/key 不
  匹配)、`InvalidPart`(400,`Complete` 请求里某个分段查不到或 `ETag` 不匹配)、
  `InvalidPartOrder`(400,分段号不是严格递增)。

### 桶级匿名公开读（切片 31）

只对独立 S3 监听器的对象 GET/HEAD 放开：`/{bucket}/{key}`。出现 Authorization 头
（即使为空）必须验签，失败不能降级匿名；查询参数中的 SigV4/旧式 S3 认证字段也不能被
当成匿名请求，本项目不支持查询参数验签，返回 `403 SignatureDoesNotMatch`。
有效签名请求仍按原有所有者权限和响应契约处理。

完全匿名请求按桶的 `public_read` 判断：桶不存在、未公开或已解绑均为 `403 AccessDenied`，
桶内不存在的 key 或目录为 `404 NoSuchKey`；先校验桶公开权限，再定位对象。只允许访问
绑定目录中的文件。非法 key/路径（空段、`.`、`..`、超长等）返回 `400 InvalidArgument`，
不会先重定向清理路径。格式错误可以在授权前拒绝。

匿名桶列表、对象列表、桶 HEAD、写入和删除返回 `403 AccessDenied`。匿名对象 GET/HEAD
通过桶公开权限检查后，带查询参数一律返回 `501 NotImplemented`；不支持 ACL、版本、
响应头覆盖或缓存破坏参数。Range/条件请求使用请求头，不受这个限制。

成功响应按文件后缀识别 `Content-Type`，未知类型为 `application/octet-stream`，
`Content-Disposition: inline; filename*=UTF-8''<编码后的文件名>`；保留 S3 MD5 ETag
（缺失时省略）、Last-Modified、Content-Length、Accept-Ranges 等。Range/条件响应继续由
ServeContent 处理，可能为 `206/304/412/416`。HEAD 无响应体，不承诺与带 Range 的 GET
使用相同状态码。

设备不可用返回 `503 ServiceUnavailable`，查询失败或内容元数据异常返回 `500 InternalError`。
GET 错误使用 S3 XML，`416` 同样是 S3 XML 错误信封（`<Code>InvalidRange</Code>`，并按
RFC 9110 §14.4 保留 `Content-Range: bytes */<total>`，切片 28 §8 的修复，签名读取和
匿名读取共用同一条路径）；所有 HEAD 错误仅状态码、无响应体。
匿名响应包括错误响应均设置 `Cache-Control: no-cache`，回源先校验权限，再判断条件请求，
关闭后即使携带旧 ETag 也不能得到 304。无法撤回已下载或被外部缓存保留的副本。

新建桶默认关闭；关闭桶不改变 §16 单文件分享，解绑后重新创建同名桶不继承公开状态。

## 16. 分享内容访问(独立路由,非 `/api/v1/`)

切片 [33-file-share-links](slices/33-file-share-links.md),替代切片 29 的
`/public/files/{id}`;切片 [34-folder-share-links](slices/34-folder-share-links.md)
把同一路由前缀放开到支持文件夹递归浏览。**这一节描述的端点不遵守第 1 节的
通用约定**:无认证(不校验 `zv_session`),文件内容的响应不是
`{error:{code,message}}` JSON 信封而是标准 HTTP 状态+纯文本/二进制内容;
目录清单的响应是普通 JSON 但同样没有 `{error:...}` 信封,错误态一律纯文本
——这条路由面向的是浏览器地址栏、`<img>` 标签、CDN 回源、以及 §16.3 的前端
浏览页面自身发起的 `fetch`,不是本项目自己鉴权后的 API 客户端。和
`/api/v1/`、Web UI 的 `/` 平级注册在同一个监听端口上(`config.json` 的顶层
`listen_addr`),不需要像 S3 协议(§15)那样单独配置端口。

| 方法 + 路径 | 说明 |
| :--- | :--- |
| `GET /public/s/{token}` | `{token}` 对应的分享根节点本身(文件或文件夹) |
| `GET /public/s/{token}/{path...}` | 从分享根节点按 `path` 逐级向下按名字查找(仅当根节点是文件夹时有意义) |

`{token}` 不存在、对应的节点已不存在、分享已过期(按当前时间和
`file_shares.expires_at` 比较,读时判定,不等实际清理)、`path` 中任意一段
按名字找不到、或者 `path` 没走完就落在了一个文件上(文件没有子节点)——
以上情况统一返回 `404`(标准库 `http.NotFound`,纯文本 `404 page not found`),
不区分,避免通过响应差异探测出"这个 token/路径曾经有效"。

### 16.1 目标解析到文件:原始内容

内容所在设备当前不可用返回 `503`(纯文本)。成功响应:`Content-Type`/
`Content-Disposition` 按 §7.5"预览"小节同一张服务端白名单判定——命中
(图片/视频/音频/PDF/文本)用真实类型 + `Content-Disposition: inline;
filename*=UTF-8''<真实文件名>`(**不是** `attachment`——图床场景要求浏览器
直接内联展示图片,不弹下载框;和 §7.5 不带 `disposition` 参数时"强制下载"
的默认语义刻意不同);未命中白名单(含 html/htm/xhtml/svg)一律回退成
`application/octet-stream` + `attachment`,只能下载。响应体是真实 zone
内容,按 `content_id` 从 zonefs 读出。

**历史缺口(已修复,分支 `fix/shared-content-inline-mime-whitelist`)**:
上线时曾无差别用 `mime.TypeByExtension` 猜类型再无条件 `inline` 返回,
`html`/`svg` 也会被浏览器当成可执行文档解析——这条路由本身无认证,访问者
(包括点开链接的登录用户)的浏览器会在 ZoneVault 自己的 Origin 下执行分享
者上传的任意脚本,存在越权调用同源接口的风险。修复后改成和 §7.5 预览
共用同一张白名单,不再无差别 inline。

支持标准 HTTP Range/条件请求,行为和 §7.5 的 Web 下载完全一致(同样复用
`net/http.ServeContent`,见切片 [28-range-reads](slices/28-range-reads.md)):带
`Range`/`If-Range`/`If-Match`/`If-None-Match`/`If-Modified-Since`/
`If-Unmodified-Since` 时可能返回 `206`/`304`/`412`/`416`,响应始终带
`Accept-Ranges: bytes`。和 §7.5 一样**下发 `ETag`**(内容 md5 的强校验器,切片
[52-web-download-etag](slices/52-web-download-etag.md)),实体标签条件头的行为、以及历史
内容没有 md5 时不带 `ETag` 的例外,都与 §7.5 写明的完全一致。`416` 响应体是标准库纯文本(响应头仍带
`Content-Range: bytes */<total>`)——这条路由和 §7.5 的 Web 下载一样,是给浏览器用的
下载链接,没有 S3 协议错误信封的约定要遵守,所以维持标准库行为。§15 的 `GetObject`
原本是同一个标准库行为,但它要守 S3 协议一致性,已在切片 28 §8 改成 XML 信封。

### 16.2 目标解析到文件夹:目录清单 JSON(切片 34 新增)

成功 `200`,`Content-Type: application/json; charset=utf-8`:

```json
{
  "rootName": "项目文档",
  "name": "2026-Q3",
  "items": [
    { "name": "子文件夹", "type": "folder" },
    { "name": "预算.txt", "type": "file", "sizeBytes": 88, "modifiedAt": "2026-09-08T13:35:00Z" }
  ]
}
```

`rootName` 是分享根节点(`{token}` 本身对应的节点,不是当前这一层)的真实
名字——根节点的名字不出现在 `path` 里(`path` 只由"往下钻"的子节点名字
组成),前端拼面包屑"根目录名 / ... / 当前目录名"需要这个字段。`name` 是
当前这一层(即 `path` 解析到的目标节点)的名字,裸 `{token}` 请求时
`rootName == name`。`items` 只列出**这一层**直接子节点(不递归展开整棵
子树,下一层由前端携带更长的 `path` 再发一次请求),排序规则和 §7.1
"我的文件"列表一致:文件夹在前、按名称排序。文件夹条目没有
`sizeBytes`/`modifiedAt`。不返回 `id`/`share` 等内部字段——访问者的整个
导航过程只按名字走,子树里某个文件/文件夹自己另外持有的独立分享记录也
不在这个清单里体现(两者互不影响)。

### 16.3 前端浏览页面 `/shared/{token}[/path...]`(切片 34 新增,非本节 API,供参照)

文件夹的 `share.url`(§7.14)指向的是这个前端路由,不是 §16.2 的 JSON 接口
本身——Web UI 里新增的无认证 React 路由,内部用 §16.2 的接口取数据渲染
面包屑+文件/文件夹列表,子文件夹可点击继续下钻,文件行的"下载"直接链接
到 §16.1 的 URL。这个路由和 `/api/v1/`、`/public/s/` 一样在同一个监听
端口上,由现有 SPA 兜底路由(不匹配任何后端路由的路径均返回前端
`index.html`)自然承载,后端未新增路由注册。

## 17. S3 桶双向同步接口(`/api/v1/s3-sync/targets*`)

切片 [36-s3-bucket-sync](slices/36-s3-bucket-sync.md)/[37-s3-scheduled-sync](slices/37-s3-scheduled-sync.md)。
让 `zonevaultd` 主动把已绑定的本地 S3 桶和一个外部 S3 兼容端点(AWS S3/MinIO/Ceph RGW
等)双向镜像同步,不依赖 `rclone`/`aws-cli`/`mc` 等外部程序,客户端角色用
`aws-sdk-go-v2`(ZoneVault 自己的第 15 节原生 S3 服务端角色不受影响,继续手写 SigV4)。

鉴权是 `requireAuthenticated`,和 §14 同一档:只要求会话有效,不要求 `is_admin`。每个
用户只能看到/操作自己的同步目标,不接受调用方指定别的用户;§7 开头列出的 `401
NOT_AUTHENTICATED`/`403 ACCOUNT_DISABLED` 同样适用,以下各节不再重复列出。

同步目标响应形状(列表/创建/编辑共用):

```json
{
  "id": "01926e43-15b3-74c1-92a6-a3b4c5d6e7f8",
  "bucketId": "01926e43-04a2-73b1-8195-92a3b4c5d6e7",
  "bucketName": "backup-nas",
  "endpoint": "https://s3.us-west-2.amazonaws.com",
  "remoteBucket": "my-remote-bucket",
  "region": "us-west-2",
  "scheduleEnabled": false,
  "scheduleIntervalMinutes": 120,
  "accessKeyId": "AKIAABCDEFGHIJKLMNOP",
  "lastSyncAt": "2026-09-09T10:33:00Z",
  "lastSyncFailed": false,
  "createdAt": "2026-09-04T02:32:00Z"
}
```

`secretAccessKey` 不在任何响应里回显(和 §14.1 `s3_credentials` 省略 secret 同一个
约定)。`lastSyncAt` 为 `null` 表示从未执行过同步——同时是判断"点立即同步走首次同步
路径(零删除并集)还是走带预览的常规路径"的依据,不单独存一列"状态"。执行失败
(含连接/认证/桶已解绑这类还没开始传输就失败的情况)同样刷新 `lastSyncAt` 并把
`lastSyncFailed` 置 `true`,见切片 [37 §7 修复记录](slices/37-s3-scheduled-sync.md)。`region` 留空
按 `us-east-1` 处理,列表/详情接口总是回显实际生效的值,不回显空字符串。
`scheduleEnabled`/`scheduleIntervalMinutes`(切片 37)是定时同步开关和间隔分钟数,
默认 `false`/`120`,具体行为见 §17.10。

### 17.1 `GET /api/v1/s3-sync/targets`

列出当前用户的全部同步目标,响应体 `{ "items": [...] }`,每项形状同上。

### 17.2 `POST /api/v1/s3-sync/targets`

新建同步目标。

```json
{
  "bucketId": "01926e43-04a2-73b1-8195-92a3b4c5d6e7",
  "endpoint": "https://s3.us-west-2.amazonaws.com",
  "remoteBucket": "my-remote-bucket",
  "region": "us-west-2",
  "scheduleEnabled": true,
  "scheduleIntervalMinutes": 120,
  "accessKeyId": "AKIAABCDEFGHIJKLMNOP",
  "secretAccessKey": "…"
}
```

`region` 选填,留空按 `us-east-1` 处理。`scheduleEnabled`/`scheduleIntervalMinutes`
选填,缺省 `false`/`120`;`scheduleEnabled=true` 时 `scheduleIntervalMinutes` 必须落在
30~10080(30 分钟~7 天)之间,`scheduleEnabled=false` 时不做范围校验(见 §17.10)。成功
`201`,响应体同上(带回显的 `bucketName`,不含 `secretAccessKey`)。

### 17.3 `PATCH /api/v1/s3-sync/targets/{id}`

编辑,请求体字段同 §17.2 但不含 `bucketId`(桶绑定不可更改,改桶等于换了同步范围,语义
上应删除重建)。`secretAccessKey` 留空 = 不修改已保存的值。成功 `200`,响应体同上。

### 17.4 `DELETE /api/v1/s3-sync/targets/{id}`

删除同步目标和它的全部基线快照行,不影响本地 `files`/zone 数据或外部 S3 已同步的对象。
成功 `204`。

### 17.5 `POST /api/v1/s3-sync/targets/test-connection`

新建场景测试连接,四个字段(`endpoint`/`remoteBucket`/`accessKeyId`/`secretAccessKey`,
`region` 选填)都必填。成功 `200`(空响应体),失败按 §17.7 的错误码返回。

### 17.6 `POST /api/v1/s3-sync/targets/{id}/test-connection`

编辑场景测试连接。请求体同 §17.5,但 `secretAccessKey` 可省略——省略时用该 `id` 已存库
的密钥代入,`endpoint`/`remoteBucket`/`region`/`accessKeyId` 仍然用请求体当前值(可能是
用户刚改过、还没保存的),不是库里的旧值。成功 `200`(空响应体)。

### 17.7 `GET /api/v1/s3-sync/targets/{id}/preview`

只比对不执行:复用 `run`(§17.8)同一套"列本地清单/列远端清单/读基线/算 diff"逻辑,只
统计计划中的动作,不上传/下载/删除任何对象,也不刷新基线或 `lastSyncAt`。不参与 §17.8
的并发保护——预览是纯读操作,和同一目标正在执行的 `run` 不冲突;两次调用之间外部状态
可能变化,数字允许有轻微误差(对齐 §11.1/§11.2 `candidates`/`run` 分离的先例)。

成功 `200`:

```json
{
  "isFirstSync": false,
  "uploaded": 3,
  "downloaded": 1,
  "deletedLocal": 0,
  "deletedRemote": 2,
  "conflicts": [
    { "key": "notes/plan.md", "conflictCopyKey": "notes/plan.conflict-remote-20260909103300.md" }
  ]
}
```

没有冲突时 `conflicts` 恒为 `[]`(不会是 `null`)。没有 `failed` 字段——预览还没有真正
尝试传输,无从谈起失败。

### 17.8 `POST /api/v1/s3-sync/targets/{id}/run`

执行一次同步,**阻塞至执行完成才返回**,响应体直接带最终结果(对齐 §11.2 深 GC 执行接口
"管理员指定数量、同步跑完、不做异步轮询"的先例,没有真实的分批进度上报机制)。调用方
要给这个请求配一个足够长的超时或不设超时,不能按普通接口的短超时处理。同一目标同时只
允许一次 `run` 在执行(进程内存态并发保护,`zonevaultd` 重启会清空,不持久化);不同
目标互不阻塞,运行期间不持有 [10-zone-write](slices/10-zone-write.md) 决策 7 的全局
写锁。

成功 `200`:

```json
{
  "isFirstSync": false,
  "uploaded": 3,
  "downloaded": 1,
  "deletedLocal": 0,
  "deletedRemote": 2,
  "conflicts": [
    { "key": "notes/plan.md", "conflictCopyKey": "notes/plan.conflict-remote-20260909103300.md" }
  ],
  "failed": [
    { "key": "big-video.mp4", "reason": "上传超时" }
  ]
}
```

`isFirstSync=true`(该目标从未成功同步过)时按**零删除并集**处理:两侧各自缺的对象
互相同步过去补齐,不删除任何一边任何内容,`deletedLocal`/`deletedRemote` 恒为 `0`;
成功后落基线快照,从下一次 `run` 起才启用真正的双向删除镜像语义。`conflicts`/`failed`
没有条目时恒为 `[]`,不会是 `null`(用户黑盒验收中发现并修复过的真实缺陷:早期实现
返回 `null`,前端按数组类型直接 `.length`/`.map()`,一次没有冲突和失败项的正常同步
——多数场景都会命中——返回后立刻抛异常,整页白屏,见 §6 记录)。冲突条目
(`conflicts`)是两侧相对基线都发生了修改且内容不一致的真正冲突,两侧原内容都保留,
`conflictCopyKey` 是新写入的、带来源和时间戳标记的冲突副本(真实文件,在"全部文件"
里可见,不单独建冲突历史表);失败条目(`failed`)是本次未能同步的对象(超出大小
限、网络错误等),不改动这些对象,下次同步会重新尝试。

大小上限只作用于"从外部桶拉取写回本地"这一方向([51-sync-large-object-pull](slices/51-sync-large-object-pull.md)):
`config.json` 的 `s3.sync_max_object_bytes` 是可选的显式硬顶,**不配置就没有独立上限**,
能不能拉完全由上传缓存配额(`upload_cache.max_bytes`)决定——拉取在下载之前就要按对象的
声明大小从这份配额里预占同样多的空间,配额比对象小就一定失败。两种情况都计入 `failed` 并在 `reason` 里说明是哪一种:"对象 X
超出配置的同步上限 Y"、"对象 X 放不进上传缓存(剩余 Y / 共 Z)……"。这个键和
`s3.listen_addr`、`s3.max_object_bytes` 都相互独立:桶同步不要求启用 S3 协议监听器,
拉取上限也不跟着单次 `PutObject` 的硬顶走。

拉取方向仍然没有分段下载和断点续传:一次 `GetObject` 流式落盘到上传缓存(不进内存),
中途断开整份作废,下次同步重新拉。[36-s3-bucket-sync](slices/36-s3-bucket-sync.md) §1.6
把分段下载记为原计划"切片 27"的范围,后来的切片 39 只实现了本地 S3 端点接收分段上传
这一侧;切片 51 确认断点续传等真有大对象同步需求时再单独立项。推送到外部桶一侧由 SDK
自动分段上传,不受任何上限约束。

### 17.9 错误码

以上接口(除 §17.1/17.4,分别只有列表和 204 无错误体)共用同一组 `error.code`:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | 必填字段缺失或格式不对 |
| 404 | `BUCKET_NOT_FOUND` | `bucketId` 不存在或不属于当前用户(§17.2) |
| 409 | `BUCKET_ALREADY_HAS_TARGET` | 该桶已经配置过同步目标(§17.2,一个桶只能配一个同步目标) |
| 404 | `TARGET_NOT_FOUND` | 编辑/删除/测试连接/预览/运行的目标不存在或不属于当前用户 |
| 409 | `SYNC_ALREADY_RUNNING` | 该目标已有一次 `run` 在执行(§17.8 的并发保护) |
| 502 | `UPSTREAM_UNREACHABLE` | 测试连接/预览/运行时无法连接外部端点 |
| 502 | `UPSTREAM_AUTH_FAILED` | 外部认证失败(Access Key/Secret 不对) |
| 502 | `UPSTREAM_BUCKET_NOT_FOUND` | 外部桶不存在 |
| 500 | `INTERNAL_ERROR` | 兜底 |

### 17.10 定时同步(后台行为,非 HTTP 接口)

切片 37。`scheduleEnabled=true` 的目标由 `zonevaultd` 内部的后台协程按
`scheduleIntervalMinutes` 自动触发,不经过任何 HTTP 接口——调用的是和 §17.8 完全相同
的 `Run` 函数,共用同一把并发锁(撞上已经在跑的直接跳过这一轮,不排队、不重试)。到期
判断:`lastSyncAt IS NULL`(从未同步过)立刻到期;否则 `now - lastSyncAt >=
scheduleIntervalMinutes` 分钟,不管上一次是手动触发还是定时触发,也不管上一次是否有
失败项,统一按 `lastSyncAt` 重新计时——失败(包括还没开始传输的连接/认证/桶已解绑
失败)同样记一次 `lastSyncAt`,所以一个持续失败的目标是每个 `scheduleIntervalMinutes`
重试一次,不是每个扫描周期重试一次(切片 [37 §7 修复记录](slices/37-s3-scheduled-sync.md))。
后台扫描周期固定 60 秒,不可配置,不是任何单个目标自己的间隔。

定时同步失败(`Run` 报错或返回结果里 `failed` 非空)时,通过 §13 消息通知接口推送一条
`kind="sync_failure"` 的消息,`detail` 是"本地桶名 ↔ 外部桶名";成功(即使有冲突)不
产生任何通知。前端展示"下次预计执行时间"是按 `lastSyncAt + scheduleIntervalMinutes`
现算的,允许有最多 60 秒(扫描周期)量级的误差,页面不会自动刷新去感知后台已经完成的
定时同步,预计时间早于当前时刻时前端会显示"已到期,等待下次自动检查"而不是一个过去的
时间点(用户黑盒验收中发现并修复的真实缺陷)。
