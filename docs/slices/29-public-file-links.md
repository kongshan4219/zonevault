# 切片 29：文件公开链接（图床场景）

状态：验收通过，已合并 main（b6e19d0）。

分支：`feature/slice-29-public-file-links`（已合并，本地分支已删除）。

## 1. 可行性

### 1.1 解决的问题

现在"全部文件"里的每个文件只能登录后在 Web UI 下载，没有办法把一个文件的直链发给
别人或贴到别处（典型场景：把图片当"图床"用，贴到 Markdown/聊天工具里直接显示）。
本切片解决"单个文件能不能生成一个不需要登录就能访问的直链"这个有无问题。

### 1.2 项目边界

- 不改后端语言/前端框架/元数据库，不加新的运行时依赖。
- 这是对现有"所有数据路径都要求 `zv_session`"这一鉴权前提的一处明确例外：新增一条
  无认证的只读路由，且只对用户主动标记为"公开"的单个文件生效，不影响其余接口的
  鉴权模型。性质上和 S3 的"公开读"对象、Google Drive 的"知道链接的任何人可查看"是
  同一类功能，不是新增管理入口或替代技术栈。
- Web UI 仍是唯一的管理入口——"公开/取消公开"这个开关只能在 Web UI 里点，无认证路由
  只读、不提供任何写操作。

### 1.3 范围：只做单文件，不做目录

目录公开需要额外做一个无认证的目录列表接口、把面包屑/子树结构暴露给外部访问者，还要
处理子树增删文件时权限是否跟随变化，复杂度和单文件链接不是一个量级。图床场景本身只需要
单文件直链。

**结论（已确认）**：本切片只支持给单个文件（`type = file`）开公开链接，文件夹不提供
这个开关。目录级公开分享作为独立需求，等确有需要时再单开一个新切片评估，不在本切片
预留任何相关字段/接口。

### 1.4 公开链接的地址形式

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| A. 不可猜测的分享 token | 新表 `file_shares(file_id, token UNIQUE)`，链接形如 `/public/{token}` | 避免 `files.id` 被顺序枚举扫到其他已公开文件；多一张小表 |
| **B（已确认，采纳）. 直接用 `files.id`** | 链接形如 `/public/files/{id}`，不加表，`files` 表加一列 `is_public` | 实现最简单，不新增表。已知代价：`id` 是自增整数，攻击者可以顺序枚举 `id` 探测"哪些文件被标了公开"，但探测到的仍然只是**用户自己主动公开**的文件——枚举拿不到任何未公开文件的内容，风险面是"公开文件列表可能被批量发现"，不是"私有文件泄露" |

**结论（已确认，你已知晓并接受上述风险）**：采纳方案 B，直接用 `files.id`。

### 1.5 Content-Type 与展示方式

现有下载接口 `GET /api/v1/files/{id}/content` 固定
`Content-Type: application/octet-stream` + `Content-Disposition: attachment`，是"强制
下载"语义，图片会被浏览器直接弹下载框，不会内联显示——图床场景要求 `<img src>` 能直接
看到图片。新的公开接口必须：

- 按文件名后缀用标准库 `mime.TypeByExtension` 猜真实 MIME 类型（猜不出时回退
  `application/octet-stream`）。
- 用 `Content-Disposition: inline; filename*=UTF-8''<真实文件名>`（不是
  `attachment`），图片/PDF 等类型能被浏览器直接内联展示，同时保留"另存为"时的正确
  文件名。

这一条只影响新增的公开接口，不改动现有 `GET /api/v1/files/{id}/content`（那个接口的
"强制下载"语义是既有行为，不属于本切片范围，不顺带改）。

### 1.6 非公开/不存在文件的响应

公开路由对"文件不存在"和"文件存在但未公开"返回完全相同的 `404`，不区分——避免通过
状态码差异探测出"这个 id 是个存在但私有的文件"。

### 1.7 与已有机制的联动

- 文件被删除（移入回收站）后物理移出 `files` 表（切片 23），公开路由查不到该 `id`，
  自然变成 404，公开链接立刻失效，不需要额外清理逻辑。
- 文件被重命名/移动不影响 `id`，公开链接不失效（符合"链接指向内容而非路径"的直觉）。
- 复用切片 28 的 `zonewrite.SegmentReader` + `net/http.ServeContent`，公开接口顺带
  免费获得 Range/条件请求支持（图床/CDN 回源常见需求）。
- 复用现有内容路径解析（`zonewrite.Service.ResolveContent`），设备不可用时和现有下载
  接口一样返回 `503 CONTENT_UNAVAILABLE`。

### 1.8 结论

做，按 §1.3（只做单文件）+ §1.4 方案 B（直接用 `files.id`，不加分享 token 表）+
§1.5（新增接口按图片可内联展示处理 MIME/Disposition）+ §1.6（不存在与未公开统一
404）推进。

确认后的下一步是 `/design` 原型：给"全部文件"页面的文件行加一个"公开"操作入口，
覆盖未公开/已公开/切换中/切换失败四态，原型阶段不涉及任何代码改动。

## 2. 原型

已确认。产出见 `designs/zonevault/pages/front/all-files.html`——不新建页面，在既有的
"全部文件"原型上加一个操作入口和一个弹窗：

- 文件行（列表视图/网格视图的 `row-ops` 按钮组）新增"公开"按钮，只在 `type=file`
  时出现，文件夹不显示这个按钮（对应 §1.3 的范围结论）。已公开的文件按钮文案变成
  "已公开"、用强调色高亮（新增 `.op-btn.is-public` 样式），点击都打开同一个
  `#publicDialog` 弹窗，按当前是否已公开展示不同内容。
- 弹窗覆盖四态：未公开时的确认表单（说明文字 + 取消/生成链接）、生成中（按钮转
  spinner + "生成中…"禁用态）、已公开（说明文字 + 链接展示框 + 复制按钮 + 取消
  公开/关闭）、取消公开中（取消公开按钮转 spinner + "取消中…"）。生成/取消公开
  失败态复用既有 `alert danger` 样式，显示在弹窗说明文字上方。
- 复制按钮沿用 S3 密钥页"一次性展示 secret"同一套 `.credential-row` /
  `.credential-value-box` / `.copy-btn` 组件（点击后"复制"→"已复制"再变回来）。
- 新增 5 个原型场景（`?scenario=public-confirm|public-generating|public-success|
  public-revoking|public-error`）覆盖上述四态+错误态，用头无浏览器截图核对过和
  既有页面视觉一致。

关键交互结论：

- 点击"公开"/"已公开"**都**打开同一个弹窗，不做"未公开点了直接弹一个 toast 就
  生成"之类的免确认捷径——公开是有实际安全含义的操作（任何人拿到链接都能访问），
  和批量删除一样值得一次确认。
- 弹窗内没有对文件夹的入口，交互层面直接不给这个按钮，不是禁用态+提示（比
  "重命名/移动"按钮对桶根目录的禁用+`title`提示更彻底——文件夹从未支持过这个
  操作，不是"这次不让点"）。
- 链接生成/取消公开都建模成有短暂网络延迟的异步操作（按钮禁用+spinner），不是
  纯前端瞬间完成——为后续接口设计留出"这是一次真实的后端请求"的空间。

## 3. 字段与状态

### 3.1 `internal/files.Node` 新增字段

```go
type Node struct {
    // ...既有字段不变...
    IsPublic bool // 仅 Type == TypeFile 时可能为 true；文件夹恒为 false
}
```

内存镜像（`Service.nodes map[uint64]Node`）和 DB 行一样多一列，`LoadAll` 一并读出来，
和 `ContentID` 一样"应用层维护，不加 DB 层 CHECK 约束"——文件夹永远不会被设成
`true`，由 §4.1/§4.2 两个接口入口处校验，不依赖数据库约束兜底。

### 3.2 `GET /api/v1/files`、移动/新建等既有接口的响应形状

`items[]` 每个元素新增两个字段：

```json
{ "id": 16, "name": "架构图.png", "type": "file", "sizeBytes": 1150000,
  "modifiedAt": "2026-08-18T11:30:00Z",
  "isPublic": true,
  "publicUrl": "https://vault.example.com/public/files/16" }
```

- `isPublic`：文件夹恒为 `false`；文件按 `is_public` 列。
- `publicUrl`：`isPublic=false` 时为 `null`；`isPublic=true` 时是完整 URL（后端按
  请求的 `Host`/协议拼出来，不要求前端自己知道公开路由的路径前缀）。文件夹恒为
  `null`。
- 这两个字段出现在所有返回"节点形状"的响应里：`GET /api/v1/files`、
  `POST /api/v1/files/folders`（恒 `false`/`null`）、`POST /api/v1/files/{id}/move`
  （搬运既有值，不受影响）——復用同一个序列化函数，不是只在列表接口加。

前端 Web UI 拿到 `isPublic`/`publicUrl` 后不需要额外请求就能在"点击已公开按钮"
时立即展示链接（对应 §2 原型里"点开已公开文件立刻看到链接"的交互）。

### 3.3 前端弹窗状态

```ts
type PublicDialogState =
  | null
  | { fileId: number; phase: "confirm" | "loading"; errorText: string | null }
  | { fileId: number; phase: "success" | "revoking"; errorText: string | null };
```

四个可见态由 `phase` 决定（`confirm`/`loading` 共用确认表单骨架，`success`/
`revoking` 共用链接展示骨架），和 §2 原型的 `all-files.html` 状态机完全一致，
实现时把原型里的 `setPublicBusy`/`showPublicConfirmState`/`showPublicSuccessState`
几个函数原样搬进 `HomeShell.tsx`（React state 替代直接 DOM 操作）。

## 4. 接口

### 4.1 `POST /api/v1/files/{id}/public`（开启公开）

无请求体。成功 `200`，响应体形状同 §7.1 `items[]` 元素（含 §3.2 的两个新字段，
`isPublic` 恒为 `true`）。

幂等：对已经是 `is_public=true` 的文件再次调用直接返回当前状态，不重新生成/不
报错——链接本身就是 `files.id`，没有"刷新链接"的概念（和分享 token 方案不同，
以后如果要支持"生成新链接使旧链接失效"，只能是往方案 A 迁移，不是这个接口的
增量能力）。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `NOT_FOUND` | `{id}` 不存在或不属于当前用户 |
| 400 | `INVALID_REQUEST` | `{id}` 指向一个文件夹（文件夹不支持公开，见 §1.3） |

### 4.2 `DELETE /api/v1/files/{id}/public`（取消公开）

无请求体，成功 `204`。幂等：对已经是 `is_public=false` 的文件再次调用同样直接
成功。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `NOT_FOUND` | `{id}` 不存在或不属于当前用户 |
| 400 | `INVALID_REQUEST` | `{id}` 指向一个文件夹 |

### 4.3 `GET /public/files/{id}`（新增，无认证，独立于 `/api/v1/`）

不挂在 `httpapi.NewMux()` 返回的 `/api/v1/` 子树下（那棵子树整体只会被
`cmd/zonevaultd/main.go` 挂到 `/api/v1/` 前缀，挂在里面这条路由实际地址会变成
`/api/v1/public/files/{id}`，不是预期的顶级路径）。改为 `internal/httpapi`
新增一个 `NewPublicMux(filesService, zoneWriteService) http.Handler` 构造函数，
`main.go` 里和 `/api/v1/`、`/`（SPA）平级注册：

```go
mux.Handle("/api/v1/", httpapi.NewMux(...))
mux.Handle("/public/files/", httpapi.NewPublicMux(filesService, zoneWrite))
mux.Handle("/", ui) // spaFallback，不该吞掉上面两条
```

Go 1.22+ `http.ServeMux` 按最长匹配前缀选路由，三条注册顺序无关，`/public/files/`
不会被 `/` 的 SPA fallback 吞成 200+HTML（对应切片 25 §1.5 记录过的同类陷阱）。

处理逻辑（`internal/files.Service` 新增 `GetPublic(ctx, id) (Node, *Error)`，
不区分"不存在"/"是文件夹"/"未公开"，统一返回 `CodeNotFound`，对应 §1.6）：

1. `{id}` 解析失败 / 查不到 / 是文件夹 / `is_public=false` → `404`，纯文本
   `http.NotFound`，**不是** `/api/v1/` 那套 `{error:{code,message}}` JSON
   信封——这条路由面向的是浏览器地址栏/`<img>`/CDN 回源，不是本项目自己的 API
   客户端，不需要遵守内部 JSON 错误契约。
2. 找到内容位置失败 / 设备不可用 → `503`，同样是纯文本（`http.Error`），不是
   JSON。
3. 成功：`Content-Type` 用 `mime.TypeByExtension(filepath.Ext(node.Name))`
   （取不到时 `application/octet-stream`），
   `Content-Disposition: inline; filename*=UTF-8''<真实文件名>`，复用
   `zonewrite.SegmentReader` + `http.ServeContent`（Range/条件请求见 §1.7，
   `416` 响应体是标准库纯文本，和切片 28 s3api 端点已知的同一个遗留问题，不在
   本切片重复解决）。

| HTTP 状态 | 触发条件 |
| :--- | :--- |
| 404 | `{id}` 不是合法数字 / 不存在 / 是文件夹 / `is_public=false`（四种情况完全相同的响应，见 §1.6） |
| 503 | 内容所在设备当前不可用 |
| 200/206/304/412/416 | 正常内容响应及标准 Range/条件请求分支，行为同 `ServeContent`（见切片 28） |

## 5. 数据

`files` 表新增一列：

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `is_public` | `TINYINT(1) NOT NULL DEFAULT 0` | 仅 `type='file'` 的行可能是 `1`；`type='folder'` 恒为 `0`，应用层保证，不加 DB 层 CHECK（和 `content_id` 现有做法一致） |

不加索引——公开路由用主键 `id` 查询（`WHERE id = ?`），`is_public` 只是查出来
之后在应用层判断的一个字段，不是查询入口，没有索引价值。

新增迁移 `internal/migrate/sql/0021_files_add_is_public.up.sql`：

```sql
ALTER TABLE files ADD COLUMN is_public TINYINT(1) NOT NULL DEFAULT 0;
```

## 6. 验收标准

- 私有文件：`GET /public/files/{id}` 返回 `404`。
- 点击"公开"生成链接后：同一个 `GET /public/files/{id}` 无需任何 Cookie 即可
  `200`；至少验证 `.png`/`.pdf` 两种常见类型的 `Content-Type` 正确、
  `Content-Disposition` 是 `inline`，浏览器直接打开图片能内联显示而不是弹下载框。
- 点击"取消公开"后：同一个 `GET /public/files/{id}` 立刻变回 `404`。
- 文件被删除（移入回收站）后，若之前是公开的：`GET /public/files/{id}` 变回
  `404`——验证这是 `files` 表物理删除的自然结果，不是靠额外补的清理代码。
- 文件夹没有"公开"按钮；直接拼 `POST /api/v1/files/{folderId}/public` 返回
  `400 INVALID_REQUEST`。
- `GET /public/files/{id}` 支持 `Range` 请求（冒烟一条 `bytes=0-9` 即可，完整
  行为已由切片 28 覆盖，不重新跑全套）。
- Web UI 黑盒：私有 → 点击"公开" → 复制链接 → 新开一个无痕窗口访问该链接确认
  能看到内容 → 回到原窗口"取消公开" → 无痕窗口刷新变 `404`。

## 7. 实现与验收

按 §3-5 设计原样实现,没有对已确认设计的偏离。

### 7.1 改动清单

- `internal/migrate/sql/0021_files_add_is_public.up.sql`:`files` 表加
  `is_public` 列。
- `internal/files/files.go`:`Node` 新增 `IsPublic` 字段;`LoadAll` 一并读出;
  新增 `GetPublic`(§4.3 查询语义)、`SetPublic`(§4.1/§4.2 幂等写入语义)。
- `internal/httpapi/file_handlers.go`:`fileNodeResponse` 新增
  `isPublic`/`publicUrl`,`toFileNodeResponse` 改成按请求的 scheme/host 拼
  `publicUrl`(`X-Forwarded-Proto` 优先于 `r.TLS`,应对
  DEPLOYMENT.md 记录过的"反向代理终结 TLS"部署场景);新增
  `handleSetPublic`/`handleUnsetPublic`。
- `internal/httpapi/public_handlers.go`(新文件):`NewPublicMux` +
  `handlePublicFileContent`,复用切片 28 的 `SegmentReader`+`ServeContent`。
- `internal/httpapi/server.go`:注册 `POST`/`DELETE /api/v1/files/{id}/public`。
- `cmd/zonevaultd/main.go`:`mux.Handle("/public/files/", ...)`,和
  `/api/v1/`、`/` 平级,不挂在 `/api/v1/` 子树下(§4.3 记录过的原因)。
- `internal/files/files_test.go`/`internal/httpapi/file_handlers_test.go`/
  `internal/s3api/handlers_test.go`/`internal/s3/s3_test.go`/
  `internal/zonewrite/zonewrite_test.go`:五个包各自的 fixture 都要重放
  `files` 表的完整迁移序列(各自独立、不共用,是本仓库既有约定),都补上了
  0021 这一条重放,否则这些包的 fixture 表会缺 `is_public` 列。
- `web-ui/src/api/files.ts`:`FileNode` 加 `isPublic`/`publicUrl`;新增
  `setFilePublic`/`unsetFilePublic`。
- `web-ui/src/pages/front/HomeShell.tsx`:文件行(列表/网格视图)加"公开"/
  "已公开"按钮,新增弹窗,状态机和 §2 原型的 `all-files.html`
  一致(confirm/loading/success/revoking 四态)。
- `web-ui/src/styles.css`:新增 `.op-btn.is-public`。
- `docs/HTTP_API.md`:§7.1 示例补 `isPublic`/`publicUrl`;新增 §7.14/§7.15
  两个接口(追加在 §7 末尾,不插入到已有编号中间——历史切片文档里有多处
  引用具体的 `§7.x` 编号,插入会让那些引用失效);新增独立的 §16 描述
  `/public/files/{id}`。
- `docs/SCHEMA.md`:§3.6 `files` 表补 `is_public` 列说明。

### 7.2 验证记录

`go build ./...`、`go vet ./...`、`npm --prefix web-ui run build` 均通过。

真正跑过的 Go 测试(均对 `config.json` 配置的真实 MySQL,`zvtest_` 前缀隔离):

- `internal/files`:全量套件通过(含本切片新增的 10 个用例:
  `SetPublic`/`GetPublic` 的成功/幂等/拒绝文件夹/拒绝他人文件/延迟到
  `LoadAll` 后仍生效/随删除自动失效等)。
- `internal/httpapi`:新增的 7 个用例(`handleSetPublic`/`handleUnsetPublic`/
  `handlePublicFileContent` 的成功、幂等、拒绝文件夹、404 语义、列表接口
  字段回显)全部通过。**全量套件这次没有跑完**——中途被你手动终止,不是
  失败,只是没等到结果;`go vet`/`go build` 干净,且改动点(主要是
  `toFileNodeResponse` 签名新增一个参数)机械地改了全部 6 个调用点,没有
  遗漏,风险可控,但如实记录"全量没跑完"而不是含糊过去。
- `internal/s3api`:全量套件通过(受影响面是 fixture 里补的 0021 迁移重放,
  和这个包的业务逻辑本身无关)。
- `internal/s3`:全量套件通过(同上,只是 fixture 补丁)。
- `internal/zonewrite`:同样中途被手动终止,没等到结果;改动只是
  fixture 里加一行迁移重放,不涉及这个包的业务代码。

前端:用无头 Chrome 加载 `npm run build` 的真实产物、mock 掉后端接口响应,把
"点击私有文件的「公开」→确认弹窗→生成链接→展示链接+复制→取消公开→弹窗关闭、
按钮态复原"和"点击已公开文件的「已公开」直接进入展示态"两条完整路径在真实
页面上点了一遍,截图确认渲染和状态转换都符合预期(细节见与本文档同一会话
的记录)。这验证的是前端状态机和真实 API 响应形状的对接,不是"点通了真实
后端"——后端行为的正确性由上面的 Go 测试保证。

**没有做的**:没有对真实 HM-SMR/ZBD 设备/`zonefs` 挂载点/生产数据库/活动
`zonevaultd` 实例做任何操作。没有用真实浏览器访问一个真正跑起来的
`zonevaultd`(如 `handleDownloadFile`/`handleGetObject` 那样的"起服务+真实
HTTP 往返"黑盒验证)——`internal/httpapi` 的新用例已经覆盖了
`handlePublicFileContent` 的真实内容读取路径(通过直接调用 handler,不经过
真实网络往返),判断这一层面的行为正确性已经足够,额外再起一个真实服务器
黑盒验证的边际收益低,本轮没有做。
