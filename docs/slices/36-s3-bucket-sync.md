# 切片 36：S3 桶双向同步

状态：验收通过，已合并 `main`（`01e553b`）。

分支：`feature/slice-36-s3-bucket-sync`。

## 0. 背景

延续 [25-s3-endpoint-and-buckets.md §0](25-s3-endpoint-and-buckets.md) 定下的方向：那份
文档把"S3 协议"分了三刀（25 密钥+桶绑定、26 对象读写、27 分段上传，27 尚未实现），并明确
把"ZoneVault 主动把数据推到外部 S3"这个反方向留到后续单独走可行性——本切片就是这个反方向
的第一刀。

## 1. 可行性

### 1.1 解决的问题

切片 25/26/31 让 ZoneVault 变成了一个能被机器客户端（`aws-cli`/`rclone`/自研程序）连接的
S3 服务端，但只能被动接受连接，自己没有能力主动把数据同步到别处。用户现在想要的是"S3 基础
同步"：让 ZoneVault 自己（`zonevaultd` 进程内）具备把本地数据和外部 S3 兼容存储
（AWS S3/MinIO/Ceph RGW 等）互相同步的能力，不依赖用户在宿主机上额外安装、配置、维护
`rclone`/`aws-cli`/`mc` 之类第三方程序，也不用另写 cron 脚本去调用它们、在 ZoneVault 之外
单独保管一份外部 S3 凭证。

### 1.2 项目边界

- 后端仍是 Go、元数据仍是 MySQL，不引入新的元数据后端。
- 新增一个**出站**网络访问面：`zonevaultd` 会主动连接用户配置的外部 S3 endpoint。这是
  AGENTS.md §1"新增网络依赖……须获得用户明确同意"覆盖的新依赖点——本轮对话中已确认要做
  （见 §1.3），写入本文档留档；具体端点/凭证由用户在后续"字段与状态"步骤的配置界面里填写，
  ZoneVault 不预置任何外部 S3 地址。
- 新增一个运行时依赖：`aws-sdk-go-v2`（官方维护、模块化的 Go S3 客户端），用户本轮
  明确同意引入，覆盖切片 25 §1.6 定的"手写 SigV4、不引入 SDK"先例——这条先例只约束
  ZoneVault **自己作为 S3 服务端**时的验签/响应实现（切片 25/26/31，继续手写不变），
  不约束本切片"ZoneVault 作为 S3 客户端去连外部服务"这个反方向。理由与方案对比见
  §1.5。
- Web UI 仍是唯一管理入口：新增的"同步配置"落在既有管理入口下，不新开管理面、不新增监听
  端口——本切片复用 Web 管理端口的 `/api/v1/` 接口，不复用切片 25 的独立 S3 监听器（那个
  监听器是"外部客户端连进来"的入口，方向相反）。
- 复用切片 25 已确立的"桶绑定某个目录"关系作为同步范围的锚点（见 §1.3 同步范围）。

### 1.3 本轮已确认的方向、触发、范围、语义

"基础同步"本身有多个方向性分叉，逐项列出选项、取舍，并记录用户本轮的选择：

| 决策点 | 已否决方案 | 已否决理由 | **本轮选定** |
| :--- | :--- | :--- | :--- |
| 同步方向 | 仅 Push（本地→外部） | 只解决离站备份，不满足用户"双向"的需求 | **双向**：本地↔外部 S3 互相同步 |
| | 仅 Pull（外部→本地） | 只解决导入，同上 | |
| 触发方式 | 定时/后台持续同步 | 需要新增后台调度机制，资源占用和复杂度显著更高，且双向镜像语义还没验证过，不适合一开始就常驻自动跑 | **手动触发**：Web UI 点"立即同步"，一次性比对+传输 |
| 同步范围 | 整个用户根目录 | 不区分桶，和切片 25 已确立的"桶=目录绑定"模型脱节，粒度也不可控 | **按已绑定的 S3 桶**：同步目标是某个桶绑定的本地目录 ↔ 某个外部 S3 桶，桶与外部目标的映射关系是"数据"步骤要设计的新表 |
| 删除语义 | 只增量上传，不删远端 | 达不到用户要的"镜像"效果 | **完全镜像**：任一侧删除的对象，另一侧在下次同步时也删除（首次同步例外，见 §1.4.2） |

双向 + 完全镜像删除是这四项里复杂度最高的组合，由此带来两个必须在可行性阶段钉死的技术
前提，否则字面执行"完全镜像"会有真删错数据的风险，见 §1.4。

### 1.4 双向镜像删除的技术前提（本轮已确认）

#### 1.4.1 基线快照

双向同步要分清"这边新增的"和"那边被删的"：本地有、远端没有的一个 key，可能是本地刚
新建的，也可能是远端刚删除的——只看两侧当前状态无法区分。因此每次成功同步后，都要落一份
"基线快照"（该桶范围内，本地和远端各自的 key + 内容哈希/ETag + 上次同步时间），下次同步时
拿当前两侧状态分别和基线比较，才能推出"新增"还是"删除"。基线快照落在 MySQL 新表，具体
字段留到"数据"步骤设计。

#### 1.4.2 首次同步：零删除并集

首次同步时没有基线快照，如果字面执行"完全镜像"，会把"本地/远端从未见过的对方独有内容"
误判成"已被对方删除"，反而删掉从未同步过的历史数据。因此首次同步固定按**零删除并集**
处理：两侧各自缺的文件互相同步过去补齐，不删除任何一边的任何内容；首次同步成功后落基线
快照，从第二次同步起才启用真正的双向删除镜像语义。

#### 1.4.3 真冲突：两侧都保留

同一个 key 在两侧相对基线都发生了修改、且内容不一致（真冲突，不是单纯的新增或删除）时，
不静默用一方覆盖另一方：两侧原内容都保留，把内容不同的那一份另存为带来源和时间戳标记的
冲突副本（例如 `cat.jpg` + `cat.conflict-remote-<时间戳>.jpg`），本次同步不自动判定谁对谁
错，留给用户之后自己比对、手动清理。具体命名规则和用户可见的冲突提示方式留到"字段与状态"
/"原型"步骤设计。

### 1.5 技术方案对比：靠什么做同步的比对与传输

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| A 标准库手写 | 反向复用切片 25/26 的 SigV4 签名手法：`net/http` 发 `ListObjectsV2`/`PutObject`/`GetObject`/`DeleteObject`，自己实现分页、XML 解析、重试/退避 | 完全可控、零新依赖，但列表分页、错误码分支、（未来若要支持大文件）分段上传全部要自己写、自己踩坑，工作量和维护成本都在 ZoneVault 自己身上 |
| **B（推荐/已选）`aws-sdk-go-v2`** | 用官方维护的 `github.com/aws/aws-sdk-go-v2`（`service/s3` + `credentials` + `feature/s3/manager`）做 `ListObjectsV2`/`PutObject`/`GetObject`/`DeleteObject`，分页、重试、分块传输（`manager.Uploader`/`Downloader`）都是 SDK 现成能力；比对/基线快照/冲突处理（§1.4）仍是 ZoneVault 自己的业务逻辑，不属于 SDK 范围 | 用户本轮已明确同意引入这一个运行时依赖；SDK 本身只是"S3 协议的 HTTP 客户端"，不是可执行程序、不需要用户在宿主机额外安装维护，和"不依赖第三方**程序**"的要求（针对 `rclone`/`aws-cli` 这类外部可执行文件）并不冲突。换来的是列表分页、限流重试、大对象分块传输这些容易出 bug 的细节交给了经过大量生产验证的官方实现 |
| C 内嵌 `rclone` 作为 Go 库 | 复用 rclone 成熟的比对/传输/`bisync` 冲突处理逻辑 | 引入体量巨大的第三方依赖树（rclone 本体含几十个云存储 backend），且比对/冲突策略是 rclone 自己的一套，和 §1.4 已经确认的基线/冲突设计不一定对得上，不选 |
| D Shell out 调用外部 `rclone`/`aws-cli`/`mc` 可执行文件 | 实现最省事，直接拼命令行调用 | 需要用户在宿主机单独安装、升级、维护这些外部程序，命令行传参/解析输出也是新的攻击面；与"不依赖第三方程序"的要求直接冲突，不选 |

选定方案 B。同步的**比对/基线快照/冲突处理**（§1.4）仍然是 ZoneVault 自己在
`internal/s3sync` 里实现的业务逻辑，SDK 只负责底层 HTTP 请求这一层，不会把"双向镜像"
的核心语义交给 SDK 决定。

### 1.6 留到后续步骤的问题

以下问题本轮不展开，按第 4 节顺序留到对应步骤：

- 外部 S3 凭证（access key/secret）的存储方式（是否加密落库）——留到"数据"步骤。
- 冲突副本的具体命名规则、同步进度/结果/冲突列表在 Web UI 上如何展示——留到"字段与状态"
  和"原型"步骤。
- 单次同步涉及的对象数量/断点续传等性能边界——本切片先不预设，如果在原型或实现阶段发现
  明显不够用，届时再单独确认。
- 大文件上传到外部 S3 一侧：`aws-sdk-go-v2` 的 `manager.Uploader` 自带分块上传，超过
  阈值会自动转分段上传，本切片这一侧不需要再等切片 27。但反方向——从外部 S3 拉取大对象
  写回本地 zone、以及 ZoneVault **自己的 S3 服务端**接收超过单次 `PutObject` 上限的
  写入——仍然是切片 27（尚未实现）的范围，本切片不顺带做。具体阈值和实现细节留到"接口"/
  "数据"步骤设计。

## 2. 原型

已确认（用户明确回复"没问题"）。原型稿：`designs/zonevault/pages/front/s3-sync.html`
（侧栏 S3 分组新增"同步"导航项），在线镜像
<https://claude.ai/design/p/9bbd3324-a129-441f-bfeb-9faf911cece3>（"S3 同步"卡片）。

确认的交互：

- 列表页新增"同步"视图，表格列为本地桶、外部目标、上次同步、状态（从未同步/已同步/
  同步中/上次失败）、操作（立即同步/编辑/删除）。空态、加载中、加载失败三态齐全。
- "新建/编辑同步目标"弹窗：本地桶（下拉，已配置同步的桶不可再选；编辑时桶不可更改）、
  外部 S3 端点、外部桶名称、Access Key ID、Secret Access Key（编辑时留空=不修改）、
  "测试连接"按钮（弹窗内联展示成功/失败，不阻断保存）。
- "删除同步目标"弹窗：明确说明不影响本地/外部已同步的文件，只删同步关系和基线，
  重新添加视为首次同步。
- "立即同步"按目标当前状态分两条路径：从未同步过 → 先弹"首次同步确认"（§1.4.2 的
  零删除并集说明）；已有基线 → 先弹"同步预览"（比对计数：上传/下载/删除本地/删除
  远端/冲突，冲突列出具体 key 和即将生成的冲突副本名）。两条路径确认后都进入"同步中"
  弹窗，结束后进入"同步结果"弹窗（成功或部分失败两种文案，部分失败列出失败 key 和
  原因）。比对/连接阶段失败（认证失败、连接超时等）直接进入"同步未能开始"弹窗，
  不产生任何改动。
- 原型的"同步中"弹窗展示了一个示例性的"正在处理第 18 / 42 个对象"计数——这是否是
  真实可实现的进度，取决于下面"接口"小节的执行模型选择，留到该小节确认后再定案
  （见 §4.1 决策 1）。

## 3. 字段与状态

### 3.1 同步目标

一行同步目标对应原型"目标列表"的一行，字段：

| 字段 | 说明 |
| :--- | :--- |
| `id` | 目标 ID |
| `bucketId`/`bucketName` | 关联的本地已绑定桶（[25-s3-endpoint-and-buckets](25-s3-endpoint-and-buckets.md) 的 `buckets` 表），列表展示直接带 `bucketName`，不用前端再查一次 |
| `endpoint` | 外部 S3 端点（含协议前缀） |
| `remoteBucket` | 外部桶名称 |
| `accessKeyId` | 外部 Access Key ID，编辑时回显；`secretAccessKey` 不回显（同 `s3_credentials` 的一次性展示克制，只是这里是"不回显"而不是"只显示一次"，因为要支持后续编辑复核） |
| `lastSyncAt` | 上次执行完成时间，`null` 表示从未执行过 |
| `lastSyncFailed` | 上次执行是否存在失败项（布尔） |

### 3.2 状态推导（不新增"状态"列）

原型的"从未同步/已同步/上次失败"三个展示态，直接由 `lastSyncAt`/`lastSyncFailed` 推导，不单独存一列：

- `lastSyncAt IS NULL` → 从未同步（同时是"点立即同步走首次同步路径"的判断依据，§1.4.2）
- `lastSyncAt` 非空且 `lastSyncFailed = FALSE` → 已同步
- `lastSyncAt` 非空且 `lastSyncFailed = TRUE` → 上次失败

"同步中"不是持久状态：执行模型是同步阻塞单请求（见 §4.1 决策 1），"正在跑"只在请求处理期间存在，用进程内存里的 `map[targetID]struct{}` + 互斥锁表示（同一 target 同时只允许一次 `run`，不同 target 互不阻塞，运行期间不持有 [10-zone-write](10-zone-write.md) 决策 7 的全局写锁——本地落盘复用既有 `uploadcache.StageFile`/入队路径，真正占用该锁的是已经在跑的后台 worker，不是本次 HTTP 请求）。`zonevaultd` 重启会清空这个内存标记，不需要持久化或启动时清理。

### 3.3 新建/编辑表单字段与校验

| 字段 | 规则 |
| :--- | :--- |
| `bucketId` | 必填；必须是当前用户名下、尚未被其它同步目标占用的桶；**编辑时不可更改**（改桶等于换了同步范围，语义上应该删除重建） |
| `endpoint` | 必填，`http://` 或 `https://` 开头 |
| `remoteBucket` | 必填，1–63 字符；只做长度粗校验，不套用 AWS 桶命名正则——这是"别人的" S3 实现（MinIO 等），命名规则未必和 AWS 一致，交给外部服务在真正请求时判断 |
| `region` | 选填，留空按 `us-east-1` 处理（实现阶段发现的缺口，本轮已确认补上，见 §6）；SigV4 签名和 SDK client 都用这个值。MinIO/Ceph RGW 等自建服务通常忽略这个值，真实 AWS S3 非 `us-east-1` 的桶需要按桶实际所在区域填写 |
| `accessKeyId` | 必填 |
| `secretAccessKey` | 新建必填；**编辑时留空 = 不修改**已保存的值 |

### 3.4 运行结果字段（对应"同步预览"和"同步结果"弹窗）

| 字段 | 说明 |
| :--- | :--- |
| `isFirstSync` | 是否按零删除并集处理（§1.4.2） |
| `uploaded`/`downloaded` | 本次上传到远端/从远端下载的对象数 |
| `deletedLocal`/`deletedRemote` | 本次删除本地/远端的对象数；`isFirstSync=true` 时恒为 0 |
| `conflicts` | `[{key, conflictCopyKey}]`，两侧都改过且内容不一致的 key 和生成的冲突副本 key |
| `failed` | `[{key, reason}]`，本次未能同步的对象和原因（如超出大小上限、网络错误），未改动这些对象，下次同步会重新尝试 |

上面这组字段里，`isFirstSync`/`uploaded`/`downloaded`/`deletedLocal`/`deletedRemote`/
`conflicts` 同时也是新增的只读预览接口（§4.4 `GET .../preview`，本轮已确认补上，见 §6）
的响应字段——预览只比对不执行，没有 `failed`（还没真正尝试传输，无从谈起失败）。

## 4. 接口

### 4.1 决策 1：同步执行模型（本轮已确认）

`POST .../run` 同步阻塞至执行完成，响应体直接带最终结果，对齐
[17-deep-gc](17-deep-gc.md) 深度回收执行接口（[HTTP_API.md §11.2](../HTTP_API.md)）
"管理员指定数量、同步跑完、不做异步轮询"的先例，不新增任务表/后台协程。代价：没有
真实的分批进度上报机制，"同步中"弹窗只能是不确定进度的转圈 + 静态提示（已回写原型，
见 §2 和对应的原型提交记录）。

### 4.2 决策 2：外部密钥存储方式（本轮已确认）

明文存库，对齐 `s3_credentials`（[25-s3-endpoint-and-buckets](25-s3-endpoint-and-buckets.md)
§1.4/§5.1）已确认的先例。差异记录在案：`s3_credentials` 泄露只能打到 ZoneVault 自己，
这张新表泄露会连带暴露用户的外部云账号访问权限，风险量级更高；在没有外部 KMS 的前提下，
应用层对称加密只是把"泄露入口"从数据库转移到"解密密钥的存放位置"（多半还是
`config.json` 或环境变量，通常和数据库一起暴露），并不消除风险，反而新增密钥管理和
编辑时"无法回显明文供核对"的可用性代价——本轮用户在两者间选择明文。回写到
`docs/DEPLOYMENT.md` 时需要补一条：这张表让数据库的访问权限保护比以前更重要。

### 4.3 编辑时"测试连接"如何处理已保存但不回显的密钥（设计过程中发现，非产品判断）

原型的"测试连接"按钮在设计接口时发现一个真实缺口：编辑已有目标且不修改密钥时，
表单的 `secretAccessKey` 留空，如果测试连接要求这个字段必填，用户没法在不重新输入
密钥的情况下测试当前配置。解法：编辑场景的测试连接允许省略 `secretAccessKey`，
省略时后端用该 `id` 已存库的密钥代入；`endpoint`/`remoteBucket`/`accessKeyId` 仍然
用表单当前值（可能是用户刚改过、还没保存的），不是库里的旧值。新建场景没有 `id`，
四个字段必须都传。

### 4.4 接口列表

延续 [25-s3-endpoint-and-buckets.md](25-s3-endpoint-and-buckets.md) 的先例，密钥/桶
绑定这类同一功能的多个端点放在一起设计。全部要求已登录会话；目标按 `owner_id` 过滤到
当前用户，和 `buckets`/`s3_credentials` 现有的可见性模式一致，不做跨用户共享。

| 方法 + 路径 | 说明 |
| :--- | :--- |
| `GET /api/v1/s3-sync/targets` | 列出当前用户的全部同步目标（含 §3.1 字段） |
| `POST /api/v1/s3-sync/targets` | 新建，校验规则见 §3.3 |
| `PATCH /api/v1/s3-sync/targets/{id}` | 编辑（`bucketId` 不可改；`secretAccessKey` 留空=不修改） |
| `DELETE /api/v1/s3-sync/targets/{id}` | 删除同步关系和全部基线快照行，不影响 `files`/zone 数据 |
| `POST /api/v1/s3-sync/targets/test-connection` | 新建场景测试连接，四个字段都必填 |
| `POST /api/v1/s3-sync/targets/{id}/test-connection` | 编辑场景测试连接，`secretAccessKey` 可省略（见 §4.3） |
| `GET /api/v1/s3-sync/targets/{id}/preview` | 只比对不执行，本轮已确认补上（见 §6）：复用 `run` 的比对逻辑，返回 §3.4 结果结构（不含 `failed`）；对齐 [17-deep-gc](17-deep-gc.md) `candidates`/`run` 分离的先例，两次调用之间远端可能变化，数字允许有轻微误差 |
| `POST /api/v1/s3-sync/targets/{id}/run` | 执行一次同步，同步阻塞至完成（§4.1），响应见 §3.4 |

错误码（沿用 §1 通用错误信封）：

| `error.code` | 触发条件 |
| :--- | :--- |
| `INVALID_REQUEST` | 必填字段缺失或格式不对 |
| `BUCKET_NOT_FOUND` | `bucketId` 不存在或不属于当前用户 |
| `BUCKET_ALREADY_HAS_TARGET` | 该桶已经配置过同步目标 |
| `TARGET_NOT_FOUND` | 编辑/删除/测试连接/运行的目标不存在或不属于当前用户 |
| `SYNC_ALREADY_RUNNING` | 同一目标已有一次 `run` 在执行（409，§3.2 的并发保护） |
| `UPSTREAM_UNREACHABLE` | 测试连接/运行时无法连接外部端点 |
| `UPSTREAM_AUTH_FAILED` | 外部认证失败（Access Key/Secret 不对） |
| `UPSTREAM_BUCKET_NOT_FOUND` | 外部桶不存在 |
| `INTERNAL_ERROR` | 兜底 |

## 5. 数据

### 5.1 `s3_sync_targets`

同步目标配置。新建 `0036_s3_sync_targets.up.sql`。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键（UUIDv7） |
| `owner_id` | `BINARY(16) NOT NULL` | 对应 `users.id`，应用层维护，无外键约束 |
| `bucket_id` | `BINARY(16) NOT NULL` | 对应 `buckets.id`，应用层维护，无外键约束 |
| `endpoint` | `VARCHAR(255) NOT NULL` | 外部 S3 端点，含协议前缀 |
| `remote_bucket` | `VARCHAR(63) NOT NULL` | 外部桶名称 |
| `region` | `VARCHAR(64) NOT NULL DEFAULT 'us-east-1'` | SigV4 签名区域（实现阶段发现的缺口，本轮已确认补上，见 §6），由 `0038_s3_sync_targets_add_region.up.sql` 用 `ALTER TABLE` 追加，不是随 `0036` 一起建表——这张表已经实现完成，按 AGENTS.md 的 schema 演进方式直接 `ALTER` 加字段 |
| `access_key_id` | `VARCHAR(128) NOT NULL` | 外部访问密钥 ID（外部服务格式不定，放宽到 128） |
| `secret_access_key` | `VARCHAR(256) NOT NULL` | 外部密钥，明文存储（§4.2 已确认） |
| `last_sync_at` | `DATETIME(3) NULL` | 上次执行完成时间；`NULL` = 从未执行过（§3.2） |
| `last_sync_failed` | `TINYINT(1) NOT NULL DEFAULT 0` | 上次执行是否存在失败项 |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |

主键 `(id)`，唯一索引 `uq_s3_sync_targets_bucket_id (bucket_id)`（一个桶只能配一个同步
目标），索引 `idx_s3_sync_targets_owner_id (owner_id)`。不参与 `zonevaultd` 启动时的
`LoadAll` 内存树，直接查库（和 `s3_credentials`/`buckets` 同一个模式）。

### 5.2 `s3_sync_baseline_entries`

双向镜像删除的基线快照（§1.4.1），一行对应一个目标下的一个 S3 key。新建
`0037_s3_sync_baseline_entries.up.sql`（和上一张表分两个迁移文件，因为语义上是
两张独立的表，不是同一张表的列增量）。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键（UUIDv7） |
| `target_id` | `BINARY(16) NOT NULL` | 对应 `s3_sync_targets.id`，应用层维护 |
| `object_key` | `VARCHAR(1024) NOT NULL` | 桶内 S3 key |
| `local_sha256` | `CHAR(64) NULL` | 上次同步时本地内容哈希；`NULL` = 当时本地没有这个 key |
| `remote_etag` | `VARCHAR(64) NULL` | 上次同步时远端 ETag；`NULL` = 当时远端没有这个 key |
| `updated_at` | `DATETIME(3) NOT NULL` | 该行最后一次刷新时间 |

主键 `(id)`，唯一索引 `uq_s3_sync_baseline_target_key (target_id, object_key)`，索引
`idx_s3_sync_baseline_target_id (target_id)`（删除目标时按这个索引批量清理基线行，
应用层在同一个事务里做，`DELETE /targets/{id}` 一次性删掉目标行和全部基线行）。

不新增冲突历史表：冲突副本本身是写进 `files` 树的真实文件（按
`<name>.conflict-remote-<时间戳>.<ext>` 命名），在"全部文件"或 S3 客户端里直接可见，
不需要专门的表去追踪历史冲突记录。

## 6. 实现与验收

实现已完成（分支 `feature/slice-36-s3-bucket-sync`），后端 `internal/s3sync`
+ 8 个 `/api/v1/s3-sync/targets*` 接口（含只读预览，见下方缺口 2）+ 前端
`S3SyncPage`，均已通过自动化测试（真实 zvtest_ 前缀 MySQL 表 + 合成
HM-SMR 设备 + 复用 `internal/s3api` 当"假外部 S3"服务器）。**尚未经用户
黑盒验收**，本节记录实现阶段发现的、和上面确认设计的出入：

- §5.2 `local_sha256 CHAR(64)` 改成 `local_md5 CHAR(32)`：真实 S3 单对象
  ETag 就是内容 MD5，改用 MD5 能直接和远端 ETag 比较判定真冲突，不用整份
  下载内容重算。纯内部比较用的哈希算法选择，不影响任何接口字段。
- §5.2 的唯一索引 `uq_s3_sync_baseline_target_key (target_id, object_key)`
  按字面实现会超过 InnoDB 单个索引 3072 字节上限（`object_key`
  是 `VARCHAR(1024)`，utf8mb4 编码下达到 4096 字节，实现阶段实测触发
  MySQL Error 1071）。改成新增一个 `object_key_hash`
  （`GENERATED ALWAYS AS (SHA2(object_key, 256)) STORED`）承载唯一索引，
  `object_key` 列本身仍然存取完整原始 key。纯内部存储机制调整，`object_key`
  的语义/取值不变。
- §3.3 表单字段的"留空"约定统一成空字符串代表"未提供/不修改"（编辑时的
  `secretAccessKey`、编辑场景测试连接的 `secretAccessKey`），没有用
  `*string`/`null` 区分"传了空串"和"没传"——和这几个接口其它地方的既有
  惯例一致，纯技术实现选择。
- 实现阶段发现的两个真实缺口，均已征得用户确认并完成实现（具体设计见
  对应的 §3/§4/§5 更新）：
  1. **region**：补了一个选填的 `region` 字段，默认 `us-east-1`（§3.3/
     §5.1）。`s3_sync_targets` 表已经建完，按 AGENTS.md 的 schema 演进
     方式用新迁移 `0038_s3_sync_targets_add_region.up.sql` 直接
     `ALTER TABLE ... ADD COLUMN`，不是随初始建表一起加；`Target`/CRUD
     （Create/Update）/两个 TestConnection/`Run`（含 `Preview` 共用的
     `buildClient`）全部接上这个字段，留空一律按 `us-east-1` 落库/参与
     签名。前端新建/编辑表单新增对应输入框，原型
     `designs/zonevault/pages/front/s3-sync.html` 同步补上，已推送到线上
     镜像。
  2. **同步预览的真实数字**：新增 `GET /api/v1/s3-sync/targets/{id}/preview`
     只读端点，把 `Run` 原来"列本地清单+列远端清单+读基线+算 diff"这部分
     只读逻辑抽成 `gatherSyncContext`/`decideKey`，`Run`/`Preview` 共用同
     一套比对判断，`Preview` 只统计不执行、不落库。前端非首次同步点"立即
     同步"时先调这个接口拿真实计数，填进"同步预览"弹窗（上传/下载/删除
     本地/删除远端/冲突数 + 冲突列表），和原型确认的视觉一致；首次同步的
     确认弹窗保持纯文字说明不变。
- 已知的行为简化（§1.4.3 真冲突判定的边界情况）：某个 key 在基线之后一侧
  被删除、另一侧同时被独立修改时，按"存在的一方跟随对方的删除"处理（不
  生成冲突副本）——因为被删的一方已经没有内容可比较，无法判断这是否也
  是一次真冲突。属于设计文档没有覆盖到的边界情况，按最简单直觉的规则
  实现，不是刻意的产品决策。
- **用户黑盒验收中发现并修复的真实缺陷**：`conflicts`/`failed`
  （§3.4）在没有冲突/失败项时是 Go 里的零值 nil slice，`encoding/json`
  会把它序列化成 `null` 而不是 `[]`；前端按数组类型直接
  `.length`/`.map()`，一个没有冲突和失败项的正常同步（多数/首次同步都
  会命中这条路径）返回后立刻抛异常，页面没有错误边界，整页白屏。修复：
  `Run`/`Preview` 返回前统一把这两个字段的 nil 值兜底成空切片，保证响应
  里永远是数组，符合本节本来就写的 `[{...}]` 契约。已重新跑
  `go test ./internal/s3sync/... ./internal/httpapi/...`、
  `npm --prefix web-ui run build`、`make build` 确认通过。

## 7. 后续调整

### 2026-09-19：§2「不产生任何改动」收窄为「不改动任何文件、对象和基线」

§2 原型确认里那句"比对/连接阶段失败（认证失败、连接超时等）直接进入'同步未能开始'弹窗，
不产生任何改动"，在实现里被 `TestRunUnreachableEndpointMakesNoChanges` 落实为一条更强的
断言：连接失败后 `s3_sync_targets.last_sync_at` 必须保持 `NULL`。

[切片 37 §3.2](37-s3-scheduled-sync.md) 之后这条不再成立：`last_sync_at` 同时承担"展示上次
同步时间"和"定时同步的到期计时"两个职责，只记成功就意味着一个持续失败的目标永远判定到期
——后台扫描每 60 秒重试一次并推一条失败消息，和切片 37 §3.2 已确认的"不会无限高频重试"
以及"失败时列表页'上次失败'标签置位"两条同时矛盾（详见[切片 37 §7 修复记录](37-s3-scheduled-sync.md)）。

**收窄后的口径（用户 2026-09-19 确认）：** "不产生任何改动"指**不改动任何文件、对象和
基线**——不上传、不下载、不删除任何一侧的数据，不写 `s3_sync_baseline_entries`。这次失败
尝试本身仍然要记进 `s3_sync_targets` 的 `last_sync_at`/`last_sync_failed`，它是调度和状态
展示用的元数据，不是用户的数据。用户可见的变化：连接失败之后列表页那一行从"从未同步"变成
显示这次尝试的时间加一个"上次失败"标签。

对应测试更名为 `TestRunUnreachableEndpointMakesNoDataChanges`，"基线 0 行"的断言原样保留，
只放开 `last_sync_at` 那一条。

**对应提交。** `185d9e5`（与切片 37 §7 修复记录同一提交），已合并 `main`（`fc73705`）。
