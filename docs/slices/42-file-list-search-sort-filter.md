# 切片 42：文件列表搜索 / 排序 / 类型筛选

状态：实现完成，自验证通过，待用户黑盒验收。可行性、原型、字段/接口/数据设计均已于
2026-09-11 确认。
分支：`feature/slice-42-file-list-search-sort-filter`（提交 `e30be76` 设计确认、
`998977b` 实现）

## 1. 可行性

**解决的问题。** 切片 08（文件浏览器）原型阶段就把"预览、详情侧栏、搜索、分页"列为本轮
不做，理由是"留到确认有真实需求时再加"；切片 20（分页）又把"排序、筛选、搜索"列为独立
功能延期。此后 30 余个切片陆续补上了预览（35）、分页（20）、批量操作（22）、回收站
（23），唯独排序/筛选/搜索至今没有实现——文件列表只能靠"进入目录逐层浏览"找东西，顺序
固定为"文件夹在前 + 按名称升序"，无法按大小/修改时间排序，也无法只看某种类型。目录条目
数变多（切片 20 已经证明单目录会到分页规模，如归档日志类场景）后这个短板会更明显。

**项目边界。** 仍在第 1 节"本地 Web 存储管理系统"边界内，是对已确认切片 08 文件列表交互
的自然延伸，不引入新技术栈、不新增依赖、不新增管理入口。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 搜索范围 | **目录内搜索**：只在当前打开的文件夹直接子项里按名称过滤，复用现有列表 UI | **全局跨目录搜索**：搜用户名下全部节点，需要新的"搜索结果"页面原型（带完整路径、点击跳转定位），工作量和原型设计明显更大；如果确实需要再单独立一个切片 |
| 2 | 排序承载方 | **服务端排序**：`GET /api/v1/files` 加排序/筛选参数，在服务端已有的内存数据上整体排序后再分页，跨页结果正确 | **前端排序**：只对已加载的当前页数据排序——现有列表已经是服务端分页（切片 20），前端排序只能排当前页，跨页不连续，和切片 20 确立的"服务端分页避免一次性拿全量"原则冲突 |
| 3 | 文件夹在排序中的位置 | **文件夹恒排最前，且文件夹彼此之间恒按名称排序**，不随选中的排序字段/方向变化 | 文件夹跟着"大小/修改时间"排序设置一起变化——文件夹没有这两个字段的实际值，跟着变反而让人困惑；对照 Windows 资源管理器/macOS Finder 的既有心智模型，不引入新的排序规则 |

**本轮不做**（明确排除，留给后续按需处理）：

- 全局跨目录搜索（决策 1 的被否方案）。
- 保存/记住上次的搜索关键字、类型筛选（跨会话持久化）——这两项和分页位置一样定为"这次
  浏览"的临时状态，刷新页面或切目录即重置，不写 `localStorage`/后端。

**结论：做。** 原型已确认（本文档 §2），本文档同时给出字段/接口/数据设计（§3～§5），
确认后进入实现与验收。

## 2. 原型

沿用切片 08 起持续演进的内容片段文件 `designs/zonevault/pages/front/all-files.html`，
原地修订，不新建文件。面包屑下方新增一行工具栏：搜索框（图标 + 输入框 + 有内容时出现的
清除按钮）+ 类型筛选下拉（全部类型/仅文件夹/仅文件）+ 排序下拉（名称 A→Z/Z→A、大小
从大到小/从小到大、修改时间最新优先/最早优先，共 6 项，默认"名称 A→Z"，和现状完全
一致）。三者组合作用在原有分页/无限滚动/多选管线**之前**——过滤+排序后的结果集才拿去
分页，不是另一套并行逻辑。

新增状态：

- **无匹配结果**：搜索/类型筛选把当前目录滤成 0 条，复用切片 08 的 `drop-zone` 视觉
  结构（和"空文件夹""加载失败"同一套组件），换成放大镜图标 + "没有找到匹配的内容"文案
  + "清除搜索和筛选"按钮，和"这个文件夹本身是空的"区分开。

跳转规则：切换目录（面包屑/进入子目录）时搜索关键字和类型筛选重置为默认值（和"分页
位置"同一类临时状态）；排序方式跨目录保留（和"分页开关/每页条数"同一类会话偏好）。搜索/
类型筛选/排序任意一项改变都相当于换了一批可见条目，回到第一页/第一批、清空多选（和切片
20/22 已确立的"分页开关/每页条数改变时"同一套规则）。

**场景覆盖**（原型场景切换条新增 5 个，追加在切片 08 的"网格视图"场景之后）：搜索·有
结果(文件+文件夹)、搜索·无结果、类型筛选·仅文件夹、排序·大小从大到小、搜索+排序+分页
组合(大量文件)。

**已确认（2026-09-11，"没问题"）：**

1. 交互形状本身（工具栏位置、搜索框+两个下拉的组合、无匹配结果态）符合预期。
2. 文件夹恒排最前、彼此间恒按名称排序的规则符合预期。
3. 切目录重置搜索/类型筛选、保留排序偏好的取舍符合预期。

## 3. 字段与状态

**前端状态（`web-ui/src/pages/front/HomeShell.tsx`）。** 现状是 `paged`/`pageSize`/
`page`/`total`/`loadingMore`/`items` 这组切片 20 引入的分页状态。新增：

| 状态 | 类型 | 说明 |
| :--- | :--- | :--- |
| `searchQuery` | `string` | 搜索框当前值，切目录重置为空字符串 |
| `typeFilter` | `"all" \| "folder" \| "file"` | 类型筛选下拉当前值，默认 `"all"`，切目录重置为 `"all"` |
| `sortBy` | `"name" \| "size" \| "modified"` | 排序字段，默认 `"name"`，跨目录保留（和 `paged`/`pageSize` 一样是会话偏好，不写 `localStorage`/后端，刷新页面回到默认值） |
| `sortDir` | `"asc" \| "desc"` | 排序方向，默认 `"asc"`，跨目录保留 |

排序下拉在 UI 上是单一控件（6 个选项），组件内部渲染成 `value={`${sortBy}-${sortDir}`}`，
`onChange` 时拆开赋值给两个状态——拆成两个字段是为了和后端两个独立查询参数（§4）一一
对应，UI 呈现形式不变。

**"无匹配结果"态**不新增 `LoadState`（现状 `"loading" | "loaded" | "error"` 已够用），
是 `loadState === "loaded" && items.length === 0` 时的一个派生判断：`searchQuery.trim()
!== "" || typeFilter !== "all"` 为真时渲染"没有找到匹配的内容"，否则渲染现有的"这个
文件夹还没有文件"。

**跳转规则**（和原型一致）：切目录 → `searchQuery` 重置为空、`typeFilter` 重置为
`"all"`、重置到第 1 页/第一批（沿用切片 20 已有的 `resetPaging()`）；`sortBy`/
`sortDir` 保留。`searchQuery`/`typeFilter`/`sortBy`/`sortDir` 任意一项改变 → 重置到
第 1 页/第一批、清空多选（沿用切片 20/22 已有的重置逻辑，改变分页开关/每页条数时走的
是同一条路径）。

## 4. 接口

`GET /api/v1/files` 新增 4 个可选查询参数，省略时行为和现在完全一致（`uploadLanded()`
——`web-ui/src/api/files.ts`——用不带这些参数的调用探测上传是否落地，不受影响，不用改）：

| 参数 | 说明 |
| :--- | :--- |
| `search` | 搜索关键字，对 `name` 做大小写不敏感的子串匹配；省略或空＝不过滤 |
| `type` | `"folder"` 或 `"file"`；省略或其它值＝不筛选（全部类型） |
| `sortBy` | `"name"`（默认）、`"size"`、`"modified"`；不认识的值按 `"name"` 处理 |
| `sortDir` | `"asc"`（默认）、`"desc"`；不认识的值按 `"asc"` 处理 |

`sortBy`/`type` 的"不认识的值当默认值处理、不报 400"延续 `page`/`pageSize` 已确立的
容错惯例（§7.1，`strconv.Atoi` 失败按 0 处理同一个思路），不新增一种校验/400 路径。

文件夹恒排最前、彼此间恒按名称排序，不受 `sortBy`/`sortDir` 影响（§1 决策 3、原型 §2）；
`search`/`type` 只作用于当前目录直接子项，不递归子文件夹（§1 决策 1）。

响应体结构不变，`items`/`total` 的含义不变（`total` 是**过滤后**的条目数，驱动分页/
"共 Z 项"文案，和"目录原始条目数"是两个概念——这一点和现有 `total` 语义天然一致，因为
现有 `total` 本来就是"这次列出的范围"的总数，不是新引入的歧义）。

## 5. 数据

**不新增/不修改任何表或字段。** `internal/files.Service` 的读路径本来就是纯内存态
（`s.nodes map[uuid.UUID]Node`），`childrenOf` 目前内联做"文件夹在前 + 名称升序"的
`sort.Slice`。`childrenOf` 被 `nameTaken`/`isDescendant`/`collectSubtree`/移动对话框
目录选择器等多处复用，这些调用点只需要"全部子项、现状默认排序"，不需要过滤/排序参数，
因此不改 `childrenOf` 本身，而是在 `ListChildren` 里、`childrenOf` 之后、分页切片之前，
新增一个只服务于这个接口的过滤+排序步骤：

```go
type ListChildrenParams struct {
    Page     int
    PageSize int
    Search   string // 搜索关键字，大小写不敏感子串匹配；空＝不过滤
    Type     string // "folder" | "file"；其它值（含空）＝不筛选
    SortBy   string // "name"（默认）| "size" | "modified"
    SortDir  string // "asc"（默认）| "desc"
}

// filterAndSortChildren 只服务于 ListChildren：先按 Search/Type 过滤，
// 再排序——文件夹恒排最前，文件夹彼此之间恒按名称排序，不受 SortBy/SortDir
// 影响（docs/slices/42-file-list-search-sort-filter.md §1 决策 3）。
func filterAndSortChildren(items []Node, params ListChildrenParams) []Node
```

`ListChildren` 里 `all := s.childrenOf(ownerID, parentID)` 之后插入
`all = filterAndSortChildren(all, params)`，`total := len(all)` 及后续分页切片逻辑
不变（沿用切片 20 已有实现）。

`internal/httpapi/file_handlers.go` 的 `handleListFiles` 相应解析 `search`/`type`/
`sortBy`/`sortDir` 查询参数、透传给 `ListChildren`。`web-ui/src/api/files.ts` 的
`listFiles` 签名扩展成 `listFiles(parentId, page?, pageSize?, opts?)`（`opts` 携带
`search`/`type`/`sortBy`/`sortDir`，全部可选），不传时的既有调用点
（`uploadLanded`、移动对话框目录选择器）不用改代码。

**验收标准（进入"实现与验收"步骤时对照）：**

- 不传新增的 4 个参数：行为和现状完全一致（现有 `internal/files`/`internal/httpapi`
  测试不因这次改动失败）。
- `search` 命中当前目录内文件/文件夹名称子串（大小写不敏感），不匹配递归子目录内的
  条目。
- `type=folder`/`type=file` 只返回对应类型；和 `search` 组合时是"与"关系。
- `sortBy`/`sortDir` 六种组合排序正确；文件夹恒排最前且彼此间恒按名称排序，不受
  `sortBy`/`sortDir` 影响。
- 过滤后 `total`/分页/无限滚动基于过滤+排序后的结果集，翻页/加载更多不遗漏不重复。
- 过滤/筛选把结果滤空：接口正常返回 `items: []`、`total: 0`，不报错；前端渲染"没有
  找到匹配的内容"而不是"这个文件夹还没有文件"。
- 切目录后 `searchQuery`/`typeFilter` 重置、`sortBy`/`sortDir` 保留；四者任意一项
  改变后重置到第一页/第一批、清空多选。

确认以上字段/接口/数据设计后进入"实现与验收"步骤。

## 6. 实现与验收

**实现**：`internal/files.filterAndSortChildren`（`ListChildren` 里 `childrenOf` 之后、
分页切片之前调用）+ `internal/httpapi.handleListFiles` 解析四个新查询参数 +
`web-ui/src/api/files.ts` `listFiles` 扩展 `opts` 参数 + `HomeShell.tsx` 新增工具栏
（搜索框 300ms 去抖 + 类型筛选/排序下拉）。commit `998977b`。

**自验证（均实际执行，非声称）：**

- `internal/files`/`internal/httpapi` 新增单测：子串搜索大小写不敏感、类型筛选、
  `size`/`modified`/`name` 六种排序组合、文件夹恒排最前且不受 `sortBy`/`sortDir`
  影响、不认识的参数值落回默认、和分页组合使用——全部通过（对 `config.json` 配置的
  真实 MySQL，`zvtest_` 前缀隔离）。
- 全量 `go test -p 1 ./... -timeout 3600s` 通过（16 个包，`internal/httpapi` 等包
  因迁移重放耗时较长——约 40 分钟——但本次完整跑完，没有中途 OOM）。
- `npm --prefix web-ui run build` 通过，`make build` 生成 `build/zonevaultd`。
- 黑盒验证：另起一个一次性 Docker MySQL 8.4 + 独立端口（`127.0.0.1:28299`）的
  `zonevaultd` 实例（不是用户的真实实例，未触碰真实数据/配置/活动服务），用真实
  `admin`/`admininit` 登录拿到真实 session cookie，注入进一个 headless Chrome（CDP
  驱动，非 mock fetch），对真实运行中的前端页面依次验证：搜索命中结果、搜索无
  结果（"清除搜索和筛选"按钮生效）、类型筛选、排序。验证完成后已销毁这个一次性
  MySQL 容器和 `zonevaultd` 进程。

**未做/待用户黑盒验收确认：**

- 没有用真实文件（受限于这个一次性环境没有注册真实/合成 zonefs 设备，上传的文件
  卡在后台 worker 队列里没有落地）验证过 `sortBy=size`/`modified` 在浏览器里的
  真实渲染效果——这部分的正确性由 Go 单测在 service/handler 两层覆盖（含
  `sortBy=name&sortDir=desc` 专门补的一个用例），但没有对着真实文件走一遍完整的
  UI 截图。
- 用户尚未从普通用户视角完成黑盒验收，也没有合并到 `main`。
