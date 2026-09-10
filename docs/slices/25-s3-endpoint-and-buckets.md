# 切片 25：S3 端点与桶绑定

状态：验收通过，已合并 `main`（`c7f30ec`）。

分支：`feature/slice-25-s3-endpoint-and-buckets`。

## 0. 背景

本切片是"给 ZoneVault 加一层 S3 协议"这个大方向下的第一刀。整体分三刀:

- **切片 25(本切片)**:密钥管理 + 独立监听端点 + SigV4 验签 + 桶绑定 + 只读的
  `ListBuckets`/`ListObjectsV2`。不碰对象读写,先把最陌生的签名和 XML 契约探清楚。
- 切片 26(后续):`PutObject`/`GetObject`/`HeadObject`/`DeleteObject`,真正的对象读写。
- 切片 27(后续):分段上传,支撑大文件和 restic 一类备份软件。

三刀之后再考虑"ZoneVault 主动把数据推到外部 S3"这个反方向,不在这三刀范围内,届时
单独走可行性。按 AGENTS.md §4"每次只呈现和确认一个切片的设计",本文档只设计切片 25。

## 1. 可行性

### 1.1 解决的问题

现在 ZoneVault 只有一个入口——Web UI 的 `/api/v1/` JSON 接口,鉴权只有会话 Cookie。
任何机器客户端(`rclone`/`aws-cli` 一类同步工具、`restic`/`Veeam` 一类备份软件、
自研程序用 AWS SDK 直连)都完全无法访问 ZoneVault,只能靠人在浏览器里点。这个切片
解决"机器客户端能不能按标准协议读写 ZoneVault"这个有无问题的第一步:先让它们能认证、
能列出已有的桶和文件,为下一刀的真正读写搭好骨架。

### 1.2 项目边界

- 后端仍是 Go、元数据仍是 MySQL,新表走既有的 `internal/migrate/sql` 迁移机制,不引入
  新的元数据后端。
- Web UI 仍是唯一的**管理**入口(密钥的创建/撤销、桶的绑定/解绑只能在 Web UI 里做);
  S3 端点是新增的一个**数据**入口,不是管理入口,权限模型上从属于已有的用户账号体系
  (access key 挂在某个 `users.id` 下,能看到的桶和对象受该用户的 `owner_id` 限制)。
- 新增一个独立监听端口和一整套新协议边界,按 AGENTS.md §1"新增网络依赖、运行时依赖或
  改变核心技术选型前,必须获得用户明确同意"——这正是本轮对话在讨论的事情,以下方案
  经你在本轮确认;写入本文档留档。
- 不引入新的运行时依赖:SigV4 验签和 S3 XML 用标准库 `crypto/hmac`+`encoding/xml`
  手写,不引入 `aws-sdk-go`、`minio/minio-go`、`gofakes3` 等第三方库(见 §1.6)。

### 1.3 命名空间方案:桶绑定已有目录

S3 是"桶 + 扁平 key"模型,ZoneVault 现在的文件管理是"每用户一棵 `parent_id` 自引用
目录树"(`internal/files/files.go`)。两者对不上,有三种弥合方式:

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| A. 独立对象命名空间 | 新建 `buckets`/`objects` 表,只复用底层 `zone_contents` 存储和去重,和 `files` 树完全不打通 | S3 语义最完整(覆盖写、扁平 key、无冲突),但 S3 传的对象在 Web 文件管理里永远看不到,等于两份互相隔离的数据,和"给同一份数据加一层协议"的初衷不符 |
| B. 桶=用户根目录,key=全路径 | 不单独建绑定关系,桶名固定对应用户的顶层目录 | 实现最省事,但每个用户只能有一个桶,S3 惯用的"多个桶分类"用不了 |
| **C(选定). 建桶时绑定一个已有目录** | 新建 `buckets` 表记录 `bucket_name → root_file_id`;桶内 key 是该目录下的相对路径,对象就是目录下的 `files` 节点 | 用户已确认选择:S3 传入的文件在 Web 文件管理里直接可见,Web 传的文件 S3 也能列出,同一份数据、同一套去重和 GC,不新增数据孤岛。代价是要处理"S3 key 语法比目录树宽松"的一批边界情况(见下) |

**选定方案 C**,理由:你已经明确要求"创建 buckets 时选择一个目录,buckets 内文件和
选择的目录打通"。这个方案还带来一个额外好处——对象就是普通 `files` 节点,现有的 GC
引用计数(`files.Service.ContentIDsInUse()`)天然就覆盖了它们,不需要为 S3 单独维护
一套引用计数,降低了后两刀的实现风险。

方案 C 需要在实现里明确处理的树↔S3 key 落差(留给切片 25 的接口/数据章节具体设计,
这里先列清楚有哪些,确保可行性判断是站在完整认识上做的):

1. S3 key 是任意字节串(含空字节以外的一切),目录树的段是有长度限制、不允许空段的
   名字。`a//b`、以 `/` 开头、单段超 255 字符的 key 无法映射,只能在入口处按明确规则
   拒收,返回 S3 标准的 `400 InvalidArgument`。
2. S3 允许 `a` 和 `a/b` 同时是对象("目录"只是前缀约定,不是真实存在的实体),目录树
   不允许同名的文件和文件夹并存。`PUT a/b` 时若 `a` 已经是文件节点,只能报错,不能
   同时成立。
3. 目录树现在同名冲突是硬错误(409),S3 的 `PUT` 是覆盖语义。需要给 `files.Service`
   新增一条"原地覆盖"的写入路径,只给 S3 用,不改 Web UI 现有的上传/建文件夹行为。
4. 一个目录只能绑一个桶,且桶根不能位于另一个已绑桶的子树内(否则一个文件同时属于
   两个桶),这两条约束在建桶时校验。
5. 绑定为桶根的目录,Web UI 里不能删除/移动出去,否则桶会悬空。

这些约束具体的错误码、SQL 约束、`files.Service` 改动点,留到本切片的§4接口/§5数据
章节展开,当前只需要确认"绑定已有目录"这个方向本身。

### 1.4 鉴权与密钥存储

SigV4 验签的每一次请求都要用 secret 明文重新算一遍 HMAC,不能像用户密码那样单向
哈希后存库——算法上没有办法在只有哈希值的情况下验签。可选:

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| **A(选定). 明文存库** | 新表 `s3_credentials` 直接存 `secret_access_key` 明文 | 实现最简单,和 MinIO 等主流 S3 网关的默认做法一致;代价是数据库一旦被读到就等于拿到了全部 S3 凭据,比 `users.password_hash` 的单向哈希弱一档 |
| B. config 主密钥加密存库 | secret 用 `config.json` 里的主密钥 AES-GCM 加密后入库 | 多一层保护(拿到库不等于拿到明文,还要拿到运行主机的 config.json),标准库 `crypto/aes` 即可实现;代价是多了密钥轮换/丢失主密钥全部密钥作废这类运维复杂度 |

**选定方案 A(明文存库)**,这是你在本轮对话里的明确选择,采纳时我也提示过方案 B
更安全——这里如实记录取舍,不再重复劝说。落地时需要在 `docs/DEPLOYMENT.md` 补一条
安全边界声明:S3 凭据表明文存储,数据库访问权限即等同于 S3 完整读写权限,操作者需要
按此收紧数据库自身的访问控制(这本来就是 AGENTS.md §6 里数据库默认只读的既有边界,
这里只是把"数据库泄露的后果新增了一项"写清楚)。

### 1.5 端点形态

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| **A(选定). 独立监听端口** | `config.json` 新增 `s3.listen_addr`(如 `:29000`),`serve()` 里另起一个 `http.Server`,和 Web UI 的 `:28282` 完全隔离的路由树 | 兼容性最好——S3 客户端默认把 endpoint 当作服务根路径,`bucket`/`key` 直接拼在根路径下;独立端口不需要客户端做任何非标准配置。代价是新增一个网络监听面,需要按 AGENTS.md §1 走你的明确同意——本轮对话已确认 |
| B. 复用现有端口 + 路径前缀 | 如 `/s3/{bucket}/{key}`,不新开端口 | 不新增监听面,但多数 S3 SDK 不支持带前缀的 endpoint(`rclone` 可以强制拼,不少 SDK/`aws-cli` 走的是"endpoint 就是根"的假设),会在"哪些客户端能连上"这件事上打折扣,和目标客户端(rclone/aws-cli/备份软件/SDK)的兼容性诉求冲突 |

**选定方案 A**,这也是你的明确选择。另外一个既有事实需要在这里如实说明:根 mux 现在
只有 `/api/v1/` 和 `/` 两个前缀,`internal/webui.spaFallback` 会把任何未匹配路径
(含 `PUT`/`POST`)吞成 `200` + 页面 HTML——如果 S3 端点不走独立监听器而是接进这棵
mux,客户端在路径冲突或没注册到的场景下会收到 HTML 而不是协议错误,这是方案 B 的
再一个减分项,不是方案 A 的加分项(方案 A 天然没有这个问题,因为是完全独立的
`http.Server`)。

配置层面:`config.json` 不配 `s3` 小节即完全不开 S3 端点,现有部署的暴露面不变。

### 1.6 SigV4/XML 实现方式

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| **A(推荐,采纳). 标准库手写** | `crypto/hmac`+`crypto/sha256` 算 SigV4,`encoding/xml` 拼 S3 响应体 | 零新增依赖,符合仓库现状(`go.mod` 只有 3 个直接依赖);签名算法本身是公开规范,标准库够用;完全掌控"桶绑目录"这类偏离标准 S3 网关假设的定制点 |
| B. 引入第三方网关库(如 `gofakes3`) | 现成的 S3 协议实现,只需要实现一个存储后端接口 | 省去手写签名/XML 的工作量,但这类库假设的是"标准平铺 key"存储后端接口,和方案 C 的"桶绑目录、对象即文件树节点"模型不兼容,接入改造量不一定比手写小,而且要引入新的运行时依赖(违反本切片"不新增依赖"的判断) |

**采纳方案 A**。SigV4 需要正确处理三种 payload 形态:`UNSIGNED-PAYLOAD`
(`rclone` 常用)、内容哈希直签、`STREAMING-AWS4-HMAC-SHA256-PAYLOAD` 分块传输
(`aws-cli`/多数 SDK 在非 HTTPS 下的默认形态,需要解 `aws-chunked` 编码并逐块验签)。
第三种最容易被漏掉,会在验收标准里单独列一条。

### 1.7 结论

做,按方案 C(桶绑目录)+ 方案 A(明文存库)+ 方案 A(独立端口)+ 标准库手写
SigV4/XML 推进,细化到接口和数据设计前先等你确认本节。

确认后的下一步是 `/design` 原型(密钥管理页 + 桶管理页两个新的 Web UI 页面),
覆盖正常态/空态/错误态,原型阶段不涉及任何代码改动。

## 2. 原型

已确认。产出见 `designs/zonevault/pages/front/s3-credentials.html`(访问密钥)和
`designs/zonevault/pages/front/s3-buckets.html`(存储桶),侧栏新增"S3"分组导航,
两个页面都是 requireAuthenticated 级别的普通用户自助页面,不是管理员后台功能。
两页结构与 `trash.html` 同源——扁平列表、无目录导航,覆盖正常态/空态/加载态/
错误态,截图核对过和既有页面视觉一致。

关键交互结论:

- **密钥列表永不出现 secret**,哪怕后端选择明文存库(§1.4)。Secret 只在创建成功
  的那一刻通过一次性弹窗展示,复用后台"重置密码"结果弹窗同一套视觉语言,关闭后
  无法再查看,前端也不缓存。
- 密钥支持一个可选的"备注"字段,用于在只看得到 Access Key ID 的列表里区分多个
  密钥的用途。
- 建桶表单的"绑定目录"复用"移动文件"弹窗同款的目录 `<select>` 选择器;桶名格式、
  桶名冲突、目录已绑定、目录嵌套包含关系四类校验都是表单内就近报错,不是全局
  错误提示。
- 解绑桶不要求目录为空,确认框如实说明"目录和文件不会被删除,只是不再能通过
  S3 访问",非空目录额外提示文件数——这是 Web 管理接口的语义;§4.2 会说明原生
  S3 协议的 `DeleteBucket` 操作本身仍遵守 S3 规范要求桶必须为空,两者不矛盾
  （分属两条不同入口）。

原型确认时发现一个原型阶段没有暴露、但设计上必须堵上的缺口：绑定为桶根的目录
在"全部文件"里被删除或移动，桶就会指向一个不存在/位置已变的节点。这不是一个
需要新走一轮原型确认的交互变化（对用户来说只是"这个目录现在删不掉/挪不动"的
一处禁止操作，沿用既有的禁止态提示模式，不新增界面），下放到 §3/§5 一并处理。

## 3. 字段与状态

### 3.1 前端路由与组件

沿用 `README.md` 里"页面 vs 组件的判断标准"和"侧栏各页面独立复制一份外壳"的
既定先例（`TrashPage.tsx` 是最近的例子）：新增 `S3CredentialsPage.tsx` 和
`S3BucketsPage.tsx`，挂真实路由。路由命名跟随现有 `/trash` 的扁平风格（不是
`/s3/credentials` 这种嵌套段），和原型文件名的映射规则保持一致：

- `/s3-credentials` → `S3CredentialsPage.tsx`
- `/s3-buckets` → `S3BucketsPage.tsx`

侧栏在 `HomeShell.tsx` 里加一个"S3"分组标签 + 两个 `side-nav-item`，和原型
`pages/front/index.html` 的结构对应。

### 3.2 访问密钥：字段与状态

列表项字段：`id`、`accessKeyId`（显示用，非敏感）、`note`（可为空）、
`createdAt`、`lastUsedAt`（可为空，从未使用时为 `null`）。**不含 secret 字段**——
列表接口的响应形状里没有这一列，不是"有值但前端不渲染"，是后端从不返回。

创建请求字段：`note`（可选，≤64 字符）。创建响应额外带 `secretAccessKey`，
仅这一次出现在任何接口响应里。

页面状态机：`loading` / `rows` / `empty` / `error` 四态（对应原型的四个场景），
弹窗状态：新建表单 → 创建成功一次性展示 → 关闭；撤销走独立的二次确认弹窗。

### 3.3 存储桶：字段与状态

列表项字段：`id`、`name`、`rootPath`（绑定目录的当前虚拟路径，实时计算，不是
创建时的快照——目录被重命名/移动后桶列表应显示最新路径）、`createdAt`。

创建请求字段：`name`、`rootFileId`（从目录选择器选出的 `files.id`）。

页面状态机同密钥页四态；建桶表单校验错误就近展示在对应字段下（不是弹窗级
的全局错误）；解绑走二次确认弹窗，非空目录多展示一行文件数提示。

### 3.4 缺口处理：桶根目录的删除/移动保护

`internal/files.Service` 的 `Delete`/`BatchDelete`/`Move`/`BatchMoveFiles`
四个改变节点存在性或位置的方法，操作对象若是某个桶的 `root_file_id`，一律
拒绝，返回新错误码 `FOLDER_BOUND_AS_BUCKET`（400）。批量操作里只要有一个
目标命中就整批失败，不做"跳过这一个、其它照常"的部分成功——和现有批量移动
"全部合法才生效"的既定语义一致（§7.8）。

Web UI 侧：桶根目录在"全部文件"列表里，删除/移动按钮改为禁用态并带 `title`
提示"这是存储桶 <桶名> 绑定的目录，请先解绑后再删除/移动"，和 HomeShell 现有的
"批量下载功能开发中"禁用+提示模式一致，不是等用户点击后才报错。这个改动落在
`internal/files/files.go`（新增查询钩子）+ `web-ui/src/pages/front/AllFilesPage.tsx`
（读取桶根 id 集合、禁用对应行的操作按钮），不需要新的原型页面或交互确认——
对用户来说只是把一个原本会 500/出现数据不一致的操作，变成一个提前禁用的按钮。

## 4. 接口

### 4.1 Web 管理接口（JSON，走既有 `/api/v1/`，requireAuthenticated）

| 方法 + 路径 | 说明 |
| :--- | :--- |
| `GET /api/v1/s3/credentials` | 列出当前用户的密钥。`200 {items:[{id,accessKeyId,note,createdAt,lastUsedAt}]}`，不含 secret |
| `POST /api/v1/s3/credentials` | 创建 `{note?}` → `201 {id,accessKeyId,secretAccessKey,note,createdAt}`；secret 只在这次响应里出现 |
| `DELETE /api/v1/s3/credentials/{id}` | 撤销 → `204`。`404 NOT_FOUND` 若不存在或不属于当前用户 |
| `GET /api/v1/s3/buckets` | 列出当前用户绑定的桶。`200 {items:[{id,name,rootPath,createdAt}]}` |
| `POST /api/v1/s3/buckets` | 创建 `{name,rootFileId}` → `201 {id,name,rootPath,createdAt}`。错误：`400 INVALID_BUCKET_NAME`（格式不对，规则见 §1.3）、`404 FOLDER_NOT_FOUND`（`rootFileId` 不存在/不属于当前用户/不是文件夹）、`409 BUCKET_NAME_TAKEN`、`409 FOLDER_ALREADY_BOUND`、`409 FOLDER_NESTED_CONFLICT` |
| `DELETE /api/v1/s3/buckets/{id}` | 解绑（只删 `buckets` 行，不动目录/文件，**不要求目录为空**）→ `204`。`404 NOT_FOUND` 若不存在或不属于当前用户 |

### 4.2 S3 协议端点（独立监听器 `s3.listen_addr`，SigV4 鉴权，S3 XML）

鉴权链路：解析 `Authorization` 头里的 `access key id` → 查 `s3_credentials` 表拿
`user_id` + `secret_access_key` 明文 → 按 SigV4 规范重算签名比对 → 得到发起请求
的 `user_id`；三种 payload 形态（`UNSIGNED-PAYLOAD`/直签/`aws-chunked` 分块）都要
处理，见 §1.6。签名失败统一返回 S3 标准的 `403 SignatureDoesNotMatch`。

| 方法 + 路径 | 说明 |
| :--- | :--- |
| `GET /` | `ListBuckets`——仅列当前签名用户自己的桶。`200` `<ListAllMyBucketsResult>` |
| `PUT /{bucket}` | `CreateBucket`——在当前用户根目录下新建一个同名文件夹并绑定（对应 §2.2 "`aws s3 mb` 在用户根目录下新建同名目录并绑定"这条路）。冲突时返回 S3 标准错误码 `BucketAlreadyExists`/`InvalidBucketName` |
| `HEAD /{bucket}` | `HeadBucket`——存在性探测，仅限当前用户自己的桶，否则 `404` |
| `DELETE /{bucket}` | `DeleteBucket`——**遵守 S3 规范，桶必须为空才能删除**（对应目录下没有文件节点），非空返回标准错误码 `BucketNotEmpty`。这个"必须为空"的约束只存在于原生 S3 协议入口，和 §4.1 的 Web `DELETE /api/v1/s3/buckets/{id}`（解绑不要求空）是两条独立入口，互不影响 |
| `GET /{bucket}` | `ListObjectsV2`（`?list-type=2`）——`prefix`/`delimiter`/`max-keys`/`continuation-token`/`start-after`，按 UTF-8 字节序排序，目录节点产生 `CommonPrefixes`。`200` `<ListBucketResult>` |
| `GET /{bucket}?location` | `GetBucketLocation` → 固定返回空 region（本地部署，没有区域概念） |
| 其它顺手会被客户端探测的接口 | `GetBucketVersioning`/`GetBucketAcl` 等返回 S3 规范里"未启用"的合法响应或标准 `NotImplemented` 错误，不静默返回 `200` 空文档 |

对象读写（`PutObject`/`GetObject`/`HeadObject`/`DeleteObject`）不在本切片范围内，
留给切片 26；`ListObjectsV2` 此时只读 `files` 树的元数据，不涉及 zone 内容层。

## 5. 数据

### 5.1 新表：`s3_credentials`

| 列 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BIGINT UNSIGNED AUTO_INCREMENT` | PK |
| `user_id` | `BIGINT UNSIGNED NOT NULL` | → `users.id`，无 FK，按项目既定风格 |
| `access_key_id` | `VARCHAR(32) NOT NULL` | 全局唯一，SigV4 鉴权靠这个反查 `user_id`+secret |
| `secret_access_key` | `VARCHAR(64) NOT NULL` | **明文存储**（§1.4 已确认决策） |
| `note` | `VARCHAR(64) NULL` | 可选备注 |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |
| `last_used_at` | `DATETIME(3) NULL` | 每次 SigV4 验签成功后异步更新，不阻塞请求主流程 |

索引：PK `(id)`，唯一 `uq_s3_credentials_access_key_id (access_key_id)`，
`idx_s3_credentials_user_id (user_id)`。

### 5.2 新表：`buckets`

| 列 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BIGINT UNSIGNED AUTO_INCREMENT` | PK |
| `owner_id` | `BIGINT UNSIGNED NOT NULL` | → `users.id`，无 FK |
| `name` | `VARCHAR(63) NOT NULL` | 全局唯一（路径风格寻址没有用户前缀），规则见 §1.3 |
| `root_file_id` | `BIGINT UNSIGNED NOT NULL` | → `files.id`，且该节点 `type='folder'`；无 FK |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |

索引：PK `(id)`，唯一 `uq_buckets_name (name)`，唯一 `uq_buckets_root_file_id
(root_file_id)`（DB 层面保证"一个目录只能绑一个桶"）。**嵌套包含关系**（桶根
不能在另一个桶子树内/包含另一个桶）无法用普通索引表达，在应用层校验——
`buckets.Service` 建桶时遍历 `files.Service` 暴露的父链/子树查询，具体函数
签名在实现阶段确定。

### 5.3 `internal/files.Service` 改动

新增一个只读钩子，供 `Delete`/`BatchDelete`/`Move`/`BatchMoveFiles` 内部调用，
判断某个 `file_id` 是否是任意桶的 `root_file_id`；命中则返回
`FOLDER_BOUND_AS_BUCKET`，不执行改动。具体是"注入一个 `IsBucketRoot(id) bool`
函数依赖"还是"直接查 `buckets` 表"，在实现阶段按现有依赖注入风格（参照
`zonewrite.Service` 持有 `Files`/`Devices` 的模式）确定，不改变本节的行为约束。

## 6. 验收标准

- Web 管理接口：`GET/POST /api/v1/s3/credentials`、`DELETE
  /api/v1/s3/credentials/{id}`、`GET/POST /api/v1/s3/buckets`、`DELETE
  /api/v1/s3/buckets/{id}` 行为、错误码与 §4.1 一致；密钥列表接口响应体不含
  `secretAccessKey` 字段。
- S3 协议端点：`aws --endpoint-url http://<host>:<s3端口> s3 mb/ls/rb` 和
  `aws s3 ls s3://<bucket>` 全套命令跑通；`rclone lsd`/`rclone ls` 同样跑通；
  三种 SigV4 payload 形态（`UNSIGNED-PAYLOAD`/直签/`aws-chunked`）都能验签通过，
  错误签名返回 `403 SignatureDoesNotMatch`。
- `ListObjectsV2` 的 `prefix`/`delimiter`/`max-keys`/`continuation-token` 行为
  符合 S3 语义，用真实 `aws-cli`/`rclone` 验证，不只是单元测试。
- `config.json` 不配置 `s3` 小节时，S3 协议端口完全不监听，现有 `:28282`
  行为不受影响。
- 桶根目录在 Web UI"全部文件"里删除/移动按钮呈禁用态并带提示；直接调用
  `DELETE /api/v1/files/{id}` 等底层接口对桶根目录返回 `400
  FOLDER_BOUND_AS_BUCKET`。
- 建桶表单四类校验（桶名格式/桶名冲突/目录已绑定/目录嵌套）在真实前端里
  都能触发对应的就近错误提示，与原型截图一致。
- 解绑桶不要求目录为空，解绑后目录和文件在"全部文件"里原样可见；原生 S3
  协议的 `DeleteBucket` 对非空桶返回 `BucketNotEmpty`，两条入口行为分别验证。
- `internal/s3api`、`internal/files`、`internal/httpapi` 相关包测试 + 全量
  `go test ./...` 通过；`go build -buildvcs=false -o build/zonevaultd
  ./cmd/zonevaultd` 通过；`npm --prefix web-ui run build` 通过。
- 黑盒验收视角：普通登录用户能自助创建密钥、绑定一个已有目录成桶，然后用
  `aws-cli`/`rclone` 连上去看到和 Web UI 里一致的文件列表。
