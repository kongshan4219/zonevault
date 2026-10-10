# 切片 05：管理员权限保护

状态：验收通过，已合并 `main`。

保护唯一超级管理员，限制普通管理员的敏感操作。

## 1. 设计依据

唯一超级管理员需要保持可登录且拥有最高管理权限；普通管理员不能越权改变其它管理员。
沿用 `is_admin` 与超级管理员判定，不额外设计角色体系。

创建用户、启停、角色、重置密码和解锁在同一 SQLite IMMEDIATE 写事务内检查当前发起者和目标，
避免旧授权结果覆盖已提交的角色提升。发起者必须仍为 ACTIVE 管理员且不要求强制改密；
会话中间件此前读取的快照不代替事务内校验。撤权返回 `FORBIDDEN`，停用返回 `ACCOUNT_DISABLED`，
强制改密返回 `PASSWORD_RESET_REQUIRED`，发起者不存在返回 `NOT_AUTHENTICATED`，与既有 HTTP
入口状态/错误码一致。随机密码与 bcrypt 计算留在事务外；最终授权仍在事务内重新读取。
普通管理员操作先完成时，随后的提升正常生效；提升先提交时，普通管理员请求返回
`CANNOT_MODIFY_ADMIN`。本人及超级管理员保护规则保持不变。

## 2. 交互

设计入口：[交互原型](../../designs/zonevault/pages/admin/users.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

不新增客户端状态。表格渲染时新增派生布尔量：

```
viewerIsSuperAdmin = (currentUsername === "admin")     // 查看者是不是 admin，只算一次
isSelf             = (u.username === currentUsername)
```

按钮禁用条件统一为一个表达式（对停用/启用/取消管理员/重置密码四个按钮通用）：

```
disabledForAdminTarget = u.isAdmin && !isSelf && !viewerIsSuperAdmin
```

这一个表达式同时覆盖了"目标是 `admin`"和"目标是别的管理员"两种情况，不需要分别判断——
`admin` 只有它自己登录时 `isSelf` 才为真，其它任何查看者身上 `disabledForAdminTarget` 都会
算出 `true`；`viewerIsSuperAdmin` 为真时（查看者是 `admin`）恒为 `false`，即不受限制。

新建用户弹窗和「设为管理员」按钮的禁用条件是 `!viewerIsSuperAdmin`（与具体目标行无关，弹窗
场景下还没有目标行）。

## 4. 接口

当前接口契约：[5. 后台管理接口(`/api/v1/admin/*`)](../http-api/05-admin-users.md)。

## 5. 数据

当前表结构：[`users`](../schema/users.md)。迁移约定见[结构变更](../schema/changes.md)。

## 6. 验收标准

1. 用非 `admin` 的第二个管理员账号登录后台：
   - `admin` 那一行「停用」「取消管理员」「重置密码」禁用，带 `title` 提示。
   - 第三个管理员账号那一行「停用」「启用」「取消管理员」「重置密码」禁用，带 `title` 提示。
   - 任意普通用户那一行「设为管理员」禁用；新建用户弹窗的管理员勾选框禁用。
2. 直接构造 HTTP 请求（绕过前端），以第二管理员身份：
   - 对 `admin` 的 `id` 调用 `disable`/`enable`/`role`/`reset-password`，均返回
     `400 CANNOT_MODIFY_SUPER_ADMIN`。
   - 对第三个管理员账号的 `id` 调用同样四个接口，均返回 `400 CANNOT_MODIFY_ADMIN`。
   - 调用 `POST /api/v1/admin/users` 且 `isAdmin=true`，或对一个普通用户调用
     `role` 且 `isAdmin=true`，均返回 `400 CANNOT_GRANT_ADMIN`。
   - 以上所有尝试后，目标账号的 `state`/`is_admin`/`password_hash` 均未被改动。
3. `admin` 本人登录时：
   - 对自己那一行的既有行为不受影响（停用、取消管理员被挡为 `CANNOT_MODIFY_SELF`；重置密码
     允许）。
   - 可以正常停用/启用/取消角色/重置密码「其它管理员」账号。
   - 新建用户时可以勾选管理员，正常创建成功；也可以把一个普通用户设为管理员。
4. 任意管理员对**普通用户**（`is_admin=false`）执行停用/启用/重置密码，行为不受本切片影响。
5. 独立 SQLite 回归以时钟协调点控制检查后、写入前的交错，覆盖启用、停用、角色、重置密码、
   解锁两种串行顺序；拒绝路径保留目标数据。另用生产 HTTP mux 控制“会话读取完成→
   发起者撤权/停用/强制改密提交→目标停用提交→旧 enable 恢复”，旧请求必须拒绝且目标仍停用。
   六个服务层写入口覆盖不存在、非管理员、停用、待改密发起者的拒绝矩阵。
6. 全量 Go 测试通过，`web-ui` 构建通过，`docs/HTTP_API.md` 同步新增的错误码。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
