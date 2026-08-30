# 切片 09：上传缓存（真实存储引擎接入·一期）

状态：实现完成，待用户黑盒验收
分支：`feature/slice-09-upload-cache`

## 1. 可行性

**解决的问题。** 切片 06（设备发现）和 07（设备格式化）把存储后端的地基打完，切片 08 把「我的
文件」页面的交互做成了真的，但字节全是假的：上传即丢弃、下载给一段固定文字、重启清空整棵树
（[08-file-browser.md §1](08-file-browser.md)）。真正把字节写进真实 zonefs `seq/N` zone 文件
还需要一整套引擎——zone 分配、跨 zone 拼接、崩溃恢复——本轮讨论证实这个量级即使做「务实
MVP」也不是一个垂直切片能吃下的，必须再拆一层。

本切片是这一层的第一半：只做「上传的字节先落进一个有准入控制的本地缓存目录，并且端到端校验
过内容完整性」，不碰真实 zonefs 读写。真正把缓存文件写进 zone、生成用户能看到的持久文件记录，
留给下一个切片（暂称「zone 写入」切片）。

**项目边界。** 仍在 AGENTS.md §1 边界内，不引入新技术栈；缓存目录是 ZoneVault 自己管理的本地
工作目录，不是真实 HM-SMR 设备，不受 AGENTS.md §6 真实设备只读限制约束。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 本轮做到哪一步 | **只做上传阶段一**：字节流式落进本地缓存目录、准入控制、端到端完整性校验。zone 分配/真实写盘/下载从 zone 读整体留给下一个切片 | 本轮直接把 zone 写入也做了：需要设备选型、zone 分配器、`ZoneController` 全局锁、崩溃恢复等一整套，工程量和上传缓存这层完全独立，先把「怎么可靠地收字节」这一层做对、做稳，比两层一起做风险更可控 |
| 2 | 并发上传的写入方式 | 每个上传请求写自己独立的临时文件，天然互不冲突，**不需要全局互斥锁** | 全局锁串行化所有上传：这轮还没有 zone 这种「唯一写指针」资源，缓存目录是普通文件系统，多个请求各写各的临时文件没有竞态，加锁纯属过度设计。全局锁的必要性留到下一个切片写 zone 时才成立 |
| 3 | 准入控制 | 上传前按请求 `Content-Length` 与「缓存目录已用+在途预占字节数」比对，超过配置的总容量直接拒绝，报「系统繁忙，请稍后再试」（新错误码，和文件名重复等已有错误分开） | 不做准入控制，来多少收多少：缓存目录会被写爆，且没有配置项能约束它，运维没有办法控制这块本地磁盘的占用上限 |
| 4 | 内容完整性 | **前端和服务端各自算一次 sha256，服务端为准**：前端读完整个文件算出哈希随上传一起送（多段表单里排在文件 part 之前，流式解析器不能回看）；服务端边接收边用 `io.MultiWriter` 同步计算；两者不一致直接拒绝上传（新错误码），不写入任何持久记录 | 只信服务端自己算的哈希，不做客户端比对：省一次前端计算，但少了一层端到端校验——浏览器读文件、网络传输任何一环出错都发现不了，最终生成一条内容和文件名对不上却没人知道的记录 |
| 5 | 免传快速路径 | 前端已经在本地算出 sha256，可以先不传字节，只发 `{sha256, size, parentId, name}` 试探：服务端按 **`(user_id, sha256)`** 查是否命中这个用户自己之前已经落地的内容，命中就直接建记录、全程不传一个字节；不命中报 `CACHE_MISS`，前端退回完整上传流程 | **按 sha256 全局查（不分用户）**：能省下跨用户重复内容的传输，但只要知道/猜到某份内容的 sha256，不需要真正拥有那份字节就能让服务端认为「我也有」，从而在自己的文件树里凭空拥有并下载到别人上传过的内容——这是内容寻址去重系统的经典漏洞（缺「持有证明」）。按用户维度隔离查询彻底堵掉这个口子，代价只是放弃跨用户的网络节省 |
| 6 | 缓存文件物理命名 | `<cacheDir>/<sha256>_<user_id>`：同一用户重复上传相同内容，物理上只留一份；不同用户上传相同内容，各自独立留一份 | 全局按 `<sha256>` 命名（不含 user_id）：能让不同用户的相同内容共享一份物理文件，但这会让决策 5 的隔离形同虚设——只要文件名可预测，绕过查询接口直接摸文件路径就能碰到别人的内容。按用户拆开文件名，是让「快速路径查询」「物理文件」「最终落盘去重」三处口径完全一致地按 `(user_id, sha256)` 隔离，不留任何单点可以越权 |
| 7 | 跨用户重复内容的磁盘代价 | 接受：相同内容不同用户各留一份物理文件，但这只发生在**缓存目录这一层，且受配置的总容量硬顶约束，是临时的**——一旦下一个切片的 zone 写入把缓存文件消费掉，缓存里的这份重复就被释放；zone 那一层要不要做真正跨用户去重，是下一个切片自己的决策，不受这轮影响 | 现在就为跨用户去重单独设计方案：去重本身在 08 就已经明确排除过一次（[08-file-browser.md §1 决策 1](08-file-browser.md)），这轮的重复只是缓存层的、有界的、临时的副作用，不值得为它专门解决 |
| 8 | 上传任务记录 | 新建 MySQL 表 `upload_tasks`（`user_id`/`sha256`/`path` 目标虚拟路径/`size_bytes`/`created_at`），**扛过重启**，作为下一个切片消费的任务队列 | 继续放内存：上传的字节这次是真实落在磁盘上的缓存文件，重启内存态清零但磁盘上的缓存文件还在——如果任务记录也放内存，重启后这些缓存文件就变成没有任何记录指向的死数据，没人知道该不该处理、往哪处理 |
| 9 | 「我的文件」浏览树 | 继续维持切片 08 的内存树（per-user、重启即清空），`Node` 内部新增一个不进 JSON 响应的 `sha256` 字段，下载接口用它去缓存目录取真字节 | 浏览树也一起搬 MySQL：浏览用的名称/文件夹结构和决策 8 的「待处理任务」是两个不同生命周期的东西——任务要扛过重启等下一个切片处理，浏览树本来就该在真正写完 zone、有了持久文件记录之后再落库，这轮先搬一半没有意义 |
| 10 | 删除语义 | 删除只操作内存树节点，不联动 `upload_tasks` 行或缓存文件——两者之间本来就没有任何 ID 关联 | 删除时反查并联动清理缓存文件和任务行：需要在两套完全解耦的系统之间建立关联字段，而这个关联本该是下一个切片「zone 写入」打通两边时才自然出现的东西，这轮提前引入只是徒增复杂度 |
| 11 | 启动时的一致性 | 按 `upload_tasks` 表和缓存目录做一次对账：表里有行但物理文件已经不存在的删行，物理文件存在但表里没有对应行的删文件；准入计数器按表内 `size_bytes` 之和重建，不是每次从 0 起算 | 简单粗暴地启动清空缓存目录：如果这样做，决策 8「扛过重启」就没有意义了——那还不如继续放内存 |

**新增配置**（`config.json`，沿用现有嵌套 snake_case 风格）：

```json
"upload_cache": { "dir": "/var/lib/zonevault/cache", "max_bytes": 10737418240 }
```

`dir` 是运维填的路径，不存在则启动时创建；`max_bytes` 是纯逻辑记账上限，不会去 `statfs` 真实
剩余磁盘空间——运维要自己保证这个数字不超过 `dir` 所在文件系统的实际容量，写进
`docs/DEPLOYMENT.md`。

**参考项目**（只读参考，不照搬）：`smr-manager`（Java 版）的内容寻址去重给了「按内容命名缓存
文件」的思路，但它的去重是同一个受信任系统内部的私有存储，没有跨用户的持有证明问题；ZoneVault
是多用户系统，决策 5/6/7 是针对这个差异专门加的隔离，不是简单照搬。

**本切片不做**（明确排除，留给「zone 写入」切片或更后面）：

- 真实 zonefs 读写、zone 分配、`ZoneController`、崩溃恢复、多设备/单一生效存储设备选型。
- zone 层面的内容去重、压缩、GC。
- 用户配额/限流（缓存容量是全局共享的，先到先得）。
- 断点续传/分片上传。
- 回收站/软删除（08 已排除，继续维持）。
- 删除联动清理缓存/任务记录（决策 10，留给下一个切片打通两边时一起做）。

**结论：做。** 本轮走到 AGENTS.md §4 的第 1 步（可行性），确认后进入原型设计——这一步主要影响
上传交互新增的几种状态（校验中、系统繁忙、校验失败、免传秒传成功），不改变切片 08 已确认的
整体页面结构。

## 2. 原型

新增原型页面 `designs/zonevault/pages/upload-cache.html`。这是 `file-browser.html`（切片 08）
同一条路由（`/`）的下一个状态——`file-browser.html` 验收通过后已冻结不再编辑，页面整体外壳
（侧栏/顶栏/面包屑/列表/网格/新建/移动/删除弹窗）原样保留，只有上传悬浮面板（`.upload-panel`）
新增/调整了以下场景，其余场景维持切片 08 的原样以便对照浏览：

- **上传中**（改）：原来只有"上传中…"和"已完成"两行，现在补上第三行"校验中…"（前端算 sha256
  阶段），用不确定进度条（蓝色扫光动画）和确定进度条的"上传中…"区分开，让用户看得出这是两个
  不同阶段，不是卡住了。
- **上传·秒传完成**（新增）：命中免传快速路径的文件直接显示绿色"秒传完成"，副标题"内容与你
  之前传过的一致"，让用户明白为什么这一项瞬间就结束了，而不是怀疑没有真的上传。
- **上传·系统繁忙**（新增）：缓存目录容量不够时的失败态，红色"系统繁忙，请稍后重试" + 副标题
  "缓存空间暂时不够" + 重试按钮。
- **上传·校验失败**（新增）：客户端和服务端算出的 sha256 不一致时的失败态，红色"内容校验失败"
  + 副标题"传输可能被中断，请重新上传" + 重试按钮。
- **上传失败**（保留）：切片 08 已有的通用失败态（如超大文件），文案不变，代表决策 5（这一切片
  没有单文件大小上限，超大文件会撞上缓存容量而不是这个通用错误——保留这个场景只是为了和"系统
  繁忙""校验失败"两个新场景对照，不代表这一切片会触发它）。

四个新增/调整场景均已用无头 Chrome 截图核对渲染结果（`?scenario=uploading` /
`upload-instant` / `upload-busy` / `upload-checksum-error`），四种状态视觉上互相可区分、和
已有的"已完成""上传失败"也不冲突。拖拽/选择文件的实时模拟（`simulateUpload`）也同步更新：
先进入"校验中"约 0.65 秒，之后约三分之一概率演示"秒传完成"，其余走原来的确定进度条流程。

**结论：用户回复"可以"确认。** 进入"字段与状态"设计。

## 3. 字段与状态

### 3.1 配置新增

`internal/config/config.go` 的 `Config` 新增一段，`Load` 校验 `dir` 非空、`max_bytes` 大于 0：

```go
type Config struct {
    MySQL       MySQLConfig       `json:"mysql"`
    ListenAddr  string            `json:"listen_addr"`
    UploadCache UploadCacheConfig `json:"upload_cache"`
}

type UploadCacheConfig struct {
    Dir      string `json:"dir"`
    MaxBytes uint64 `json:"max_bytes"`
}
```

`dir` 不存在时由 `zonevaultd` 启动时创建（`os.MkdirAll`），不是运维的前置手工步骤。

### 3.2 新包 `internal/uploadcache`：准入计数器 + 缓存文件存取

零值可用、字段注入，风格对齐 `internal/files.Service`：

```go
type Service struct {
    Dir      string
    MaxBytes uint64

    mu        sync.Mutex
    usedBytes uint64 // 当前缓存目录里所有物理文件大小之和的近似值
}
```

- `Path(sha256 string, userID uint64) string` → `filepath.Join(Dir, fmt.Sprintf("%s_%d", sha256, userID))`（决策 6）。
- `Reserve(size uint64) (release func(), ok bool)`：加锁比较 `usedBytes+size` 与 `MaxBytes`，超出返回 `ok=false`（决策 3）；否则 `usedBytes += size` 并返回一个幂等的 `release` 闭包，调用方无论成功/失败/中止都必须调用一次（校验失败、内容重复丢弃临时文件等场景按实际落盘大小精确释放，不是简单地"全释放"）。
- `Reconcile(rows []TaskSize) (initialUsedBytes uint64)`：启动时按 5.3 节的对账结果重建 `usedBytes`，不是从 0 开始（决策 11）。

### 3.3 `upload_tasks` 字段（对应决策 8）

| 字段 | 含义 |
| :--- | :--- |
| `id` | 自增主键，纯内部用，不对外暴露 |
| `user_id` | 上传者，等同 `requireAuthenticated` 返回的 `userID` |
| `sha256` | 服务端计算并校验通过后的值（十六进制小写）|
| `path` | 目标虚拟路径，如 `/文档/收据/9月.pdf`——由发起上传时的 `parentId` 沿内存树向上走到根拼出文件夹名，再拼上最终文件名 |
| `size_bytes` | 实际字节数 |
| `created_at` | 落地时间（UTC）|

这张表这一轮**只写不读**：本切片没有任何路径会查询或消费它，纯粹是为下一个切片准备好的队列（决策 8 已确认扛过重启）。

### 3.4 `files.Service` 内部关联：不改变 `Node` 的导出字段

`Node` 结构体（切片 08 已确认的字段）不变，避免任何内部簿记字段被后续误当成 API 契约的一部分。
`Service` 内部另开一个私有映射：

```go
type Service struct {
    ...原有字段...
    cacheKey map[uint64]cacheRef // node ID -> 缓存文件定位信息，仅内部使用
}

type cacheRef struct {
    SHA256 string
    UserID uint64
}
```

`CreateFile` 签名追加一个参数：`CreateFile(ctx, ownerID, parentID, name, sizeBytes, cacheSHA256)`，写入 `cacheKey`。新增方法
`func (s *Service) CacheRef(ctx, ownerID, id uint64) (sha256 string, userID uint64, ferr *Error)` 仅供下载 handler 使用，
文件夹节点或找不到时返回 `CodeNotFound`（同 `Get` 的现有判断逻辑）。

### 3.5 两条上传路径的字段流转

- **完整上传**（`POST /api/v1/files/upload`）：`Content-Length` 做准入 → 边收边写临时文件、`io.MultiWriter`
  同步算服务端 sha256 → 与客户端声明的 `sha256` 表单字段比对，不一致释放准入、删临时文件、返回
  `CHECKSUM_MISMATCH` → 一致则 `uploadcache.Path` 不存在就 rename、已存在（同用户内容重复）就丢弃临时
  文件 → 插入 `upload_tasks` → `Files.CreateFile(..., cacheSHA256)`。
- **免传提交**（`POST /api/v1/files/upload/commit`）：不经过 `Reserve`（没有新字节要落盘）→ 按
  `uploadcache.Path(sha256, userID)` 直接 `os.Stat` 复查物理文件是否存在 → 不存在返回 `CACHE_MISS`（决策 5，
  前端据此回退完整上传）→ 存在则跳过写文件，直接插入 `upload_tasks`、`Files.CreateFile(..., cacheSHA256)`。

### 3.6 上传悬浮面板状态机（对应原型 §2 的场景）

| 前端状态 | 触发时机 | 对应后端 |
| :--- | :--- | :--- |
| 校验中… | 前端 `crypto.subtle.digest` 计算阶段，尚未发出任何请求 | 无 |
| （先试）→ 秒传完成 | `upload/commit` 返回 `201` | 命中 3.5 节免传路径 |
| （先试失败）→ 上传中… | `upload/commit` 返回 `404 CACHE_MISS` | 回退到完整上传，走确定进度条 |
| 已完成 | `upload`（完整路径）返回 `201` | — |
| 系统繁忙，请稍后重试 | `upload` 返回 `503 CACHE_BUSY` | 决策 3 |
| 内容校验失败 | `upload` 返回 `422 CHECKSUM_MISMATCH` | 决策 4 |
| 上传失败（沿用切片 08） | 其它网络/服务端错误 | — |

## 4. 接口

延续 `requireAuthenticated`，鉴权方式不变。

### 4.1 `POST /api/v1/files/upload/commit`（新增）

```json
{ "sha256": "5e884898da28047151d0e56f8dc6292773603d0d6aabbdd62a11ef721d1542d", "size": 245760, "parentId": 12, "name": "员工手册.pdf" }
```

命中免传快速路径时使用（3.5 节），成功 `201`，返回新建节点（同 3.3 节切片 08 已确认的字段形状）。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `sha256` 不是 64 位十六进制、`size` 不是正整数，或 `name` 为空/超长 |
| 401 | `NOT_AUTHENTICATED` | 未登录或会话失效 |
| 404 | `PARENT_NOT_FOUND` | `parentId` 不存在或不属于当前用户 |
| 404 | `CACHE_MISS` | 这个用户在缓存里没有这份内容（未上传过，或物理文件已不存在）——前端收到后静默回退到完整上传，不向用户展示这个错误码 |
| 409 | `DUPLICATE_NAME` | 目标目录下已存在同名文件或文件夹 |

### 4.2 `POST /api/v1/files/upload`（修改）

`multipart/form-data` 新增字段 `sha256`，**必须排在 `file` 之前**（3.5 节，流式解析器不能回看）；
`parentId`、`file` 字段不变。成功 `201`，返回新建节点。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | 请求不是合法 `multipart/form-data`，缺少 `file`/`sha256` 字段，或 `sha256` 格式不对 |
| 401 | `NOT_AUTHENTICATED` | 未登录或会话失效 |
| 404 | `PARENT_NOT_FOUND` | `parentId` 不存在或不属于当前用户 |
| 409 | `DUPLICATE_NAME` | 目标目录下已存在同名文件或文件夹 |
| 422 | `CHECKSUM_MISMATCH` | 服务端计算的 sha256 与客户端声明值不一致（决策 4）|
| 503 | `CACHE_BUSY` | 缓存目录剩余容量不足以容纳这次声明的大小（决策 3）|

### 4.3 `GET /api/v1/files/{id}/content`（行为修改，路径/形状不变）

不再返回固定占位文本：按 3.4 节的内部关联找到缓存文件，`Content-Length` 改为文件真实大小，
其余（`Content-Disposition` 的 RFC 5987 文件名处理）不变。错误情况不变（切片 08 §4.4）。
缓存文件理论上不应该缺失（本切片没有任何删除缓存文件的路径，决策 10）；万一出现按
`500 INTERNAL` 处理，不单独定义用户可见错误码。

### 4.4 `POST /api/v1/files/{id}/move`、`DELETE /api/v1/files/{id}`

不变，沿用切片 08 §4.5/§4.6——删除只操作内存树节点，不联动 `upload_tasks`/缓存文件（决策 10）。

## 5. 数据

### 5.1 新表 `upload_tasks`

`internal/migrate/sql/0006_upload_tasks.up.sql`：

```sql
CREATE TABLE `upload_tasks` (
  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `user_id` BIGINT UNSIGNED NOT NULL,
  `sha256` CHAR(64) NOT NULL,
  `path` VARCHAR(1024) NOT NULL,
  `size_bytes` BIGINT UNSIGNED NOT NULL,
  `created_at` DATETIME(3) NOT NULL,
  PRIMARY KEY (`id`),
  KEY `idx_upload_tasks_user_id` (`user_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
```

`user_id` 应用层维护，不加外键约束（同 `sessions`/`devices` 的既有惯例）。这张表这一轮只写不读
（3.3 节），没有 `updated_at`——行一旦插入不会被修改，只会被下一个切片消费时删除或保留。

### 5.2 启动时对账（决策 11）

`zonevaultd` 启动、迁移执行完毕之后，`serve()` 在开始监听前执行一次：

1. 查询 `upload_tasks` 全表 `(id, user_id, sha256, size_bytes)`。
2. 列出 `upload_cache.dir` 下全部文件名，按 `<sha256>_<user_id>` 解析。
3. 表里有行但对应物理文件不存在 → 删这一行。
4. 物理文件存在但表里没有匹配行，或文件名不符合 `<sha256>_<user_id>` 格式 → 删文件，记一条警告日志，不中止启动。
5. 两边都能对上的，把 `size_bytes` 累加作为 `uploadcache.Service.usedBytes` 的初始值。

### 5.3 `docs/SCHEMA.md` / `docs/DEPLOYMENT.md`

验收通过后回写：`docs/SCHEMA.md` 新增 `upload_tasks` 表小节；`docs/DEPLOYMENT.md` 补充
`upload_cache.dir`/`upload_cache.max_bytes` 配置说明和"这张表和缓存目录会一直增长，直到下一个
切片开始消费"的运维提示。

**结论：用户回复"可以"确认。** 进入实现。

## 6. 实现与自验证记录

**实现范围。** 严格按 §3~§5 落地：

- `internal/config`：新增 `UploadCacheConfig`（`dir`/`max_bytes`），`Load` 校验非空/非零。
- 新包 `internal/uploadcache`：准入计数器（`Reserve`/release）、`StageFile`/`CommitStaged`/
  `DiscardStaged`（临时文件流式写入 + 边写边算 sha256）、`InsertTask`、启动对账 `Reconcile`。
- `internal/files`：`CreateFile` 追加 `cacheSHA256` 参数，内部私有 `cacheKey` 映射（不进
  `Node` 导出字段）；新增 `CacheRef`（供下载定位）、`VirtualPath`（拼目标虚拟路径）。
- `internal/migrate/sql/0006_upload_tasks.up.sql`：建表。
- `internal/httpapi`：`handleUploadFile` 改为真实准入控制 + 流式落缓存 + 端到端校验；新增
  `handleUploadCommit`（免传路径）；`handleDownloadFile` 改为读缓存文件真实字节。
- `cmd/zonevaultd`：启动时构造 `uploadcache.Service` 并执行一次 `Reconcile`,再传入 `NewMux`。
- 前端 `web-ui/src/api.ts`：`crypto.subtle.digest` 算 sha256 → 先试 `upload/commit` → `CACHE_MISS`
  静默回退到真实字节的 `XMLHttpRequest` 上传（sha256 字段排在 file 之前）。
- `web-ui/src/HomeShell.tsx`/`styles.css`：上传面板状态机加入 `hashing`/`instant`，对应原型
  §2 的"校验中"/"秒传完成"，错误态展示后端返回的具体 `message`（系统繁忙/校验失败），不再是
  统一的"上传失败"文案。

**测试覆盖。**

- `internal/uploadcache`：12 个测试，覆盖 Path 用户隔离、Stage/Commit/Discard 全流程、超限
  中止、同用户内容去重、`Reserve`/release 的容量拒绝与幂等性、`InsertTask`+`Reconcile` 的
  重启后计数器重建、孤儿行/孤儿文件清理。
- `internal/files`：新增 6 个测试覆盖 `CacheRef`/`VirtualPath`（含跨用户隔离、删除后失效、
  缺失父目录）。
- `internal/httpapi`：新增/改写 9 个测试，覆盖真实字节上传、校验失败（422）、准入拒绝
  （503）、免传命中/未命中（含跨用户防泄漏）、真实下载内容比对、删除不联动缓存/任务表、
  物理文件按用户隔离、真实 mux 路由注册（含 `upload/commit` 与 `upload` 不冲突）。

**验证命令与结果。**

```
env GOCACHE=/tmp/zonevault-go-build-cache go vet ./...                     # 通过
env GOCACHE=/tmp/zonevault-go-build-cache go test ./...                    # 全部 10 个包 ok
npm --prefix web-ui run build                                              # tsc + vite 通过
go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd              # 成功
```

`go test ./...` 里 `internal/uploadcache`/`internal/httpapi` 等包按 AGENTS.md §6 连接
`config.json` 配置的真实 MySQL，仅操作 `zvtest_<pid>_<n>_` 前缀的 fixture 表，用完即删。

**真实端到端浏览器验证。** 沿用切片 08 验收时的技术:临时程序 `cmd/uiverify`（已删除,未提交）
用 `zvtest_uiverify09_` 前缀表起一个真实绑定 `httpapi`+`webui` 的服务,直接调用
`auth.Service.Login` 拿到真实会话 token,配合无头 Chrome + Chrome DevTools Protocol
（`DOM.setFileInputFiles` 挂载真实本地文件）驱动真实交互:

1. 上传一个真实文件（`upload-test.txt`，55 字节）：面板显示"已完成"，列表出现真实的名称/
   大小/时间；`GET /api/v1/files/{id}/content` 取回的字节和原始文件逐字节一致。
2. 用不同文件名、相同内容再传一次：命中免传快速路径，面板显示绿色"秒传完成 · 内容与你之前
   传过的一致"，全程没有传一个字节；缓存目录核对后确实只有一份物理文件，文件名正是
   `<sha256>_<user_id>`（如 `eb355d5…f28a68_1`），验证了决策 6 的按用户内容寻址命名。
3. 用相同文件名再传一次（同目录同名）：正确报"该目录下已存在同名文件或文件夹"并提供重试
   按钮，确认免传路径命中缓存后仍然要过 `CreateFile` 的重名校验，不会绕过。

验证完成后用 `cmd/uiverifycleanup`（同样临时、已删除）删除了 `zvtest_uiverify09_users`/
`sessions`/`upload_tasks` 三张表,并确认真实的 `users`/`sessions`/`upload_tasks` 表行数未受
影响。两个临时 `cmd/` 目录、临时缓存目录、截图和测试文件均已清理,均未提交。

**真实环境边界声明。** 全程未挂载/卸载/格式化任何真实设备，未连接/操作生产配置或活动服务；
唯一接触的真实资源是 `config.json` 指向的 MySQL，且严格限定在 `zvtest_` 前缀表内，验证前后
均确认不影响真实业务表。
