# 切片 43：全局跨目录搜索

状态：验收通过，已合并 `main`（`ebd5212`）。
分支：`feature/slice-43-global-file-search`（已删除；提交 `792aa90` 设计确认、
`ebd5212` 实现）

## 1. 可行性

**解决的问题。** 切片 42（目录内搜索）把范围明确收窄成"只在当前目录内搜"，把"全局跨
目录搜索"列为被否方案（理由：原型/工作量明显更大，需要单独立项）。切片 42 验收通过后，
用户直接要求做这一项：全局跨目录搜索用户名下的全部文件/文件夹，入口固定放在文件浏览器
顶部栏，不走"先列候选、AI 推荐"的路径——这个"做不做"的决策已经由用户直接给出。

**项目边界。** 仍是第 1 节"本地 Web 存储管理系统"边界内、对已确认切片 08 文件浏览器的
延伸，不引入新技术栈、不新增依赖、不新增管理入口。

**和切片 42 目录内搜索的关系。** 两个独立入口，不是一个功能的两种模式：目录内搜索（工具
栏那一行）只过滤当前目录直接子项、支持类型筛选+排序、结果替换当前列表；全局搜索（顶部栏）
搜索范围是这个用户名下的**全部**节点（不限于当前目录、不递归限制），只做名称匹配、不做
类型筛选/排序，结果在下拉面板里展示（不替换当前目录列表），点结果跳转到对应位置。

**结论：做。** 原型已确认（本文档 §2），本文档同时给出字段/接口/数据设计（§3～§5），
确认后进入实现与验收。

## 2. 原型

沿用 `designs/zonevault/pages/front/all-files.html`，原地修订。顶部栏（面包屑/多选态
所在行）新增一个常驻可见的搜索框——不是点击展开的图标，和切片 42 目录内搜索框一样默认
展开（2026-09-11 反馈：不要默认只显示搜索图标）。

**已确认的交互形状：**

1. **常驻展开**，不是折叠成图标点击展开（第一轮反馈）。
2. 输入结果用**下拉面板**展示（名称 + 所在目录路径），不替换主内容区的目录列表（第二轮
   反馈，"A. 下拉面板"方案）。
3. **位置居右**：在顶部栏 `top-row-spacer` 之后、"新建文件夹"按钮之前，和新建文件夹/
   视图切换/分页控件同属右侧一簇（2026-09-11 反馈："位置调整为居右"，已截图验证默认态/
   有结果态/多选态共存/760px 窄屏四种状态，确认"没问题"）。

**面板行为（原型已实现，作为实现依据）：**

- 输入防抖 300ms 后按关键字搜索；空字符串（trim 后）不发请求，面板收起。
- 最多展示 `GLOBAL_SEARCH_LIMIT = 8` 条；超出时面板底部提示"还有 N 项匹配，输入更精确
  的关键字缩小范围"。
- 无匹配：面板展示"没有找到匹配的内容"。
- 请求失败：面板展示"搜索失败，请重试。"，输入框内容保留。
- 点一条结果：跳转到对应位置（文件夹→导航进入该文件夹；文件→导航到其所在的父目录），
  面板收起，输入框清空。
- 点面板外部：面板收起，输入框内容**保留**。
- 聚焦输入框且内容非空：重新展开面板。
- `Escape`：面板收起（输入框内容保留），优先于全局的 `closeAllDialogs()`。
- 清除按钮：清空输入框、收起面板。

**场景覆盖**（原型场景切换条新增 3 个）：全局搜索·有结果(跨目录)、全局搜索·无结果、
全局搜索·搜索失败。

## 3. 字段与状态

**前端状态（`web-ui/src/pages/front/HomeShell.tsx`）。** 独立于切片 42 引入的
`searchQuery`/`typeFilter`/`sortBy`/`sortDir`（那组状态仍然只管目录内搜索），新增一组：

| 状态 | 类型 | 说明 |
| :--- | :--- | :--- |
| `globalSearchQuery` | `string` | 顶部栏全局搜索框当前值 |
| `globalSearchPanelOpen` | `boolean` | 下拉面板是否展开 |
| `globalSearchResults` | `GlobalSearchResult[]` | 最近一次成功搜索的结果（已按 §4 响应截断到 8 条） |
| `globalSearchTotal` | `number` | 最近一次成功搜索命中的总数（未截断），用于算"还有 N 项匹配" |
| `globalSearchLoading` | `boolean` | 请求在途 |
| `globalSearchError` | `string \| null` | 非空时面板渲染错误态 |

`GlobalSearchResult` 类型：`{ id: string; name: string; type: "file" | "folder";
parentId: string | null; path: string }`（`path` 是命中项所在目录的虚拟路径，根目录下
是 `"/"`，和现有 `TargetAvailable`/分享链接用的同一套 `/段/段` 记法一致，前端直接展示
不用再拼）。

**不做本地结果缓存**：面板关闭再重新聚焦时，若输入框非空则重新发起一次请求，不复用上次
`globalSearchResults`——避免缓存和"跳转后页面数据已变"之间的一致性问题，且请求本身很
轻（见 §5）。

**导航行为**：点击结果里的文件夹项 → 等价于把当前目录切到该文件夹（复用切片 08/20 已有
的目录切换逻辑，触发其 `useEffect` 里"切目录重置分页/目录内搜索/多选"那套现有规则）；
点击文件项 → 切到该文件的父目录（`parentId` 为 `null` 时切到根目录）。两种情况之后都
清空 `globalSearchQuery`、收起面板。

**不影响现状的部分**：全局搜索状态不随切目录重置（面包屑/`useEffect` 目录切换只重置
`searchQuery`/`typeFilter`，不触及 `globalSearch*`），因为顶部栏搜索框本身是触发切目录
的入口之一，若切目录清空它，"点结果跳转"这个交互自己都做不完整。

## 4. 接口

新增 `GET /api/v1/files/search`，鉴权同 `GET /api/v1/files`（`requireAuthenticated`）。

**请求参数：**

| 参数 | 说明 |
| :--- | :--- |
| `q` | 搜索关键字，对 `name` 做大小写不敏感的子串匹配。省略或 trim 后为空＝直接返回空结果（`items: []`, `total: 0`），不报 400——和切片 42"不认识的参数值不报 400"是同一套容错惯例，前端本来也不会在空关键字时发这个请求，但后端不因此假设调用方一定守规矩 |

**响应：**

```json
{
  "items": [
    { "id": "3f9c...", "name": "架构图.png", "type": "file", "parentId": "8a1b...", "path": "/项目文档" }
  ],
  "total": 3
}
```

- `items`：最多 8 条（`internal/files` 里定义为一个包内常量，和原型 `GLOBAL_SEARCH_LIMIT`
  取值一致），排序规则和目录内搜索一致——文件夹恒排最前、文件夹彼此间按名称排序，文件
  按名称排序（跨目录场景不引入"大小/修改时间"排序，§2 已确认全局搜索不做排序/类型
  筛选 UI，接口也不开放这两个参数）。
- `total`：命中的总数，**不受 8 条截断影响**；前端用 `total - items.length` 算"还有
  N 项匹配"的提示文案。
- `path`：命中项所在**父目录**的虚拟路径（不含它自己的名字），复用 `internal/files`
  已有的 `parentPathOf` 逻辑，根目录下的项是 `"/"`。
- 搜索范围是这个用户（按 session 解出的 `userID`）名下的全部存活节点，不含回收站
  （回收站是独立的 `trashed_files` 表，`internal/files.Service` 的内存节点表本来就不
  含已删除项，天然排除，不需要额外过滤逻辑）。

**验收标准（进入"实现与验收"步骤时对照）：**

- `q` 命中跨目录、跨层级的文件/文件夹名称子串（大小写不敏感），不限于某个父目录。
- 命中数 ≤8 时 `total == len(items)`；>8 时 `items` 截断到 8 条、`total` 是真实命中数。
- `q` 为空或缺省：返回 `items: [], total: 0`，不报错。
- 无匹配：返回 `items: [], total: 0`，不报错（和"`q` 为空"响应结构一致，前端靠
  `globalSearchQuery` 是否非空区分"没搜"和"搜了没有结果"两种面板文案）。
- 结果不包含回收站内的条目。
- `path` 对根目录下的项返回 `"/"`，对嵌套项返回正确的祖先路径拼接。
- 排序：文件夹恒排最前、文件夹彼此间按名称排序，文件按名称排序。

## 5. 数据

**不新增/不修改任何表或字段。** 复用 `internal/files.Service` 现有的内存节点表
（`s.nodes map[uuid.UUID]Node`）和已有的 `parentPathOf` 方法。新增：

```go
// GlobalSearchLimit 是 GET /api/v1/files/search 单次最多返回的条数
// （docs/slices/43-global-file-search.md §4），和原型 GLOBAL_SEARCH_LIMIT 取值一致。
const GlobalSearchLimit = 8

// SearchNodes 在 ownerID 名下的全部存活节点（不含回收站，s.nodes 本来就不含已删除项）
// 里按 name 做大小写不敏感子串匹配，返回排序后的前 GlobalSearchLimit 条 + 真实命中总数。
// 排序规则和 filterAndSortChildren 一致：文件夹恒排最前，各自按名称升序
// （docs/slices/43-global-file-search.md §4）。
func (s *Service) SearchNodes(ctx context.Context, ownerID uuid.UUID, query string) (items []Node, total int, ferr *Error)
```

实现上是对 `s.nodes` 的一次线性扫描（按 `OwnerID` 过滤 + 大小写不敏感子串匹配
`Name`），和 `childrenOf` 同量级、只是不再按 `ParentID` 过滤——这个系统是单机本地存储
管理工具（第 1 节边界），预期节点规模不是海量多租户场景，线性扫描足够；真的出现规模
问题时再考虑索引，不在这个切片里预先做。

`internal/httpapi/file_handlers.go` 新增 `handleSearchFiles`，`internal/httpapi/server.go`
注册 `GET /api/v1/files/search`（字面量路径，和现有 `GET /api/v1/files/trash` 一样排在
`{id}` 通配路由之前，Go 1.22+ `net/http` 按更具体的字面量段优先匹配，不冲突）。响应体
每条转换成新的 `globalSearchResultResponse{ ID, Name, Type, ParentID, Path }`（不复用
`fileNodeResponse`——全局搜索面板不展示大小/修改时间/分享状态，没必要带上这些字段）。

`web-ui/src/api/files.ts` 新增 `searchFiles(query: string): Promise<{ items:
GlobalSearchResult[]; total: number }>`。

确认以上字段/接口/数据设计后进入"实现与验收"步骤。

## 6. 实现与验收

**实现**：`internal/files.SearchNodes`（+`GlobalSearchLimit`/`SearchResult`）+
`internal/httpapi.handleSearchFiles`（`GET /api/v1/files/search`，路由注册在
`GET /api/v1/files` 的 `{id}` 通配符之前）+ `web-ui/src/api/files.ts` 新增
`searchFiles` + `HomeShell.tsx` 顶部栏新增全局搜索框/下拉面板（含 300ms 防抖、
迟到响应丢弃的竞态守卫、Escape/点外部收起、跳转导航）+ `web-ui/src/styles.css`
新增 `.global-search`/`.global-search-panel`/`.global-search-result` 等样式。

**实现中发现的一个设计缺口，已按最小方案解决**：点击结果跳转时，切片只拿到
命中项的直接父目录 id/名字（§4 `parentId`/`path`），没有完整祖先 id 链——因为
现有面包屑状态（`FolderRef[]`）历来只靠"逐层点击子文件夹"或"点已知的祖先
crumb"来增量构建，从未需要过"任意跳转到树上某一点"这种能力，这个接口也没有
设计成返回完整祖先链。处理方式：跳转后面包屑只重建"当前目录"这一级（根目录
本身由现有 `goToRoot` 单独渲染），不尝试复原完整祖先链——落点始终正确，深层
嵌套时中间层级暂时不可点击回退,可以接受;真的需要"完整路径可逐级返回"时再
单独考虑要不要加祖先 id 链接口，这次不做。

**自验证（均实际执行，非声称）：**

- `internal/files` 新增 7 个 `SearchNodes` 单测：跨目录大小写不敏感匹配、
  `path` 对根目录/嵌套目录的取值、空/纯空白查询返回空结果（不是全部节点）、
  无匹配、按 `OwnerID` 隔离不跨用户泄露、回收站内节点不出现在结果里、文件夹
  恒排最前+其余按名称排序、超过 `GlobalSearchLimit` 时截断但 `total` 不截断
  ——全部通过。
- `internal/httpapi` 新增 `TestSearchFilesQueryParam`：跨目录命中+`path`
  取值、`q` 省略/为空返回空结果而非 400、无匹配、未登录 401、跨用户隔离
  ——通过。
- 全量 `go test -p 1 ./... -timeout 3600s` 通过（15 个有测试的包全部
  `ok`，`internal/files` 985.7s、`internal/httpapi` 2430.1s 是当中最慢的
  两个，符合已知的迁移重放耗时规律，没有中途 OOM）。
- `npm --prefix web-ui run build`、`npm --prefix web-ui run lint`（无新增
  告警）、`make build` 均通过。
- 黑盒验证：另起一次性 Docker MySQL 8.4 容器 + 独立端口
  （`127.0.0.1:28299`）的 `zonevaultd` 实例（不是用户真实的 `0.0.0.0:28282`
  实例，未触碰真实数据/配置/活动服务），用真实 `admin`/`admininit` 登录，
  跨多个目录层级构造测试数据（根目录/嵌套子目录混合，含 9 个同前缀文件夹用于
  触发截断），headless Chrome 通过 CDP 驱动真实渲染的前端页面（不是静态
  原型），依次验证：搜索框常驻可见且居右、跨目录多结果命中+路径展示正确、
  点结果跳转（面包屑更新、面板收起、输入框清空、目标目录内容正确）、超过 8
  条命中时的截断提示文案、无匹配态、Escape 收起面板并保留关键字、点面板
  外部收起面板并保留关键字、重新聚焦非空输入框时重新展开面板、清除按钮、
  和多选态共存、760px 窄屏布局——全部符合预期。验证完成后已销毁这个一次性
  MySQL 容器、`zonevaultd` 进程和一次性 Chrome 实例。
  - 验证过程中发现两处"假阳性"：最初用 CDP 派发 Escape 键盘事件、用
    `element.click()` 模拟点击面板外部时,面板都没有收起——排查后确认是
    测试脚本本身的问题(没有真正让输入框获得焦点就发键盘事件；
    `element.click()` 只派发 `click`，不派发本项目点外部检测依赖的
    `mousedown`),不是被测代码的缺陷。改用真实的 CDP 鼠标事件
    （`Input.dispatchMouseEvent`）来聚焦/点击后，两处都符合预期。

**未做/待用户黑盒验收确认：**

- 没有用真实文件（受限于这个一次性环境没有注册真实/合成 zonefs 设备，上传的
  文件卡在后台 worker 队列里没有落地，和切片 42 黑盒验证遇到的限制一样）
  验证过"点文件类型的搜索结果跳转到其父目录"在浏览器里的真实渲染效果——这条
  路径的正确性由 Go 单测（`internal/files`/`internal/httpapi` 都覆盖了文件
  类型的命中+`path`取值）和前端 `openGlobalSearchResult` 的文件分支代码覆盖，
  但没有对着真实文件走一遍完整的点击跳转 UI 截图。
- 用户尚未从普通用户视角完成黑盒验收，也没有合并到 `main`。
