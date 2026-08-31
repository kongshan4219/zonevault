# 切片 15：普通管理员用户列表可见范围收紧

状态：实现完成，待用户黑盒验收
分支：`feature/slice-15-admin-user-scope`

## 1. 可行性

**解决的问题。** 切片 05（[05-super-admin-protection.md](05-super-admin-protection.md)）已经
挡住了普通管理员（`is_admin=true` 但不是唯一超级管理员 `admin`）对 `admin` 本人和其它管理员账号
的写操作（停用/启用/角色切换/重置密码），但没有挡"看见"——`GET /api/v1/admin/users` 对任何通过
`requireAdmin` 的账号返回全表分页，普通管理员登录用户管理页仍然能看到 `admin` 和其它所有管理员
账号的用户名、状态、创建时间，只是对应行的操作按钮全部禁用+提示。用户的要求：普通管理员的用户
管理列表只展示"自己"和"普通用户"（`is_admin=false`），不展示 `admin` 本人和其它管理员——从
"能看见但不能操作"收紧为"根本不出现在列表里"。

**项目边界。** 不引入新页面、新接口路径或新技术选型，只收紧既有 `GET /api/v1/admin/users` 返回
的行范围，符合第 1 节边界。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 过滤位置 | 服务端 `WHERE` 子句过滤 | **前端拿到全量数据后隐藏**：其它管理员的用户名/状态数据不应该出现在普通管理员浏览器收到的网络响应里——绕过前端直接看 Network 面板或直接调接口就能看到，等于没做限制；也和切片 05"写操作全部服务端兜底"的既有安全模型不一致 |
| 2 | 收紧范围 | 只收紧 `GET /api/v1/admin/users`（2026-08-31，用户确认） | **连带收紧 `GET /api/v1/admin/overview` 的用户总数/在线/禁用/锁定统计**：看板上的这四个数字是不含用户名的纯聚合计数，本来就不暴露任何具体管理员身份；用户原话明确说的是"用户管理"页面，不是看板 KPI；真要收紧看板可以以后单独开切片 |
| 3 | 死代码清理 | 一并删除切片 05 前端里因为过滤而永远不可达的"其它管理员账号"行禁用 UI（`disabledForAdminTarget` 分支）（2026-08-31，用户确认） | **保留不动**：过滤生效后这段 JSX 在任何身份下都触发不到（普通管理员看不到这些行；`admin` 本人本来就不受这条规则限制），留着只会误导以后读代码的人以为还有用 |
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
身份下都触发不到了，随本切片一起删除。切片 05 **服务端**的四个错误码
（`CANNOT_MODIFY_SUPER_ADMIN`/`CANNOT_MODIFY_ADMIN`/`CANNOT_GRANT_ADMIN`）保持不变、不删除——
这是防止绕过前端直接调接口操作被隐藏账号的最后一道防线，和"列表显不显示"是两件事。"新建用户"
弹窗里"设为管理员"勾选框的收紧逻辑（`!viewerIsSuperAdmin`）也保持不变，那是切片 05 决策 4，和
本切片的列表可见性无关。

**结论：做。** 不需要新走一轮 `/design` 原型——沿用用户管理页已有的表格布局，只是过滤掉部分行，
不新增页面或交互形态，和切片 05 当时的判断一致（见下方 §2）。

## 2. 原型（复用已确认页面结构，本节即确认记录）

用户管理页表格结构不变（列、排序、分页控件都不动）。变化只在"哪些行会出现"：

- **查看者是 `admin`：** 行为完全不变，仍看到所有账号（含其它管理员，行为沿用切片 05）。
- **查看者是普通管理员：** 列表只包含"自己"那一行 + 所有 `is_admin=false` 的行。分页 `total`
  同步只统计这个范围内的行数（例如系统里有 1 个 `admin` + 2 个普通管理员 + 10 个普通用户，某个
  普通管理员登录看到的 `total` 是 11：自己 + 10 个普通用户）。
- 搜索框搜索一个只有其它管理员能匹配的用户名（比如搜另一个管理员的用户名）：普通管理员会得到
  空列表，符合"看不到"的预期，不需要专门的空态提示（复用现有的"未找到匹配用户"空态，不算新状态）。
- "自己"那一行的操作按钮：不变，仍走切片 04 §4.7 的"操作自己"规则（停用、取消管理员被挡为
  `CANNOT_MODIFY_SELF`，重置密码不受影响）。
- 普通用户那一行的"设为管理员"按钮：不变，仍是禁用+提示"只有唯一超级管理员能授予管理员权限"
  （切片 05 决策 4，未过滤掉，普通管理员依然能看到普通用户但不能把 ta 设为管理员）。
- "新建用户"弹窗的"设为管理员"勾选框：不变，仍是禁用（切片 05 决策 4）。
- 删除的 UI：`admin` 行和"其它管理员"行专属的禁用态+提示文案不再需要（这些行对普通管理员已经
  不出现），随实现一起从 `UserManagementPage.tsx` 删除 `disabledForAdminTarget` 分支相关 JSX。

**2026-08-31，用户确认**（通过本轮两个 AskUserQuestion 决策点间接确认，未额外走 `/design`）。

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
    ViewerUserID     uint64 // 当前登录用户的 id
    ViewerIsSuperAdmin bool // 当前登录用户是不是唯一超级管理员 admin
}
```

`ListUsers` 的 `WHERE` 子句在现有的用户名/状态筛选之外，追加第三个 `AND` 条件：

```
ViewerIsSuperAdmin = true  →  1 = 1                         （不收紧,看到所有行)
ViewerIsSuperAdmin = false →  (is_admin = 0 OR id = ?)       （？= ViewerUserID）
```

**这两个字段设计成必须由调用方显式传入，不依赖零值语义**——`bool` 零值是 `false`，如果哪个调用
方漏传 `ViewerIsSuperAdmin`，会被误判成"普通管理员"从而被收紧（`ViewerUserID` 零值时甚至只能看到
`id=0`，即约等于看不到任何普通用户），是"失败即更严格"（fail-closed），不是"失败即泄露"，这是
故意的安全设计，不是疏漏。`internal/httpapi/overview_handlers.go` 里 3 处已有的 `ListUsers` 调用
（用于看板的用户总数/在线/禁用/锁定统计，决策 2：不收紧）需要显式传 `ViewerIsSuperAdmin: true`
才能保持现有的"系统全量统计"行为不变，本切片会同步改这 3 处调用。

## 4. 接口

不新增接口、不改路径、不改请求参数、不改响应体形状（`listUsersResponse{Items, Total}`，
[04-admin-console.md §5](04-admin-console.md)）。行为变化只在服务端返回的 `Items` 内容和 `Total`
计数——按查看者身份收紧，规则见 §1"过滤规则"。

`internal/httpapi/admin_handlers.go` 的 `handleListUsers` 需要拿到查看者是不是唯一超级管理员，
目前 `requireAdmin(w, r)` 只返回 `(userID uint64, ok bool)`，丢弃了 `CheckSession` 结果里已有的
`IsSuperAdmin`。`requireAdmin` 有约 15 处调用点，为了不为一个只有一个调用点需要的信息去改全部
15 处的返回签名，沿用这个包里已有的"按需求单独写一个校验函数"的风格（`requireAdmin`/
`requireSuperAdmin` 本来就是两个高度相似但独立的函数，不是共享一套返回结构），新增一个
`requireAdminIdentity`，只给 `handleListUsers` 用：

```go
// requireAdminIdentity 和 requireAdmin 校验条件完全一样,额外多返回一次
// CheckSession 已经查到的 IsSuperAdmin,只给 handleListUsers 用于列表可见
// 范围收紧(docs/slices/15-admin-list-scope.md §1)。其余 14 处调用点不需要
// 这个信息,继续用 requireAdmin,不为了这一处新增需求改动全部调用点的签名。
func (s *Server) requireAdminIdentity(w http.ResponseWriter, r *http.Request) (userID uint64, isSuperAdmin bool, ok bool)
```

无新增错误码。

## 5. 数据

零 schema 改动。判断只读 `users.id`/`users.username`/`users.is_admin`，复用
[SCHEMA.md §3.2](../SCHEMA.md) 已有列，不新增表、不新增字段、不写 migration 文件。

`internal/auth/admin.go` 的 `ListUsers` 方法内，`where`/`whereArgs` 拼接逻辑追加第三个 `AND`
片段（见 §3 的 SQL），`COUNT(*)` 和分页查询共用同一个 `where`，两者的收紧口径天然一致。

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

**自验证记录（2026-08-31）：**

`internal/auth/admin.go` 新增 `viewerScopeClause`，`ListUsers` 的 `WHERE` 拼接追加第三个 `AND`
片段；`internal/httpapi/admin_handlers.go` 新增 `requireAdminIdentity`，`handleListUsers` 改用它
并把 `ViewerUserID`/`ViewerIsSuperAdmin` 传给 `ListUsers`；`overview_handlers.go` 的 3 处
`ListUsers` 调用显式传 `ViewerIsSuperAdmin: true` 保持看板统计口径不变。前端删除
`disabledForAdminTarget` 分支及 `ADMIN_TARGET_HINT` 常量，`viewerIsSuperAdmin`/`isSelf` 保留给
仍然可达的"新建用户"授权收紧和"操作自己"规则用。

- `internal/auth/admin_test.go` 已有 9 处 `ListUsers` 调用补上 `ViewerIsSuperAdmin: true`（这些
  测试验证的是搜索/状态筛选/分页/锁定派生字段，和本切片的可见范围收紧无关，需要保持"看到全部"
  的原有断言不受影响）。
- `internal/httpapi/admin_handlers_test.go` 新增 3 个用例：
  `TestHandleListUsersScopesToSelfAndRegularUsersForRegularAdmin`（普通管理员登录只看到自己 + 2
  个普通用户，`admin`/`second-admin` 都不出现，`total=3`）、
  `TestHandleListUsersSuperAdminSeesEveryone`（`admin` 本人登录 `total=4`，不受影响）、
  `TestHandleAdminOverviewCountsAllUsersRegardlessOfViewer`（普通管理员看到的看板用户总数和
  `admin` 一致，验证决策 2）。三个用例连同既有的 `TestHandleListUsersReturnsItemsAndTotal`/
  `TestHandleListUsersFiltersByQueryAndStatus`（两处登录用户名都是 `admin`，`IsSuperAdmin` 自动
  为真，行为不受影响，未改动）对 `config.json` 配置的真实 MySQL、`zvtest_` 前缀隔离表运行通过。
- `env GOCACHE=/tmp/zonevault-go-build-cache go test ./...` 全量无回归；`go build -buildvcs=false
  -o build/zonevaultd ./cmd/zonevaultd`、`npm --prefix web-ui run build`、`gofmt -l`（本切片改动
  的文件）、`go vet ./...`、`git diff --check -- docs/` 均通过/无输出。`docs/HTTP_API.md` §5.1
  已同步"可见范围"小节。
- 前端渲染额外用了一次真实浏览器核对：临时写了个不提交的 `cmd/uiverify15`（内存假数据,不连
  MySQL、不碰真实设备），用已经在切片 13/14 装好的 Playwright headless Chromium 分别以
  `second-admin`（普通管理员）和 `admin` 身份打开 `/admin/users` 截图，确认表格只渲染服务端已经
  过滤好的行、不再出现"不能操作其它管理员账号"之类的失效提示文案，`second-admin`/`admin` 自己
  那一行的"操作自己"禁用态渲染正常。验证完成后 `cmd/uiverify15` 已整个删除，从未提交。
- 验收标准 3（绕过前端直接调用写接口验证 `CANNOT_MODIFY_ADMIN` 等错误码不受影响）复用的是切片
  05 已有的 15 个测试用例，本切片没有改动 `internal/auth/admin.go` 里 `checkAdminAuthority`/
  `requireSuperAdminActor` 等写路径逻辑，只改了 `ListUsers` 这一个只读方法，因此这部分行为原样
  沿用、随全量测试一起验证，没有另外新增用例。

真实设备、`zonefs`、生产配置和 `config.json` 配置的正式数据库全程未被写入；本切片没有涉及任何
真实 HM-SMR/ZBD 设备或活动服务。
