# 切片 15：普通管理员用户列表可见范围收紧

状态：验收通过，已合并 `main`。

普通管理员列表仅显示自己和普通账号；超级管理员保留完整可见范围。

## 1. 设计依据

列表在服务端限制普通管理员只能看到自己及普通账号，超级管理员可见全部。仅隐藏前端行会
泄露其他管理员身份，因此过滤条件同时作用于分页结果、搜索和 `total`。后台看板仍展示全局
聚合计数，不暴露账号明细；服务端敏感操作保护独立保留，不能依赖列表不可见来鉴权。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 过滤位置 | 服务端 `WHERE` 子句过滤 | **前端拿到全量数据后隐藏**：其它管理员的用户名/状态数据不应该出现在普通管理员浏览器收到的网络响应里——绕过前端直接看 Network 面板或直接调接口就能看到，等于没做限制；也和切片 05"写操作全部服务端兜底"的既有安全模型不一致 |
| 2 | 收紧范围 | 只收紧 `GET /api/v1/admin/users` | **连带收紧 `GET /api/v1/admin/overview` 的用户总数/在线/禁用/锁定统计**：看板上的这四个数字是不含用户名的纯聚合计数，本来就不暴露任何具体管理员身份；用户原话明确说的是"用户管理"页面，不是看板 KPI；真要收紧看板可以以后单独开切片 |
| 3 | 死代码清理 | 一并删除切片 05 前端里因为过滤而永远不可达的"其它管理员账号"行禁用 UI（`disabledForAdminTarget` 分支） | **保留不动**：过滤生效后这段 JSX 在任何身份下都触发不到（普通管理员看不到这些行；`admin` 本人本来就不受这条规则限制），留着只会误导以后读代码的人以为还有用 |
| 4 | 过滤规则 | 见下方"过滤规则"小节 | — |
| 5 | 分页 `total` 计数口径 | 和列表用同一个过滤后的 `WHERE`，避免"总数"和实际能看到的行数对不上 | — |

**过滤规则：**

- 查看者是 `admin`（唯一超级管理员）：不受影响，看到所有行（沿用切片 05 §2 既有行为）。
- 查看者是普通管理员（`is_admin=true` 且不是 `admin`）：只看到"自己"这一行（不论自己
  `is_admin` 是 `true`）+ 所有 `is_admin=false` 的行；看不到 `admin`，也看不到其它
  `is_admin=true` 的行。
- 查看者是普通用户：理论上进不了这个页面，`requireAdmin` 已经把它挡在外面，不受本切片影响。
- 已有的 `q`（用户名子串搜索）、`status`（状态筛选）继续生效，和这条可见范围规则是 `AND` 关系
  ——普通管理员搜索时也只能搜到自己范围内的用户。

**连带影响（决策 3 的技术后果，非独立决策）：** 服务端过滤生效后，普通管理员的列表里永远不会
再出现"别的管理员账号"这一行；切片 05 前端专门为这种行画的按钮置灰+提示（`disabledForAdminTarget`
分支：`admin` 行的"不能操作唯一超级管理员账号"、其它管理员行的"不能操作其它管理员账号"）在任何
身份下都触发不到了，随本切片一起删除。切片 05 **服务端**的错误码
（`CANNOT_MODIFY_SUPER_ADMIN`/`CANNOT_MODIFY_ADMIN`/`CANNOT_GRANT_ADMIN`）保持不变、不删除——
这是防止绕过前端直接调接口操作被隐藏账号的最后一道防线，和"列表显不显示"是两件事。"新建用户"
弹窗里"设为管理员"勾选框的收紧逻辑（`!viewerIsSuperAdmin`）也保持不变，那是切片 05 决策 4，和
本切片的列表可见性无关。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/admin/users.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

不新增客户端状态、不新增服务端持久状态。`UserManagementPage.tsx` 里的派生量简化：

```
viewerIsSuperAdmin = (currentUsername === "admin")   // 继续保留，"新建用户"弹窗勾选框还要用
isSelf             = (u.username === currentUsername) // 继续保留，"操作自己"规则还要用
```

删除：`disabledForAdminTarget` 及其对应的按钮禁用分支、`title` 提示文案——服务端过滤生效后这个
表达式在列表里永远算不出 `true`（普通管理员看不到会让它为真的行；`admin` 本人不受这条规则限制），
删除后不影响任何仍然可达的行为。

服务端 `ListUsersParams`（`internal/auth/admin.go`）新增两个字段，描述"谁在看"：

```go
type ListUsersParams struct {
    Query    string
    Status   string
    Page     int
    PageSize int
    ViewerUserID     uuid.UUID // 当前登录用户的 id
    ViewerIsSuperAdmin bool // 当前登录用户是不是唯一超级管理员 admin
}
```

`ListUsers` 的 `WHERE` 子句在现有的用户名/状态筛选之外，追加第三个 `AND` 条件：

```
ViewerIsSuperAdmin = true  →  1 = 1                         （不收紧,看到所有行)
ViewerIsSuperAdmin = false →  (is_admin = 0 OR id = ?)       （？= ViewerUserID）
```

调用方显式传入查看者 ID 与超级管理员标志，默认 false 保持较窄可见范围；不能依赖前端隐藏。
后台概览仍统计系统总量，相关调用显式使用完整统计范围。

## 4. 接口

当前接口契约：[5. 后台管理接口(`/api/v1/admin/*`)](../http-api/05-admin-users.md)。

## 5. 数据

当前表结构：[`users`](../schema/users.md)。迁移约定见[结构变更](../schema/changes.md)。

## 6. 验收标准

1. 用一个普通管理员账号登录后台用户管理页：
   - 列表里看不到 `admin` 那一行，也看不到其它管理员账号那一行。
   - 能看到自己那一行（操作按钮行为不变：停用/取消管理员被挡为 `CANNOT_MODIFY_SELF`，重置密码
     不受影响）。
   - 能看到所有普通用户那些行（"设为管理员"按钮禁用，提示不变）。
   - 分页 `total` 只统计"自己 + 普通用户"的数量，不含 `admin` 和其它管理员。
   - 搜索一个只有其它管理员账号能匹配的用户名，得到空列表。
2. `admin` 本人登录：列表行为不变，看到所有账号（含其它管理员）。
3. 直接构造 HTTP 请求（绕过前端），以普通管理员身份对被隐藏的 `admin`/其它管理员的 `id` 调用
   `disable`/`enable`/`role`/`reset-password`：仍然分别返回 `400 CANNOT_MODIFY_SUPER_ADMIN`/
   `CANNOT_MODIFY_ADMIN`（切片 05 服务端保护不受列表可见性影响，继续生效）。
4. `GET /api/v1/admin/overview` 的用户总数/在线/禁用/锁定统计，普通管理员和 `admin` 看到的数字
   一致（决策 2：看板统计不收紧）。
5. `UserManagementPage.tsx` 里 `disabledForAdminTarget` 分支及相关 JSX/文案已删除，`gofmt`/
   `go vet`/`npm run build` 均无警告。
6. 全量 Go 测试通过，`web-ui` 构建通过，`docs/HTTP_API.md` 同步（如果响应体描述涉及"哪些行会
   出现"的措辞需要更新）。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
