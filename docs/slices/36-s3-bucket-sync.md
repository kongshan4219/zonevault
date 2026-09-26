# 切片 36：S3 桶双向同步

状态：验收通过，已合并 `main`。

本地桶与外部 S3 端点按基线双向同步，首次以零删除并集建立基线。

## 0. 背景

作为客户端连接用户配置的外部 S3 兼容端点，同步以本地已绑定桶为范围。

## 1. 设计依据

### 1.1–1.3 方向与边界

采用双向同步和完全镜像删除，Web 手动触发，定时触发另见[切片 37](37-s3-scheduled-sync.md)。
出站客户端使用已批准的 `aws-sdk-go-v2`；服务端 SigV4 实现保持独立。一个本地桶绑定一个目标。

### 1.4 基线与冲突

#### 1.4.1 基线快照

只看两边现状无法区分“一侧新增”和“另一侧删除”，必须用上次基线比较。
快照按目标与 key 保存两侧内容标识，结构见[基线表](../schema/s3_sync_baseline_entries.md)。
前置失败不更新文件和基线，但要记录失败尝试时间供调度使用。

#### 1.4.2 空基线时的零删除并集

空基线时补齐两侧各自缺失的内容，不删除任一侧历史文件；建立基线后才能比较两侧变更并镜像删除。
首次失败可能已推进 `lastSyncAt`，所以是否空基线必须独立判断，不能只依赖 `isFirstSync` 展示字段。

#### 1.4.3 冲突保留

双方相对基线都修改且内容不同时，保留两份内容，把另一份写成带来源、时间戳的冲突副本，
不按时钟强行决定哪份覆盖另一份。冲突项由用户比较和清理。

### 1.5 客户端选择

SDK 复用 S3 兼容客户端与分段推送能力，无需用户另行安装 rclone 或维护外部 cron/凭据。

### 1.6 大小与解绑

推送使用 SDK 分段能力，拉取独立上限见[切片 51](51-sync-large-object-pull.md)。
解绑的事务级联与历史孤儿清理见[切片 50](50-bucket-unbind-sync-cascade.md)。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/front/s3-sync.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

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
| `region` | 选填，留空按 `us-east-1` 处理；SigV4 签名和 SDK client 都用这个值。MinIO/Ceph RGW 等自建服务通常忽略这个值，真实 AWS S3 非 `us-east-1` 的桶需要按桶实际所在区域填写 |
| `accessKeyId` | 必填 |
| `secretAccessKey` | 新建必填；**编辑时留空 = 不修改**已保存的值 |

### 3.4 运行结果字段（对应"同步预览"和"同步结果"弹窗）

| 字段 | 说明 |
| :--- | :--- |
| `isFirstSync` | 是否尚未记录同步尝试（`lastSyncAt` 为空）；删除计划仍取决于基线，见 §1.4.2 |
| `uploaded`/`downloaded` | 本次上传到远端/从远端下载的对象数 |
| `deletedLocal`/`deletedRemote` | 删除本地/远端的对象数；空基线的并集同步时恒为 0 |
| `conflicts` | `[{key, conflictCopyKey}]`，两侧都改过且内容不一致的 key 和生成的冲突副本 key |
| `failed` | `[{key, reason}]`，本次未能同步的对象和原因（如超出大小上限、网络错误），未改动这些对象，下次同步会重新尝试 |

上面这组字段里，`isFirstSync`/`uploaded`/`downloaded`/`deletedLocal`/`deletedRemote`/
`conflicts` 同时也是新增的只读预览接口（`GET .../preview`）
的响应字段——预览只比对不执行，没有 `failed`（还没真正尝试传输，无从谈起失败）。

## 4. 接口

当前接口契约：[17. S3 桶双向同步接口(`/api/v1/s3-sync/targets*`)](../http-api/17-s3-sync.md)。

原章节编号对应的内容统一在以上契约中维护：

- §4.1：同步执行模型
- §4.2：外部密钥存储方式
- §4.3：编辑时使用已保存但不回显的密钥测试连接
- §4.4：接口列表

## 5. 数据

当前表结构：[`s3_sync_targets`](../schema/s3_sync_targets.md)、[`s3_sync_baseline_entries`](../schema/s3_sync_baseline_entries.md)。迁移约定见[结构变更](../schema/changes.md)。

原章节编号对应的内容统一在以上契约中维护：

- §5.1：`s3_sync_targets`
- §5.2：`s3_sync_baseline_entries`

## 6. 维护约束与验证边界

前置检查失败不改文件、远端对象或同步基线，但仍记录 `last_sync_at` / `last_sync_failed`，供状态展示和下一轮调度计时。解绑联动见[切片 50](50-bucket-unbind-sync-cascade.md)。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
