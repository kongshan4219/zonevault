# 切片 51：S3 同步拉取方向的大对象

状态：已合并 `main`（`2f663ae`），由用户批准合并；门禁全部通过。可行性、方案、跳过原型、
字段与状态、接口、数据设计均已确认（2026-09-20）。**真实环境大于 5 GiB 对象的拉取
（§6 验收标准 1）尚未在真机验证**，见 §7。
分支：`feature/slice-51-sync-large-object-pull`（已删除）

## 1. 可行性

**解决的问题。** 桶同步（[切片 36](36-s3-bucket-sync.md)/[切片 37](37-s3-scheduled-sync.md)）
从外部桶拉回本地时，单个对象超过 5 GiB 直接计入 `failed`，而且**每次同步都重新尝试、每次都
失败**——这个对象永远同步不下来，同步结果弹窗上会一直挂着这一条。推送方向（本地→外部）由
`manager.Uploader` 自动分段，没有任何上限，所以这是一个单向缺口：ZoneVault 自己的 S3 端点通过
分段上传（[切片 39](39-s3-multipart-upload.md)）就能存下远大于 5 GiB 的对象（`s3.max_object_bytes`
限的是单次 `PutObject` 和**每个分段**），这样的对象推出去之后再也拉不回来。

**读代码确认的几件事**（和"缺分段下载"的直觉不一样）：

1. **拉取路径本来就是流式的**：`internal/s3sync/run.go` 的 `downloadToLocal` 直接把 `GetObject`
   的 `Body` 交给 `uploadcache.StageFile` 边读边落盘，不进内存。5 GiB 是**政策上限，不是技术
   天花板**——`internal/s3sync/s3sync.go` 里一个写死的 `defaultMaxObjectBytes = 5 << 30`。
2. **这个上限今天连配置都改不了**：`s3sync.Service` 有 `MaxObjectBytes` 字段，但
   `cmd/zonevaultd/main.go` 组装 `s3sync.Service` 时没有传，永远落到默认值。
   [HTTP_API.md §17.8](../HTTP_API.md) 记的"不随 `config.json` 的 `s3.max_object_bytes` 变化"
   说的就是这件事。
3. **zone 层没有文件大小天花板**：`zonewrite/alloc.go` 的 `AllocateSegments` 本来就支持一份内容
   跨多个 zone（[切片 10 §3.3](10-zone-write.md)）。
4. **真正的天花板是上传缓存配额**：`downloadToLocal` 在下载前 `Reserve(declaredSize)` 一次性预占
   整个对象大小。超过 `upload_cache.max_bytes` 的对象无论上限抬到多高都拉不动；而一个很大的对象
   在下载期间会占住大半配额，普通上传这段时间会撞 `CACHE_BUSY` 背压（[DEPLOYMENT.md §2.2](../DEPLOYMENT.md)
   记的预期背压）。
5. **没有断点续传**：一次 `GetObject` 拉到底，中途断网整份作废，下次同步从零再来。这和"上限"
   是两个独立问题——分块下载解决的是长传输的健壮性，不解决能不能拉。

**项目边界。** 仍在 AGENTS.md §1 范围内：不新增依赖、不新增管理入口、不改技术选型。新增一个
可选配置项属于运维配置，不是新的 API 边界。

**方案对比。**

| 方案 | 做法 | 取舍 |
| :--- | :--- | :--- |
| A. 去掉固定上限 | 删掉 5 GiB 常量，能不能拉完全由缓存配额决定 | 最小改动，解决"永远拉不回来"。但没有防呆：一个超大对象下载期间会把缓存占满，普通上传全程 `CACHE_BUSY` |
| **B. 上限可配置，缺省即缓存配额（采纳）** | 删掉写死的 5 GiB 默认值，改为 `config.json` 可选配置：不配就没有独立上限（能不能拉由缓存配额决定），配了就是显式硬顶 | 解决"永远拉不回来"，同时保留一个旋钮让运维约束单个对象最多吃掉多少缓存。代价是多一个配置项 |
| C. B + Range 分块与断点续传 | 自己按 Range 分块顺序取，记录续传位点 | 再解决长传输中断。改动中等，验收要构造中断场景；在真的开始同步几十 GiB 对象之前，这是没有证据支撑的投资 |
| D. 流式直写 zone，绕开缓存 | 下载边算 sha256 边直接写 zone，不经过上传缓存 | 才能真正去掉缓存配额天花板。但要动内容寻址去重（`findCommittedContent` 依赖整份 sha256）和"写完才建 `files` 节点"的落地链路，推翻切片 10/16 已验收的核心设计 |

**用户决策（2026-09-20）：**

1. 采用方案 B。
2. 默认口径是**缺省即缓存配额**：`config.json` 不配这个键时不设独立上限，能不能拉取决于上传
   缓存配额——"配多大缓存就能拉多大对象"，语义最直观。
3. 方案 C 的断点续传不在本切片，等真的开始同步大对象并遇到中断再单独立项；方案 D 不做。

**跳过原型（AGENTS.md §4「无新交互或视觉变化」）。** 本切片唯一的用户可见变化是同步结果弹窗
里失败条目的**原因文案**。该列表的结构（`key · reason` 一行一条，`web-ui/src/pages/front/S3SyncPage.tsx`）
是切片 36 已验收的，本切片不动结构、不加控件、不改布局，只让 `reason` 的内容更可诊断，因此跳过
原型环节，以及随之不需要的"字段与状态"里的前端状态部分。可行性与验收不跳过。

## 2. 字段与状态

**没有新的前端状态。** 同步结果弹窗的 `failed[]` 渲染逻辑不变。

**新增一个配置字段**（`internal/config`）：

| 配置键 | 类型 | 说明 |
| :--- | :--- | :--- |
| `s3.sync_max_object_bytes` | `ByteSize`（数字或 `"5G"` 这类带单位字符串，同 `upload_cache.max_bytes`） | 从外部桶拉取单个对象的显式上限。**缺省/0 = 不设独立上限**，此时能不能拉只由 `upload_cache.max_bytes` 决定 |

放在 `s3` 段而不是新开顶层段：桶和同步目标都是 S3 这一层的概念，`s3` 段已经有
`max_object_bytes`，两个"对象大小"旋钮放在一起便于对照。注意这个键和 `s3.listen_addr` 无关
——同步功能不要求启用 S3 协议监听器，所以它要在 `ListenAddr` 为空时也被读取（`S3Config` 本来
就是整段可选，字段各自独立生效）。

**两种失败态的文案**（同步结果弹窗 `failed[].reason`，也是本切片唯一的用户可见变化）：

| 触发条件 | 现在的 reason | 本切片改为 |
| :--- | :--- | :--- |
| 声明大小超过配置的显式上限 | `对象大小 12884901888 超出上限 5368709120` | `对象 12.0 GiB 超出配置的同步上限 5.0 GiB` |
| 缓存配额放不下 | `上传缓存空间不足` | `对象 12.0 GiB 放不进上传缓存（剩余 3.5 GiB / 共 20.0 GiB），稍后重试或调大 upload_cache.max_bytes` |
| 远端声明大小与实际不符 | `对象实际大小超出声明值` | 不变 |

## 3. 接口

**没有新的 HTTP 接口，也没有响应形状变化。** `POST /api/v1/s3/sync/targets/{id}/run`
（[HTTP_API.md §17.8](../HTTP_API.md)）的 `failed[].reason` 是自由文本，本切片只改文案内容。

需要同步修订的文档：

- HTTP_API.md §17.8 里"单个对象上限固定 5 GiB（`internal/s3sync` 的默认值，不随 `config.json`
  的 `s3.max_object_bytes` 变化）"整段改写成新口径。
- DEPLOYMENT.md 在 S3 同步相关章节补一小节：拉取上限与上传缓存配额的关系、`sync_max_object_bytes`
  的写法、以及"要拉多大的对象就得配多大的缓存"这条运维结论。

## 4. 数据

**没有表结构变更**，`docs/SCHEMA.md` 不动。上限是配置值，不入库。

## 5. 实现

| 文件 | 改动 |
| :--- | :--- |
| `internal/config/config.go` | `S3Config` 新增 `SyncMaxObjectBytes ByteSize`（`json:"sync_max_object_bytes"`），0 即不设独立上限 |
| `internal/s3sync/s3sync.go` | 删掉 `defaultMaxObjectBytes = 5 << 30`；`resolve()` 不再把 0 兜底成默认值，原样透传；新增 `formatBytes` 供失败文案使用。顺带修正了 `MaxObjectBytes` 的注释——原注释写着上限对"上传到远端或从远端下载"双向生效，实际只在下载方向生效 |
| `internal/s3sync/run.go` | `downloadToLocal`：上限检查改为"配置了才查"；`Reserve` 失败的原因带上对象大小、缓存剩余和总量；`StageFile` 的 limit 从全局上限改成本次声明大小 |
| `internal/uploadcache/uploadcache.go` | 新增只读的 `Remaining()`，给失败文案提供剩余配额快照（注释写明它是瞬时值，不能替代 `Reserve` 做准入） |
| `cmd/zonevaultd/main.go` | 组装 `s3sync.Service` 时接上 `MaxObjectBytes: uint64(cfg.S3.SyncMaxObjectBytes)` |

`config.json` 本身不改：新键是可选的，缺省即不设独立上限，现有部署不需要动配置。

**测试**（此前这条路径零覆盖，`*_test.go` 里 `MaxObjectBytes` 零命中）：

- `internal/s3sync/objectsize_test.go` 三个用例：配置上限时超限对象计入 `failed` 且原因点名
  "超出配置的同步上限"、本地不落地任何东西；不配置上限时同一个对象正常拉取落地且大小一致；
  缓存配额放不下时原因点名缓存配额和总量。大小边界靠把上限/配额调小来制造，不真的搬几 GiB
  ——拉取路径是流式的，对绝对大小不敏感。
- 同文件的空对象用例：`StageFile` 的 limit 改成声明大小之后，空对象的 limit 就是 0，这是本次
  改动新引入的边界，而本包此前没有任何空对象同步用例。写这个用例时发现**假外部端点（也就是
  ZoneVault 自己的 `internal/s3api`）收不下 0 字节 PutObject**：`declaredObjectSize`
  （`internal/s3api/objects.go:58`）把 `r.ContentLength == 0` 当成"客户端没带 Content-Length"，
  返回 `400 InvalidArgument: Missing Content-Length`，而 Go 的 `http.Request` 用 `-1` 表示缺失、
  用 `0` 表示确实带了 `Content-Length: 0`。这是切片 26 遗留的独立缺陷，**不是本切片引入的，也
  不属于本切片范围**——真实外部 S3/MinIO 存得下空对象，拉取路径本身没问题。本用例因此用新增的
  `putRemoteFileDirect` 直接把空文件写进远端那套技术栈的文件树来预置，绕开 PutObject 协议入口。
  该缺陷按 AGENTS.md §4 应挂靠切片 26、走 `fix/` 分支单独修，已在交付说明里提请用户决定。
- `internal/config/config_test.go`：新键的单位后缀解析，以及"整段缺失"/"段里没这个键"都得到 0。

## 6. 验收标准

1. 不配置 `s3.sync_max_object_bytes` 时，一个大于 5 GiB、小于缓存配额的外部对象能被拉回本地，
   内容可下载且与外部一致。
2. 配置一个很小的上限（例如 `"1M"`）时，超限对象出现在同步结果弹窗的失败列表里，原因说明是
   "超出配置的同步上限"，其余对象正常同步。
3. 缓存配额放不下时，失败原因说明是缓存配额问题，并给出当前剩余/总量。
4. 推送方向行为不变（不受这个上限约束）。
5. AGENTS.md §7 门禁：`internal/s3sync` 包测试 → 全量 `make test` → `make build`。

## 7. 自验证记录（2026-09-20）

**已运行并通过的门禁**（AGENTS.md §7）：

| 检查 | 结果 |
| :--- | :--- |
| `internal/s3sync` 包测试 | 通过（142s），含本切片四个新用例 |
| `internal/config`、`internal/uploadcache`、`cmd/zonevaultd` 包测试 | 通过 |
| 全量 `make test` | 通过，全部包 `ok`，无跳过 |
| `make build` | 通过；前端产物字节不变（`internal/webui/dist` 无 diff） |
| `gofmt` | 本切片改动的文件全部已格式化 |

**没有做的验证（交付时如实说明）：**

- **没有真的同步过一个大于 5 GiB 的对象。** 测试里的"超限"是把上限/缓存配额调到比对象小来
  制造的——拉取路径是流式的（`GetObject` 的 `Body` 直接交给 `StageFile`），对绝对大小不敏感，
  但这不等于真的搬过几 GiB。验收标准 §6.1 要在真实环境补。
- **没有在真实环境跑过实例。** 2026-09-20 用户要求补全生产 `config.json` 缺少的配置参数，
  据此写入了 `s3.max_object_bytes: "5G"`（等于此前的隐含默认值，行为不变）和
  `s3.sync_max_object_bytes: 0`（本切片的缺省口径：不设独立上限）。随后用真实的
  `config.Load` 只读读过一遍这份配置，确认两个键分别解析为 `5368709120` 和 `0`——**这验证的
  是配置解析，不是端到端**：配置值经 `main.go` 传进 `s3sync.Service` 只有编译期和
  `cmd/zonevaultd` 包测试保证，没有起过实例走完一次真实同步。
- **本次开发没有操作任何真实 HM-SMR/ZBD 设备、生产配置、数据库正式业务表或活动服务**；
  测试连的是 `config.json` 配置的 MySQL，只建 `zvtest_` 前缀表。

