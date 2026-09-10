# 切片 39：S3 分段上传

状态：可行性待确认。
分支：`feature/slice-39-s3-multipart-upload`。

## 0. 背景

切片 [25-s3-endpoint-and-buckets.md §0](25-s3-endpoint-and-buckets.md) 定下的三刀计划
里,分段上传一直是"切片 27(后续)",但一直没有真正排上。当前状态([26-s3-object-read-write.md
§1.4 决策 2](26-s3-object-read-write.md))：单次 `PutObject` 超过 `config.json` 的
`s3.max_object_bytes`(默认 5 GiB)直接 `400 EntityTooLarge`,没有任何分段兜底——
`restic`/`rclone` 一类依赖分段上传的工具传大文件会失败,这是它们真正需要这个协议动作的
场景,不是可选优化。

## 1. 可行性

### 1.1 解决的问题

机器客户端往 ZoneVault 传一个超过单次 `PutObject` 大小上限的大文件时,能够正常完成,
而不是直接报错。这是[原有三刀计划](25-s3-endpoint-and-buckets.md#0-背景)里明确规划、
但一直没有实现的最后一块。

### 1.2 项目边界

延续切片 25/26 已确认的边界:Go + MySQL 不变,不新增管理页面(这是原生 S3 协议端点
`internal/s3api` 的协议动作,和切片 14/15 的 S3 密钥/桶管理是两回事),不引入新运行时
依赖——继续手写 S3 XML(`encoding/xml`),不引入 `aws-sdk-go`/`minio-go`/`gofakes3`。
切片 36/37 新增的 `aws-sdk-go-v2` 依赖是 ZoneVault 作为**客户端**去同步外部 S3 端点
时用的,和这里 ZoneVault 作为**服务端**接收原生 S3 协议请求是两个完全不同的角色,互不
影响,不能拿来复用。

### 1.3 现状盘点:为什么不能简单地把 PutObject 的上限调大

调大 `max_object_bytes` 只是把问题往后推,不解决根本限制:

1. `handlePutObject`(`internal/s3api/objects.go`)整个请求体是**一次性**流式落盘,落盘
   完成、`CommitStaged`+`InsertTask` 都成功之后才返回 `200`。这意味着一次网络中断/超时
   要整个文件重传,大文件在不稳定网络下几乎传不完——这正是 S3 协议原生设计分段上传要
   解决的问题:允许把一个大对象拆成多个可以独立重试的部分,而不是"全有或全无"。
2. `SigV4` 的 `aws-chunked` 逐块验签、`uploadcache.StageFile` 的流式落盘本身没有大小
   硬伤,真正的限制是协议语义,不是实现能力——单次 HTTP 请求天然不适合承载一个允许
   断点续传的大文件。

### 1.4 关键决策

#### 决策 1:完成时如何拼接分段——本地重新拼接 vs 存储层原生多段

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| **A(推荐). 本地重新拼接** | 每个分段(`UploadPart`)先各自流式落到 `upload_cache.dir` 下的一个专属暂存区(不复用现有按 `sha256+userID` 内容寻址的那套去重机制,理由见 §1.6);`CompleteMultipartUpload` 时按分段序号顺序打开这些暂存文件,用 `io.MultiReader` 拼成一个逻辑流,复用和普通 `PutObject` 完全相同的 `uploadcache.StageFile`(边读边算 sha256/md5)→`CommitStaged`→`InsertTask` 三步,交给既有的 `upload_tasks`/`zonewrite` 异步管线写入 zone | 不碰 `internal/zonewrite`/`zone_contents` 的存储模型(自切片 10 起稳定至今),复用 100% 既有的写入/去重/GC 基础设施;代价是完成时需要把已经落过一次盘的分段字节再读一遍、写一遍(本地磁盘 I/O 翻倍),完成前那些分段在磁盘上会短暂重复占用空间(分段本身 + 最终拼接文件同时存在,直到分段清理) |
| B. 存储层原生多段(免拷贝) | `zone_contents`/`zonewrite.SegmentReader` 改造成支持"一个内容由多个独立分段写入的 zone 区间组成",分段各自直接写入真实 zone,`Complete` 时只做元数据编排(记录分段顺序),不重新拷贝字节 | 真正贴近 S3 分段上传"避免重传已完成部分"的设计初衷,且没有本地磁盘 I/O 翻倍的代价;但要改动 `internal/zonewrite` 的核心内容寻址模型(`ContentLocation`/`SegmentReader`),影响 `GetObject`/`Range` 读取(切片 28)、深浅 GC 引用计数、S3 同步(切片 36/37)等所有依赖"一个 content_id 对应一段连续字节"这个既有假设的下游代码,改动面和回归风险都大得多，且当前"支撑大文件/restic 一类备份软件能传成功"这个目标方案 A 已经能满足，方案 B 的免拷贝收益在 ZoneVault 现在的使用规模下不是当务之急 |

**推荐方案 A**。理由:目标是"让大文件能传成功、支持断点续传式重试",不是"极致的存储
效率"，方案 A 用可控的本地磁盘 I/O 代价换取了对核心存储模型零改动，风险和实现量都小
一个数量级，后续如果真的需要免拷贝再单独评估方案 B。

#### 决策 2:完成后对象的 ETag——保持"ETag=真实内容 MD5" vs 严格 S3 复合 ETag 格式

真实 S3 规范里,分段上传完成后的对象 `ETag` **不是**内容的 MD5,而是一个特殊复合值
(`各分段 MD5 拼接后的整体 MD5` + `-分段数`,如 `"9b2cf535...328-3"`),用来让客户端
识别"这是一个分段上传的对象"。ZoneVault 现在 `GetObject`/`HeadObject`/`ListObjectsV2`/
`PutObject` 的 `ETag` 全部是 `zone_contents.md5`——内容的真实 MD5(切片 26 §1.5)。

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| **A(推荐). 保持"ETag=真实内容 MD5"** | `CompleteMultipartUpload` 完成后,这个对象后续所有接口(`GetObject`/`HeadObject`/`ListObjectsV2`,以及 `CompleteMultipartUpload` 自己的响应)返回的 `ETag` 都是拼接后内容的真实 MD5,和非分段上传的对象完全一致的语义,不单独区分 | 和真实 S3 的复合 ETag 格式不一致——极少数依赖"ETag 格式能识别分段上传痕迹"的工具(目前已知没有,`aws-cli`/`rclone`/`restic` 都把 ETag 当不透明字符串比较,不解析格式)可能受影响;换来的是 ZoneVault 自己内部"ETag 就是内容真实 MD5"这条不变式在所有对象上保持一致,不需要在 `zone_contents` 表或 `GetObject`/`HeadObject` 代码里区分"这个对象是不是分段上传来的"这个额外维度 |
| B. 严格复合 ETag(`md5-N`) | 分段上传完成的对象单独存一个"复合 ETag"字符串(不是真实内容 MD5),后续 `GetObject`/`HeadObject`/`ListObjectsV2` 对这个对象返回这个复合值 | 和真实 S3 行为完全一致;代价是需要新增一列区分"这个对象的 ETag 是真实 MD5 还是复合值",`GetObject`/`HeadObject`/`ListObjectsV2` 都要多判断一次,且复合 ETag 不再是内容的真实校验和,任何以后想拿 `zone_contents.md5` 做内容校验的场景都要绕开这批对象 |

**推荐方案 A**。理由:复合 ETag 只是 S3 内部实现细节的外泄,不是客户端功能依赖点;保持
"ETag=真实内容 MD5"这一条贯穿全系统的不变式,换来的一致性收益大于严格协议兼容的收益。

#### 决策 3:本次范围——只做四个核心操作,还是连查询类操作一起做

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| **A(推荐). 只做 `InitiateMultipartUpload`/`UploadPart`/`CompleteMultipartUpload`/`AbortMultipartUpload`** | `ListMultipartUploads`(`GET /{bucket}?uploads`)、`ListParts`(`GET /{bucket}/{key}?uploadId=`)本次不做,继续走 `handleUnsupported` 返回标准 `501 NotImplemented` | `aws-cli cp`/`rclone copy`/`restic backup` 的常规大文件上传流程只依赖这四个核心动作完成一次分段上传;两个列表接口主要用于"扫描/清理僵死的分段上传会话"这类运维场景,本切片不覆�行 |
| B. 六个操作一起做 | 额外实现两个只读列表接口 | 覆盖更完整,但当前没有已知客户端场景需要它们,增加的实现量和测试面换不来明确的用户价值 |

**推荐方案 A**。

### 1.5 非分歧事项(延续既定方向或工程细节,供你知情)

- **分段大小上限**:复用现有 `config.json` 的 `s3.max_object_bytes`(默认 5 GiB)作为
  单个分段的大小上限——一个分段从存储引擎角度就是一次普通的流式落盘,和非分段 `PutObject`
  是同一件事,不需要新配置项。**分段上传对象的总大小不受这个值限制**(这正是分段上传
  存在的意义),真正的上限是 S3 协议本身的硬限制(单次上传最多 10000 个分段)和
  `upload_cache.max_bytes` 的磁盘配额背压(配额不够时现有的 `Reserve`/`CACHE_BUSY`
  机制自然拦下,不需要为分段上传单独设计限流)。
- **分段最小大小**:真实 S3 要求除最后一个分段外,每个分段 ≥ 5 MiB(为了 S3 自己的内部
  存储效率)。ZoneVault 的落地方式(决策 1 方案 A)不存在这个内部效率问题,本切片
  **不做这条校验**,客户端传多小的分段都接受,减少不必要的错误面。
- **重启行为**:分段上传会话(已上传但还没 `Complete`/`Abort` 的分段)**不跨重启存活**,
  和现有"重启回滚残留的 `pending` zone_contents 行"(DEPLOYMENT.md §2.2)同一个哲学——
  `zonevaultd` 启动时清空所有未完成的分段上传元数据和对应暂存文件,客户端下次操作这个
  `UploadId` 会收到标准 `404 NoSuchUpload`,真实 S3 客户端对这个错误的标准应对就是重新
  发起一次 `InitiateMultipartUpload`。
- **分段暂存位置**:不复用现有按 `sha256+userID` 内容寻址的去重缓存文件命名——如果直接
  复用,一个分段的内容如果恰好和另一个正在被处理的普通 `PutObject` 任务字节完全相同,
  现有 `zonewrite.cleanupTask` 的"处理完就删缓存文件"逻辑(`internal/zonewrite/
  zonewrite.go` 的 `cleanupTask`)不知道这个 `s3_multipart_parts` 表的存在,可能会把
  还在用的分段文件删掉。改成分段专属的暂存路径(`upload_cache.dir` 下单独的子目录,按
  `uploadId`/`partNumber` 命名,不参与内容去重),从根上避免这个耦合,代价是分段之间/
  分段与普通上传之间不做跨对象去重——可接受,分段上传场景本来就不是去重敏感场景。
  磁盘配额仍然复用现有的 `Reserve`/`Release` 机制统一记账,不新增一套配额系统。

### 1.6 结论

等你确认下面三个决策后进入接口/数据设计(§3-§5);本切片是纯协议动作,没有 UI 变化,
跳过独立的 `/design` 原型阶段(和切片 26/28 §2 同样情况)。
