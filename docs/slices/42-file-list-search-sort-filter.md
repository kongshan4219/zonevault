# 切片 42：文件列表搜索 / 排序 / 类型筛选

状态：验收通过，已合并 `main`。

当前目录列表支持搜索、排序和类型筛选，过滤发生在分页前。

## 1. 设计依据

搜索只作用于当前目录的直接子项；跨目录查找是[切片 43](43-global-file-search.md)的独立入口。
服务端在完整结果集上过滤、排序，再分页，避免仅排序当前加载页导致跨页顺序错误。

文件夹始终排在文件前，且文件夹之间按名称升序，不受文件的排序字段和方向影响。搜索词与
类型筛选切目录时重置；排序和分页偏好在当前页面会话中跨目录保留，不写后端或本地存储。

### 1.3 过滤与分页

搜索和类型条件组合过滤，过滤后排序再分页；`total` 为过滤后的条目数。
具体参数及容错规则见[文件列表接口](../http-api/07-files/01.md)。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/front/index.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。


## 3. 字段与状态

**前端状态（`web-ui/src/pages/front/HomeShell.tsx`）。** 与[分页状态](20-file-list-pagination.md#3-字段与状态)配合的字段：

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

当前接口契约：[7. 文件管理接口(`/api/v1/files/*`)](../http-api/07-files.md)。


## 5. 数据

当前表结构：[`files`](../schema/files.md)。迁移约定见[结构变更](../schema/changes.md)。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
