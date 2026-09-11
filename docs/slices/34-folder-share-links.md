# 切片 34：目录分享链接

状态：验收通过，已合并 `main`（`51d5485`）。

分支：`feature/slice-34-folder-share-links`。

## 1. 可行性

### 1.1 解决的问题

切片 33 把单个文件的分享做成了 token 化的分享链接（生成/重新生成/取消分享、可
选过期时间），但当时明确把目录级分享排除在外（[33-file-share-links](33-file-share-links.md)
§1.3）：「目录级分享是独立需求量级（需要无认证目录列表接口、暴露子树结构、
处理子树增删的权限联动），本切片不涉及」。

现在的诉求是把这块补上：给一个**文件夹**生成一条分享链接，访问者不登录就能
浏览这个文件夹（以及要不要包含子文件夹，见 §1.5）里的文件列表，并下载/查看
其中的文件——而不是像现在这样，只能对文件夹里的每个文件单独生成链接、逐个
发给别人。

### 1.2 项目边界

- 不改后端语言/前端框架/元数据库，不加新运行时依赖——延续切片 33 的 token
  生成方式（`crypto/rand` + `hex.EncodeToString`），目录遍历用
  `internal/files.Service` 已有的树结构，不需要新的存储引擎或搜索索引。
- 仍然是"所有数据路径都要求 `zv_session`"这一鉴权前提的例外：无认证只读
  路由，只对用户主动生成的目录分享链接生效。
- Web UI 仍是唯一管理入口——生成/重新生成/取消目录分享只能在 Web UI 里操作；
  访问者看到的"浏览页面"本身要不要也算进"Web UI"，是 §1.5 要决定的点之一。

### 1.3 和切片 33 文件分享机制的关系：同一套机制的自然延伸，不是平行系统

`internal/files.Node` 本来就用同一棵树、同一张 `files` 表统一表示文件和
文件夹（`Type` 字段区分），切片 33 的 `file_shares` 表按 `file_id`
（其实是通用的 `files.id`）建主键，`SetShare`/`RevokeShare`/`GetSharedContent`
目前人为限制"只有 `Type == TypeFile` 的节点能分享"。

**技术上最省成本的路径**：放开这条限制，让同一张 `file_shares` 表、同一套
生成/重新生成/取消分享接口（`POST/DELETE /api/v1/files/{id}/share`）同时支持
文件和文件夹——按钮层面就是把切片 33 里"只在 `type === file` 时出现分享
按钮"这条限制去掉。链接本身的生成/失效/过期语义（单一活跃分享、重新生成
换 token 不改过期时间、过期读时判定）对文件夹完全适用，不需要重新设计。

真正的新增工作量集中在**分享链接被访问时的行为**：文件的分享链接直接返回
文件字节流（切片 33 已实现）；文件夹的分享链接需要返回"这个文件夹里有什么"
，这是全新的无认证接口和呈现方式，见 §1.5。

### 1.4 真实数据现状（只读诊断，未做任何写入）

对 `config.json` 配置的生产 MySQL 做了只读查询，供后面评估"要不要支持多级
嵌套"提供真实依据：

- `files` 表当前 837 个文件、**3 个文件夹**（不是深层多级目录树，规模很小）。
- 其中 `markdown`（7 个直接子项）是 S3 桶 `mark` 的桶根目录
  （`buckets.root_file_id` 指向它）——已经有切片 31 的"桶公开读"机制覆盖，
  如果目录分享也能对它生效，会出现两套公开访问机制同时作用于同一批数据的
  情况。
- `pichub`（828 个直接子项，全部是文件，没有下一级子文件夹）是一个**普通
  文件夹**，不是桶根目录——这看起来正是"目录分享"最典型的真实使用场景
  （图床式的扁平文件夹，一次性把整个相册/图集分享出去），但当前数据里没有
  出现"文件夹里还嵌套文件夹"的情况。

这两点分别指向 §1.5 和 §1.6 两个需要你决策的点。

### 1.5 关键技术方案：浏览范围 + 呈现方式（需要你决策）

这是本切片工作量的主要变量，有两个相对独立的维度：

**维度 A：分享链接是否递归到子文件夹**

- **方案 A1（递归，完整浏览）**：分享链接可以点进子文件夹继续浏览，
  链接形态类似 `/public/s/{token}/子文件夹/孙文件夹`，逐级按名字解析
  （每一级都是"在当前节点的子节点里按名字查找"，天然不会跳出分享的子树，
  不需要额外的越权检查）。符合"分享一个文件夹"通常的直觉预期（类似网盘的
  文件夹分享）。工作量：需要一个能递归解析路径的无认证接口，前端要有一个
  能做二级导航（面包屑/返回上一级）的浏览页面。
- **方案 A2（不递归，只看当前层）**：分享链接只列出这个文件夹**直接**
  包含的文件，子文件夹要么不显示、要么显示但不能点进去。工作量小很多——
  一个无认证的"列出直接子项"接口 + 一个不需要导航状态的静态列表页面。
  局限：如果分享的文件夹里确实有子文件夹（当前生产数据没有这种情况，但
  不代表以后不会有），访问者看不到里面的内容，体验不完整。

**维度 B：访问者看到的浏览页面怎么呈现**

- **方案 B1（走 Web UI，做成有设计稿的浏览页面）**：新增一个无认证的前端
  路由（比如 `/shared/:token`），配 `/design` 原型阶段出一版视觉稿，风格
  和现有 Web UI 一致（文件图标、面包屑、下载按钮）。工作量：一次完整的
  原型确认 + 前端页面开发。
- **方案 B2（后端直接吐一个简单页面/JSON，不额外做设计）**：无认证接口
  直接返回一个朴素的目录清单（文件名 + 大小 + 下载链接的最简 HTML，或者
  纯 JSON 配一个極簡的静态渲染），不追求和产品视觉一致，跳过 `/design`
  原型阶段。工作量最小，但访问者看到的页面比较"技术感"，和分享文件时
  "浏览器直接展示图片/触发下载"那种无缝体验比不够一致。

四种组合里，**A1+B1**（递归 + 正式设计页面）最接近"目录分享"这个功能名字
本身给人的预期，但工作量明显大于切片 33（新增一个无认证前端路由、一轮
`/design` 原型确认、递归路径解析接口）；**A2+B2** 最小可行，但功能观感上
更像"给这个文件夹生成一个文件清单链接"而不是"分享一个目录"。

**推荐**：**A1 + B1**——理由是"目录分享"如果做成不能进子文件夹、页面还很
简陋的版本，后续大概率还是要补齐，不如一次做到位；当前生产数据虽然还没有
嵌套目录，但这是产品能力边界问题，不应该只按现有 2-3 个文件夹的数据现状
去定形态。如果你更看重"先用起来、按最小成本验证需求"，A2+B2 是合理的
备选，之后要升级到 A1+B1 时，`file_shares` 表和生成/撤销接口都不需要改，
只需要重做无认证浏览接口和前端页面，不是推倒重来。

### 1.6 桶根目录是否允许分享（需要你决策）

`internal/files.go` 已有 `checkNotBucketRoot`，在改名/移动/删除等操作上
统一挡住桶根目录（`internal/files/files.go:320`）。目录分享要不要复用这条
限制：

- **允许分享桶根目录**：访问者能通过目录分享链接浏览整个 S3 桶的内容——
  这和切片 31 的"桶公开读"（`buckets.public_read`，走 S3 协议的匿名 GET）
  是两套不同的访问路径，同时开启会让"这个桶到底是不是公开的"这件事出现
  两个独立开关，容易讲不清楚谁覆盖谁。
- **禁止分享桶根目录（推荐）**：复用 `checkNotBucketRoot`，对桶根目录调用
  分享接口直接返回和"改名/移动/删除桶根目录"一样的
  `FOLDER_BOUND_AS_BUCKET` 错误。桶的公开访问已经有专门机制（切片 31），
  职责分开，不重叠。

### 1.7 沿用切片 33 已确认、不需要重新讨论的结论

- 只做只读浏览/下载，不支持通过分享链接上传、删除、重命名——公开路由从头
  到尾不需要认证以外的任何写权限检查，因为它压根不暴露写接口。
- 单一活跃分享、"重新生成"使旧链接失效、过期时间可选默认永久、过期读时
  判定不做后台清理——文件夹分享复用同一套 `file_shares` 语义（§1.3）。
- 分享文件夹和分享文件互不影响：文件夹被分享后，里面某个文件单独再生成
  一条自己的文件分享链接，两条链接独立存在、独立失效，不做互斥或联动。
- 文件/文件夹被移动、重命名不影响分享链接是否有效（同一套读时判定）；
  文件夹被删除（移入回收站）时其分享记录跟着物理失效，复用切片 33 §5.3
  已有的"删除时联动清理 `file_shares`"逻辑，不需要新写一遍。

### 1.8 结论（已确认）

- §1.5：选定 **A1 + B1**——分享链接支持递归进子文件夹浏览
  （`/public/s/{token}/子文件夹/孙文件夹...` 逐级按名字解析），访问者看到
  的浏览页面是新增的无认证前端路由（暂定 `/shared/:token`），走 `/design`
  出一版和现有 Web UI 风格一致的正式原型。
- §1.6：选定**禁止分享桶根目录**，复用 `checkNotBucketRoot`，对桶根目录
  调用分享接口直接返回 `FOLDER_BOUND_AS_BUCKET`（和改名/移动/删除桶根目录
  的报错一致）。

下一步进入 `/design` 原型：
1. 在"全部文件"页面的文件夹行操作里加上"分享"按钮（和文件的"分享"按钮
   位置/交互一致，只是不出现下载按钮），弹窗状态机复用切片 33 已有的六态
   设计（未分享确认/生成中/已分享/重新生成中/取消分享中/错误态），不需要
   重新设计这部分。
2. 新增一个无认证的目录浏览页面原型，覆盖：正常态（面包屑 + 子文件夹/
   文件混排列表）、空文件夹态、逐级导航态、链接失效态（token 不存在/
   已过期/对应节点被删除，统一展示为"链接不可用"）、加载态。

## 2. 原型

已产出，待确认。

### 2.1 "全部文件"页面：文件夹行加"分享"/"已分享"按钮

产出见 `designs/zonevault/pages/front/all-files.html`——原地改造，不新建
页面：

- 文件夹行的操作列（列表视图/网格视图）去掉了"只在 `type === file` 时
  才出现分享按钮"这条限制，文件夹现在和文件一样有"分享"/"已分享"按钮，
  只是文件夹没有"下载"按钮（目录整体下载/打包不在本切片范围内）。
- 分享弹窗复用切片 33 已确认的六态状态机（未分享确认/生成中/已分享/
  重新生成中/取消分享中/错误态），弹窗结构和按钮布局完全不变，只在两处
  文案上区分目标是文件还是文件夹：
  - 弹窗标题："分享这个文件" → 文件夹时是"分享这个文件夹"。
  - 未分享确认态的说明文字：文件是"直接查看 / 下载"，文件夹是"直接
    浏览……里的内容（含子文件夹），并查看 / 下载里面的文件"。
  - 已分享态的提示文案同样按文件/文件夹区分"直接查看"和"直接浏览
    （含子文件夹）"。
  - 有效期下拉、生成/重新生成/取消分享按钮、复制链接交互，文件和文件夹
    完全一致，不需要重新设计。
- 新增 3 个场景（`?scenario=share-folder-confirm|share-folder-success|
  share-folder-error-bucket-root`），分别对应"未分享文件夹·确认弹窗"、
  "已分享文件夹·展示链接"、"对桶根目录调用分享·报错"（对应 §1.6 已确认
  的禁止规则，错误文案："这个文件夹已绑定为存储桶的根目录，不支持单独
  分享，可以在'存储桶'里开启桶的公开读"）。用无头 Chrome 逐一截图核对过，
  列表视图/网格视图下文件夹行的"分享"/"已分享"按钮、三个新场景的弹窗
  文案均符合预期。

### 2.2 新增无认证浏览页面：分享的文件夹

产出见 `designs/zonevault/pages/public/shared-folder.html`（新页面，
`designs/zonevault/index.html` 已加入"分享 · 无需登录"分类下的入口）：

- 不复用 `pages/front/index.html` 那个鉴权后的侧栏外壳——没有登录态、
  没有上传/多选/重命名/删除等任何写操作入口，只有品牌头 + 面包屑 +
  文件/文件夹列表 + 每个文件一个"下载"按钮，页面本身走独立布局。
- 面包屑只在"已经往下钻了至少一层"时才显示；停留在分享链接指向的那个
  文件夹本身（分享子树的"根"）时不展示面包屑——此时面包屑只有一段，
  和标题栏的文件夹名完全重复，展示了反而是噪音。
- 子文件夹可以点击继续往下钻（对应 §1.5 选定的 A1 递归浏览），面包屑
  同步增加一段，可以点回上一级；不会显示分享子树以外的任何路径信息
  （比如这个文件夹在属主真实目录树里的上级路径），因为分享出去的这棵
  子树对访问者来说就是"根"，泄露更上层的路径名没有必要。
- 列表排序沿用"全部文件"页面的规则：文件夹排在文件前面，按名称排序。
- 5 个场景（`?scenario=root|subfolder|empty-folder|loading|
  invalid-link`）覆盖正常态（分享根目录/子文件夹两层）、空文件夹态、
  加载态、链接失效态（不区分 token 不存在/已过期/文件夹被删除，统一
  文案"这个分享链接不存在、已经过期，或者分享的文件夹已经被删除"，和
  切片 33 §1.7"不区分"的结论保持一致）。用无头 Chrome 逐一截图核对过，
  五个状态视觉和交互均符合预期。

## 3. 字段与状态

### 3.1 `internal/files.Node.Share` 的限制去掉，不新增字段

切片 33 的 `Node.Share`/`Share` 结构原样复用，不新增字段。唯一要改的是
`Node.Share` 字段注释里"仅 `Type == TypeFile` 的节点可能非 nil"这句话，
以及背后 `SetShare`/`GetSharedContent` 里对应的校验逻辑：

- `SetShare`：去掉"`n.Type != TypeFile` 就拒绝"这条限制，换成"文件/文件夹
  都可以，但文件夹如果是桶根目录（复用 `checkNotBucketRoot`）就拒绝"
  （对应 §1.6 已确认结论，报错复用现成的 `CodeFolderBoundAsBucket`）。
- `RevokeShare`：同样补上桶根目录检查，和改名/移动/删除等其它写操作的
  防御范围保持一致（即使桶根目录理论上不可能已经有分享记录）。
- `GetSharedContent`：去掉"`n.Type != TypeFile` 就当不存在"这条限制——
  token 解析到的节点现在可能是文件也可能是文件夹，类型判断交给调用方
  （§3.2 的 `ResolveSharedPath`）。

### 3.2 新增 `Service.ResolveSharedPath`：在分享根节点基础上按路径逐级下钻

```go
// ResolveSharedPath 在 GetSharedContent 定位到的分享根节点基础上，按 segments
// 逐级在子节点里按名字查找（docs/slices/34-folder-share-links.md §1.5 选定的
// 递归浏览）。segments 为空等价于 GetSharedContent 本身。中途任何一段找不到、
// 或者路径没走完就在一个文件上（文件没有子节点）——统一按"token 本身无效"
// 同一种 404 处理，不额外区分，理由和切片 29/33 里"不区分不存在/已过期"一致：
// 都是为了不让访问者从错误类型反推出"这个路径以前存在过"这类信息。
//
// 返回值同时带上 root（分享根节点本身）——实现阶段发现前端面包屑需要展示
// 分享根目录的真实名字，而 root 的名字不会出现在 segments 里（segments 只由
// "往下钻"的子节点名字组成，见 §4.1 的 rootName 补充），单独返回 target 不够。
func (s *Service) ResolveSharedPath(ctx context.Context, token string, segments []string) (root Node, target Node, ferr *Error) {
    root, ferr = s.GetSharedContent(ctx, token)
    if ferr != nil {
        return Node{}, Node{}, ferr
    }
    target = root
    for _, seg := range segments {
        if target.Type != TypeFolder {
            return Node{}, Node{}, &Error{Code: CodeNotFound}
        }
        child, ok := s.FindChild(ctx, target.OwnerID, &target.ID, seg)
        if !ok {
            return Node{}, Node{}, &Error{Code: CodeNotFound}
        }
        target = child
    }
    return root, target, nil
}
```

路径分段复用 `ResolvePath`（`internal/files.go:1014`）已有的
`strings.TrimPrefix(path, "/")` + `strings.Split(..., "/")` 规则，保持和
现有"按路径定位节点"逻辑一致，不重新发明一套分段规则。

这个方法天然把访问者限制在分享出去的子树内：每一步都是"在当前节点的
子节点里按名字找"，不存在"输入 `..` 或者拼一个已知 id 跳出子树"的问题
——从头到尾没有出现除分享根节点以外的任何节点 id，访问者也拿不到。

### 3.3 分享链接展示的 URL：文件和文件夹不是同一个地址空间

延续 §1.5 选定的 B1（正式浏览页面），生成/重新生成接口返回给前端展示的
`share.url` 按节点类型分两种：

- **文件**：`{scheme}://{host}/public/s/{token}`——不变，直接指向内容
  本身（可以贴到 `<img>`/聊天工具直接预览），沿用切片 33。
- **文件夹**：`{scheme}://{host}/shared/{token}`——新增，指向可浏览的
  前端页面（§3.4），不是内容本身。

`GET /public/s/{token}[/路径...]` 这个后端路由本身**同时**承载两件事
（按解析到的目标节点类型分流，见 §4.1）：文件返回字节流，文件夹返回
目录清单 JSON。`/shared/{token}` 这个前端路由只是那个"浏览页面"的壳，
真正的数据来自它内部调用的、和文件下载同一个 `/public/s/{token}/...`
入口——没有另开一套无认证 API 前缀。

### 3.4 前端新增无认证路由 `/shared/:token/*`

`web-ui/src/App.tsx` 的路由树里，在 `<BrowserRouter>` 顶层新增一条**不
经过登录态检查**的路由（和 `/login` 同级，不在现有鉴权后的 `<Outlet>`
子树里）：

```tsx
<Route path="/shared/:token/*" element={<SharedFolderPage />} />
```

新页面 `web-ui/src/pages/public/SharedFolder.tsx`：

- 不引入侧栏/上传/多选等任何 `HomeShell` 的组件——独立、极简的页面，
  对应原型 `designs/zonevault/pages/public/shared-folder.html`。
- 当前路径从路由的 `*` 通配段解析（每段先 `decodeURIComponent`），不
  单独维护一份"当前目录"状态——面包屑、请求参数都从 URL 现算，浏览器
  前进/后退、直接分享某个子路径的深链接都天然可用。
- 请求 `GET /public/s/{token}/{编码后的路径}`（无 cookie，不需要
  `adminFetch` 那层鉴权封装，用普通 `fetch`）：
  - 响应是 `Content-Type: application/json` → 渲染目录清单（§4.1）。
  - 响应非 2xx（含 404）→ 展示"链接不可用"错误态。
  - 其它情况（比如响应是文件字节流）理论上不会发生——URL 里的路径
    如果指向一个文件，浏览器地址栏直接打开这个 React 路由是不对的用法
    （正常入口应该是清单里的"下载"链接，指向的是 `/public/s/...` 而不是
    `/shared/...`），出现时按错误态兜底处理，不专门为它设计状态。
- 文件行的"下载"是普通 `<a href="/public/s/{token}/{路径}/{文件名（编码
  后）}">`，不发 XHR——复用 §4.1 现有的字节流响应，浏览器原生处理。
- 文件夹行点击用 `react-router` 的 `<Link>` 导航到
  `/shared/{token}/{路径}/{子文件夹名（编码后）}`，触发新一轮的
  `GET /public/s/{token}/...` 请求。

## 4. 接口

### 4.1 `GET /public/s/{token}` 与 `GET /public/s/{token}/{path...}`（改造，替代原来的单一文件字节流路由）

`internal/httpapi/public_handlers.go` 里的路由从一条改成两条，指向同一个
处理函数（Go 1.22+ 的 `{path...}` 通配段不匹配"没有多余路径"的裸
`{token}` 情况，两条都要注册）：

```go
mux.HandleFunc("GET /public/s/{token}", s.handlePublicShared)
mux.HandleFunc("GET /public/s/{token}/{path...}", s.handlePublicShared)
```

处理逻辑：

1. 取 `token`、`path`（裸 token 请求时 `path` 为空字符串），按 §3.2 的
   分段规则切成 `segments`，调用 `Files.ResolveSharedPath(ctx, token,
   segments)`。
2. 解析失败（`CodeNotFound`，含 token 不存在/已过期/中途任意一段找不到/
   文件被当文件夹下钻）→ 纯文本 `404`，不套 JSON 信封，沿用切片 33 §4.3
   已确认的"不区分 + 纯文本"结论。
3. 解析到的节点是**文件**：字节流响应，逻辑和切片 33 完全一致（内容位置
   解析失败/设备不可用 `503`，成功走 `ServeContent`，`Content-Type` 猜
   后缀、`Content-Disposition: inline`，Range/条件请求全支持）。
4. 解析到的节点是**文件夹**：`200 application/json`，响应体：

   ```json
   {
     "rootName": "项目文档",
     "name": "2026-Q3",
     "items": [
       { "name": "Q3 复盘.pptx", "type": "file", "sizeBytes": 3774873, "modifiedAt": "2026-09-02T10:05:00Z" },
       { "name": "子文件夹", "type": "folder" }
     ]
   }
   ```

   `rootName` 是分享根目录（token 本身对应的节点）的真实名字，不是当前
   这一层的名字——分享根目录的名字不出现在 URL 路径里（路径只由"往下钻"
   的子节点名字组成），前端拼面包屑"根目录名 / .../ 当前目录名"要靠这个
   字段，这是实现阶段发现的一处必要补充（不影响已确认的接口路径/方法/
   基本形状）。只返回**这一层**直接子节点（下一层由前端导航到对应路径
   再发一次请求要，不在一个响应里递归展开整棵子树，避免大目录一次性
   返回过大）；`items` 排序规则和"我的文件"列表一致：文件夹在前、按
   名称排序。**不
   返回 `id`/`share` 等内部字段**——访问者的整个导航过程只按名字走
   （§3.2），没有理由把内部 UUID 或者子节点自己的分享状态暴露出去；即使
   子树里某个文件/文件夹自己另外还有一条独立分享记录，在这个清单里也
   不体现（和该文件/文件夹是否被单独分享互不影响，见 §1.7 已确认结论）。

| HTTP 状态 | 触发条件 |
| :--- | :--- |
| 404 | token 不存在 / 已过期 / 路径中任意一段找不到 / 路径没走完就在文件上 |
| 503 | 目标是文件，但内容所在设备当前不可用 |
| 200 | 目标是文件夹：`application/json` 目录清单；目标是文件：原始内容 |
| 206/304/412/416 | 目标是文件时的标准 Range/条件请求分支，不变 |

### 4.2 `POST/DELETE /api/v1/files/{id}/share`（行为扩展，路径和方法不变）

延续切片 33 的接口形状（请求体 `{expiresAt}`、成功 `200`/`204`），扩展点：

- `{id}` 现在可以指向文件**或**文件夹（原来只接受文件）。
- 新增一种 400 错误：`{id}` 指向的文件夹是某个 S3 桶的根目录（对应
  §1.6/§3.1 的 `checkNotBucketRoot`），复用 `FOLDER_BOUND_AS_BUCKET`
  （和改名/移动/删除桶根目录报同一个错误码，`docs/HTTP_API.md` 已有
  先例）。
- 响应体（§3.3 的 `toFileNodeResponse`）里 `share.url` 按节点类型分流：
  文件夹返回 `/shared/{token}` 形式，文件仍是 `/public/s/{token}` 形式。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `NOT_FOUND` | `{id}` 不存在或不属于当前用户（不变） |
| 400 | `INVALID_REQUEST` | `expiresAt` 不是合法 RFC3339，或不晚于当前时间（不变；去掉了切片 33 里"`{id}` 是文件夹就报错"这一条） |
| 400 | `FOLDER_BOUND_AS_BUCKET` | `{id}` 指向的文件夹是某个 S3 桶的根目录（新增） |

`DELETE /api/v1/files/{id}/share`（取消分享）同理：去掉"文件夹报
`INVALID_REQUEST`"这条限制，新增桶根目录的 `FOLDER_BOUND_AS_BUCKET`。

## 5. 数据

**不新增表，不新增迁移**——`file_shares` 表（`0035_files_share_links.up.sql`）
的 `file_id` 从设计之初就是通用的 `files.id`，本来就没有区分过文件还是
文件夹，切片 33 只是在应用层（`SetShare`）人为加了一条"仅文件"的限制。
本切片纯粹是去掉这条应用层限制（§3.1），数据库表结构和现有 5 个字段
`file_id`/`token`/`expires_at`/`created_at` 原样不动。

验收通过、结论稳定后需要回写的文档：`docs/SCHEMA.md` §3.13 `file_shares`
的说明段落里"单个文件的分享链接"要改成"单个文件或文件夹的分享链接"，
字段表格本身不用改。

## 6. 实现与验收

### 6.1 改动范围

- 后端 `internal/files`：`SetShare`/`RevokeShare` 去掉"仅文件"限制、改为
  复用 `checkNotBucketRoot`（§3.1）；`GetSharedContent` 去掉"仅文件"限制；
  新增 `Service.ResolveSharedPath`（§3.2，返回 `root`/`target` 两个节点，
  比设计稿多返回一个 `root`——实现阶段发现前端面包屑需要分享根目录的真实
  名字，已在 §3.2/§4.1 就地补充说明，不是接口路径/方法层面的变更）。
- 后端 `internal/httpapi`：`public_handlers.go` 路由从单一 `GET /public/s/{token}`
  改为两条（裸 token + `{path...}` 通配），统一进 `handlePublicShared`，
  按 `ResolveSharedPath` 解析到的目标节点类型分流成
  `writeSharedFileContent`（原逻辑不变）/`writeSharedFolderListing`（新增，
  §4.1 JSON 形状）；`file_handlers.go` 的 `shareURL` 按节点类型分流
  `/public/s/{token}` 与 `/shared/{token}`；顺带修了一个既有 bug——
  `mapFilesError` 从未处理过 `files.CodeFolderBoundAsBucket`，之前会落到
  `default` 返回 `500`（响应体里的 `error.code` 本身一直是对的，只有
  HTTP 状态和提示文案错，因为 `writeError` 直接用 `ferr.Code`、不经过
  `mapFilesError`）——这个修复同时纠正了 Move/BatchMove/Delete/BatchDelete
  这几个既有接口在同一错误上的返回状态，不只是本切片新增的分享接口。
- 前端：新增 `web-ui/src/api/publicShare.ts`（`SharedItem`/
  `SharedFolderListing`/`fetchSharedFolder`/`sharedFileHref`/
  `sharedFolderPagePath`）、`web-ui/src/pages/public/SharedFolder.tsx`
  （无认证浏览页面，§3.4）；`App.tsx` 新增 `/shared/:token/*` 路由，在
  现有登录态检查之前按 `location.pathname` 分流，不经过 `checkSession`；
  `HomeShell.tsx` 的分享按钮去掉"仅文件"限制、按 §1.6 对桶根目录禁用并
  提示、弹窗文案按目标类型分流（§2.1）；`styles.css` 新增
  `.shared-page`/`.shared-panel` 等分享页专用样式（面包屑/表格/操作按钮
  复用全局已有的 `.breadcrumb`/`.data-table`/`.op-btn`，未重复定义）。
- 原型：`designs/zonevault/pages/front/all-files.html`（文件夹行分享按钮
  改造 + 3 个新场景）、`designs/zonevault/pages/public/shared-folder.html`
  （新页面 + 5 个场景），已同步到 DesignSync，作为实现的交互基线。
- 测试：`internal/files/files_test.go` 用
  `TestSetShareAllowsFolder`/`TestRevokeShareAllowsFolder`/
  `TestSetShareRejectsBucketRootFolder`/`TestRevokeShareRejectsBucketRootFolder`
  替换原来断言"文件夹被拒绝"的两个测试，新增
  `ResolveSharedPath` 的 5 个测试（空路径等价根节点、多级下钻、未知路径
  段 404、下钻到文件上 404、不会越出分享子树）；
  `internal/httpapi/file_handlers_test.go` 用
  `TestSetShareAllowsFolderThenBrowseRecursively`（搭建嵌套目录、分享根
  目录、验证裸 token 和带路径两种请求的清单/`rootName`/文件内容）和
  `TestSetShareRejectsBucketRootFolder`（400 + `FOLDER_BOUND_AS_BUCKET`）
  替换原来的 `TestSetShareRejectsFolder`；请求辅助函数
  `doPublicFileContentRequest` 改名并加 `path` 参数为
  `doPublicSharedRequest`，5 个既有调用点同步更新。
- 文档：`docs/HTTP_API.md`（§7.1 `share` 字段说明放开到文件夹、
  §7.14/§7.15 扩展、§14.7 补上分享接口的桶根目录保护、§16 拆分成
  16.1/16.2/16.3 三小节覆盖文件内容/目录清单/前端浏览页面三种情形）、
  `docs/SCHEMA.md`（§3.13 措辞更新，表结构未变）随本切片同步回写。

### 6.2 自动化验证

`GOCACHE`/`GOTMPDIR` 落在 `/srv/cache`（不用会触发主机 OOM 的 `/tmp` 内存盘）：

| 命令 | 结果 | 备注 |
| :--- | :--- | :--- |
| `npm --prefix web-ui run build` | 通过 | `tsc -b && vite build`，无类型错误 |
| `make build` | 通过 | 二进制产物在 `build/zonevaultd`（`.gitignore` 已覆盖，不提交） |
| `make test`（全量 `-p 1 ./...`，15 个包） | `ok`，全部通过 | `auth`/`config`/`devices`/`idgen`/`messages`/`migrate`/`storage`/`uploadcache`/`webui`/`cmd/zonevaultd` 秒级或命中缓存；`files` 849.4s、`httpapi` 2070.7s、`s3` 437.5s、`s3api` 461.1s、`zonewrite` 877.7s，耗时分布和切片 33 §6.2 记录的既有基线（每包整包重放迁移的固定开销）一致，不是本次改动新引入的变慢 |

### 6.3 真实服务器黑盒验证（一次性、隔离环境，未触碰生产）

现有活跃实例（`go run ./cmd/zonevaultd`，pid 184677，监听 `:28282`/`:29000`，
连的是 `config.json` 里的生产 MySQL）全程未停止、未重启、未重新配置——
验证前后用 `ss -tlnp` 核对过这两个端口自始至终只被这一个 pid 占用。黑盒
验证改用一次性 Docker MySQL 8.4 容器（`zv-e2e-share34`，端口 33062，验证
结束已 `docker rm -f`）+ 本次编译出的 `build/zonevaultd` 二进制，指向独立
的临时 `config.json`（监听 `127.0.0.1:38284`/`38285`），验证完整走完后
进程和容器均已清理，没有任何残留。

1. **递归目录浏览、面包屑、下载三件事**：种了一份形状贴近真实生产数据
   （§1.4 提到的"扁平图床文件夹"和"有嵌套"两种情况都覆盖）的测试树——
   根文件夹"项目文档"下有子文件夹"2026-Q3"和文件"笔记.txt"，
   "2026-Q3"下有文件"预算.txt"，全部中文名字。分享"项目文档"后：
   - 无头 Chrome 访问 `/shared/{token}`（分享根）：品牌头、文件夹图标+
     标题、不显示面包屑（§2.2 已确认的"根节点不展示面包屑"规则）、
     数据表列出"2026-Q3"（可点）和"笔记.txt"（42 字节，本地时区
     modifiedAt 正确换算）、"下载"链接存在、页脚文案存在——截图核对
     符合预期。
   - 点进 `/shared/{token}/2026-Q3`：面包屑正确显示"项目文档 / 2026-Q3"
     （"项目文档"是可点回根的链接），标题"2026-Q3"，数据表列出
     "预算.txt"（88 字节，modifiedAt 正确），"下载"链接存在——截图核对
     符合预期。
   - `GET /public/s/{token}/2026-Q3` 的 JSON 响应体 `rootName` 为
     "项目文档"、`name` 为"2026-Q3"，验证了 §4.1 实现阶段补充的
     `rootName` 字段确实按设计工作。
   - 访问一个不存在的子路径段 → 纯文本 `404`，和 §4.1 表格一致。
2. **桶根目录禁止分享**：单元测试和 httpapi 测试均已覆盖
   `FOLDER_BOUND_AS_BUCKET`（§6.1 提到的 `mapFilesError` bug 修复也由这
   两组测试验证），未额外对隔离环境里的真实桶数据重复做 e2e 请求——
   测试覆盖已经是端到端的（走真实 HTTP handler，非 mock）。
3. **文件分享路径未受影响**：切片 33 已有的 `internal/httpapi` 测试套件
   全量跑过（§6.2），`writeSharedFileContent` 是原样搬迁的代码路径，
   未单独重复 e2e 验证。

上述验证共同覆盖了 §1.5（递归浏览+正式浏览页面）、§1.6（桶根目录禁止
分享）、§3.2/§4.1（`ResolveSharedPath`/`rootName` 补充）、§3.4/§4.1
（前端浏览页面实际渲染）里写下的全部关键结论，全部符合预期，没有发现
需要改代码的问题。

### 6.4 未操作真实环境的确认

本切片实现与自验证过程中：

- 未停止、重启、替换、重配现有活跃 `zonevaultd` 实例（pid 184677，
  `:28282`/`:29000`），全程用 `ss -tlnp` 核对未被触碰。
- 未对生产 MySQL 做任何写入——本切片不涉及新迁移，没有对生产库执行任何
  DDL/DML；§1.4 的生产数据现状调研是只读 `SELECT`。
- 未执行 `go install`，未覆盖已安装二进制；`make build` 产物在项目内
  `build/`（已 `.gitignore`）。
- 一次性 Docker 容器（`zv-e2e-share34`）和临时 `zonevaultd` 进程
  （端口 38284/38285）已在验证结束后清理，不留残留。
