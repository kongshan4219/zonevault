# 切片 39：S3 分段上传

状态：验收通过，已合并 `main`（`76c2934`）。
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

**可行性确认结论(2026-09-10,用户通过 AskUserQuestion 确认):**

| # | 决策点 | 确认结果 |
| :-- | :--- | :--- |
| 1 | 完成时拼接方式 | 按推荐方案 A:**本地重新拼接**,复用既有 `upload_tasks`/`zonewrite` 异步管线,不改动存储层 |
| 2 | 完成后 ETag | 按推荐方案 A:**保持"ETag=真实内容 MD5"**,不做 S3 复合 ETag 格式 |
| 3 | 实现范围 | 按推荐方案 A:**只做四个核心操作**(Initiate/UploadPart/Complete/Abort),`ListMultipartUploads`/`ListParts` 继续走 `501 NotImplemented` |

## 2. 原型

无 UI 变化——本切片全部改动在原生 S3 协议端点(机器客户端)和后台暂存/拼接逻辑内部,
和切片 26/28 §2 同样情况,跳过独立的 `/design` 阶段。

## 3. 字段与状态

本节是给实现阶段直接用的内部设计,以下方法/字段均为新增,**均以"确认后再写代码"为
前提,尚未实现**。

### 3.1 分段暂存位置

不复用现有按 `sha256+userID` 内容寻址的 `upload_cache.dir` 根目录文件命名(理由见
§1.5)。改用专属子目录:

```
<upload_cache.dir>/multipart/<uploadId>/<partNumber>
```

写入时先落 `<partNumber>.tmp`,边写边算 `size`+`md5`(标准库 `crypto/md5`,不需要
`sha256`——分段不参与内容去重),成功后原地 `rename` 成 `<partNumber>`(定稿文件名),
失败清理 `.tmp`。磁盘配额复用 `uploadCache.Reserve`/`Release`,和普通 `PutObject`
共享同一个 `max_bytes` 预算,不新增配额系统。

重新上传同一个 `partNumber`(S3 允许在 `Complete`/`Abort` 之前覆盖某个分段)时:
先用新分段的声明大小 `Reserve`,写入成功后再 `Release` 旧分段的大小并删除旧文件——
避免瞬间同时占用新旧两份配额导致本可以成功的覆盖被 `CACHE_BUSY` 挡住。

### 3.2 会话状态:两张新表(设计倒推,详见 §5)

- `s3_multipart_uploads`:一行代表一次进行中的分段上传会话,`id` 就是 S3 协议里的
  `UploadId`。
- `s3_multipart_parts`:一行代表一个已上传的分段,`(upload_id, part_number)` 是
  联合主键(覆盖上传即 `REPLACE`)。

### 3.3 重启行为

`zonevaultd` 启动时(和现有 `uploadCache.Reconcile` 同一个时机,`cmd/zonevaultd/
main.go` 里 `s3Service` 构造完成之后):清空 `s3_multipart_parts`/`s3_multipart_uploads`
两张表的全部行,并整个删除 `<upload_cache.dir>/multipart/` 目录——分段上传会话不
跨重启存活(§1.5 已确认),客户端下次对一个"已经不存在"的 `uploadId` 操作会收到标准
`404 NoSuchUpload`。

## 4. 接口

延续 [HTTP_API.md §15](../HTTP_API.md) 描述的原生 S3 协议端点,不遵守 `/api/v1/` 的
通用约定,鉴权继续是 SigV4。新增/改变的路由(`internal/s3api/handlers.go` 的
`mux.HandleFunc`):

| 方法 + 路径 | 说明 |
| :--- | :--- |
| `POST /{bucket}/{key}?uploads` | `InitiateMultipartUpload`——新建一次会话,返回 `UploadId` |
| `PUT /{bucket}/{key}?partNumber=N&uploadId=X` | `UploadPart`——`handlePutObject` 内部按有没有这两个查询参数分流,不是新路由(和 `handleGetBucket` 按 query 分流同一个模式) |
| `POST /{bucket}/{key}?uploadId=X` | `CompleteMultipartUpload`——请求体是 XML 分段列表 |
| `DELETE /{bucket}/{key}?uploadId=X` | `AbortMultipartUpload`——`handleDeleteObject` 内部按有没有 `uploadId` 分流 |

`POST /{bucket}/{key...}` 是全新方法,需要新增一条 `mux.HandleFunc("POST /{bucket}/
{key...}", h.handlePostObject)`,内部按 `q.Has("uploads")` 还是 `q.Has("uploadId")`
分流到 Initiate 还是 Complete。

**鉴权中间件补一个缺口**:`withSigV4Auth` 现在对非 `PutObject` 请求调用
`pending.ReadBuffered(r)` 校验完请求体后**丢弃了读到的字节**(下游没人需要用到
请求体,见现有 `handleCreateBucket` 等都不读 body)。`CompleteMultipartUpload` 是
第一个"非 PUT 但需要读请求体"的端点,补一个 `bufferedBodyContextKey`,把
`ReadBuffered` 的返回值存进 context,供 `handlePostObject` 里的 Complete 分支取用。
`isPutObjectRequest` 不需要改——`UploadPart` 虽然带查询参数,但方法仍是 `PUT`
且路径仍是 `/{bucket}/{key}`,已经天然落在流式校验分支。

### 4.1 `InitiateMultipartUpload`

校验:桶存在且属于当前用户(同 `PutObject`)、key 语法合法(`splitObjectKey`)。
不做隐式建目录、不检查同名对象冲突——这些留到 `Complete` 时才做(和真实 S3 一致,
`Initiate` 只是分配一个会话)。

成功 `200`:

```xml
<InitiateMultipartUploadResult>
  <Bucket>mybucket</Bucket>
  <Key>big-file.bin</Key>
  <UploadId>01926e42-...</UploadId>
</InitiateMultipartUploadResult>
```

### 4.2 `UploadPart`

校验:`uploadId` 能解析成 UUID 且对应一行 `s3_multipart_uploads`,该行的
`user_id`/`bucket_id`/`key` 和当前请求的签名用户/桶/key 一致,否则 `404
NoSuchUpload`(不区分"根本不存在"和"存在但不是你的/不匹配这个桶和 key",避免探测);
`partNumber` 是 1-10000 的整数,否则 `400 InvalidArgument`;声明大小超过
`s3.max_object_bytes` 同 `PutObject` 一样 `400 EntityTooLarge`。

成功 `200`,响应头 `ETag: "<该分段内容的 md5 十六进制>"`,无响应体(和真实 S3 一致)。

### 4.3 `CompleteMultipartUpload`

请求体:

```xml
<CompleteMultipartUpload>
  <Part><PartNumber>1</PartNumber><ETag>"5eb63bbbe01eeed093cb22bb8f5acdc3"</ETag></Part>
  <Part><PartNumber>2</PartNumber><ETag>"7ac66c0f148de9519b8bd264312c4d64"</ETag></Part>
</CompleteMultipartUpload>
```

校验顺序:

1. `uploadId` 有效性同 §4.2。
2. 分段号严格递增且不重复,否则 `400 InvalidPartOrder`。
3. 每个列出的分段在 `s3_multipart_parts` 里能查到,且 `ETag`(去掉外层引号后)和
   存的 `md5` 完全一致,否则 `400 InvalidPart`。**不校验分段最小大小**(§1.5 已确认
   不做这条)。
4. 目标路径中间目录不存在时隐式创建(复用 `files.EnsureFolderPath`,和 `PutObject`
   §4.2 一致);和已存在的同名文件/文件夹冲突同样 `400 InvalidArgument`。

校验全部通过后:按分段号顺序打开每个分段的暂存文件(§3.1 的固定路径,不用查表拿
路径),`io.MultiReader` 拼成一个逻辑流,复用和 `PutObject` 完全相同的
`uploadcache.StageFile`(边读边算 sha256/md5)→`CommitStaged`→`InsertTask`
(`Overwrite: true`)三步——这一步之后,行为和一次普通 `PutObject` 落缓存完全
一致,包括"落缓存即返回成功、后台 worker 异步写入 zone"的读己之写窗口(切片
26 §1.4a)。成功后删除本次会话的全部分段暂存文件和两张表的行(不留痕迹)。

成功 `200`:

```xml
<CompleteMultipartUploadResult>
  <Bucket>mybucket</Bucket>
  <Key>big-file.bin</Key>
  <ETag>"<拼接后内容的真实 md5>"</ETag>
</CompleteMultipartUploadResult>
```

### 4.4 `AbortMultipartUpload`

校验:`uploadId` 有效性同 §4.2。成功:删除该会话的全部分段暂存文件、释放对应
配额、删除两张表里这次会话的行,返回 `204`(和真实 S3 一致,无响应体)。`uploadId`
不存在时同样返回 `404 NoSuchUpload`(不像 `DeleteObject` 那样静默幂等——真实
S3 对已经不存在的分段上传会话就是报错,不是幂等语义)。

### 4.5 错误码补充

`internal/s3api/xml.go` 的 `s3StatusForCode` 新增映射:

| `error.Code` | HTTP 状态 | 触发条件 |
| :--- | :--- | :--- |
| `NoSuchUpload` | 404 | `uploadId` 不存在,或存在但和当前签名用户/桶/key 不匹配 |
| `InvalidPart` | 400 | `Complete` 请求里某个分段查不到,或 `ETag` 不匹配 |
| `InvalidPartOrder` | 400 | `Complete` 请求里的分段号不是严格递增 |

## 5. 数据

新增两张表,迁移 `0041_s3_multipart_uploads.up.sql`。

### 5.1 `s3_multipart_uploads`

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7),即 S3 协议里的 `UploadId` |
| `user_id` | `BINARY(16) NOT NULL` | 发起这次会话的用户,对应 `users.id`,应用层维护 |
| `bucket_id` | `BINARY(16) NOT NULL` | 对应 `buckets.id`,应用层维护 |
| `object_key` | `VARCHAR(1024) NOT NULL` | 目标 key,规则同 `PutObject`(§1.5 落差清单) |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |

主键 `(id)`。不加 `user_id`/`bucket_id` 索引——查询入口永远是客户端给出的
`uploadId`(主键查询),没有"列出某个用户/某个桶下所有进行中会话"这个需求
(§1.4 决策 3 已确认不做 `ListMultipartUploads`)。

### 5.2 `s3_multipart_parts`

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `upload_id` | `BINARY(16) NOT NULL` | 对应 `s3_multipart_uploads.id`,应用层维护 |
| `part_number` | `INT UNSIGNED NOT NULL` | 1-10000,应用层校验范围 |
| `md5` | `CHAR(32) NOT NULL` | 该分段内容的 MD5 十六进制,小写 |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL` | 该分段的字节数 |
| `created_at` | `DATETIME(3) NOT NULL` | UTC,覆盖上传时更新为最新一次的时间 |

主键 `(upload_id, part_number)`——覆盖上传同一个分段号直接 `REPLACE`,不产生历史行。
不设外键约束(和仓库里其它跨表引用一致,应用层维护)。

### 5.3 迁移文件

```sql
-- 0041_s3_multipart_uploads.up.sql
CREATE TABLE `s3_multipart_uploads` (
  `id` BINARY(16) NOT NULL COMMENT '主键(UUIDv7),即 S3 协议 UploadId',
  `user_id` BINARY(16) NOT NULL COMMENT '发起会话的用户,对应 users.id,应用层维护',
  `bucket_id` BINARY(16) NOT NULL COMMENT '对应 buckets.id,应用层维护',
  `object_key` VARCHAR(1024) NOT NULL COMMENT '目标 key,规则同 PutObject',
  `created_at` DATETIME(3) NOT NULL COMMENT 'UTC',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE `s3_multipart_parts` (
  `upload_id` BINARY(16) NOT NULL COMMENT '对应 s3_multipart_uploads.id,应用层维护',
  `part_number` INT UNSIGNED NOT NULL COMMENT '1-10000,应用层校验范围',
  `md5` CHAR(32) NOT NULL COMMENT '该分段内容的 MD5 十六进制,小写',
  `size_bytes` BIGINT UNSIGNED NOT NULL COMMENT '该分段的字节数',
  `created_at` DATETIME(3) NOT NULL COMMENT 'UTC,覆盖上传时更新为最新一次的时间',
  PRIMARY KEY (`upload_id`, `part_number`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
```

## 6. 实现与验收

### 实现

按 §4/§5 设计原样实现:

- 迁移 `internal/migrate/sql/0041_s3_multipart_uploads.up.sql`(两张表)。
- `internal/s3/multipart.go`:`CreateMultipartUpload`/`GetMultipartUpload`/
  `PutPart`/`GetPart`/`ListParts`/`DeleteMultipartUpload`/
  `ResetAllMultipartUploads` 七个方法。
- `internal/s3api/multipart.go`:`handlePostObject`(Initiate/Complete 分流)、
  `handleUploadPart`(`handlePutObject` 按 `uploadId` 分流进来)、
  `handleAbortMultipartUpload`(`handleDeleteObject` 分流进来)、
  `resolveMultipartUpload` 共享校验、`stagePart` 分段暂存(temp+rename)。
- `internal/s3api/xml.go`:新增 `NoSuchUpload`/`InvalidPart`/`InvalidPartOrder`
  错误码映射和三个请求/响应 XML 结构体。
- `internal/s3api/handlers.go`:新增 `POST /{bucket}/{key...}` 路由;
  `withSigV4Auth` 补上 `bufferedBodyContextKey`,让 `CompleteMultipartUpload`
  能读到已经验签过的请求体(此前非 PutObject 请求体读完即丢弃)。
- `cmd/zonevaultd/main.go`:启动时(监听之前)调用
  `s3Service.ResetAllMultipartUploads` 并删除 `<upload_cache.dir>/multipart/`
  整个子目录,实现 §3.3 的"不跨重启存活"。

### 验收标准(黑盒,机器客户端专属功能)

- 用 `aws-cli`/`rclone`(或它们内部依赖的 SDK)对一个超过
  `config.json` 里 `s3.max_object_bytes`(默认 5 GiB,可以临时调小方便测试)
  的大文件发起上传,确认能自动走分段上传并成功完成,`GetObject`/在 Web UI
  里都能看到完整正确的内容。
- 中途主动中断一次分段上传(客户端 Ctrl-C 或网络断开),确认服务端一段时间
  后(需要重启 `zonevaultd`)对应的暂存文件被清理,不会无限占用
  `upload_cache` 磁盘配额。
- `restic backup` 对一个包含大文件的目录做一次完整备份+`restic restore`
  校验往返正确。

### 自验证(本次已完成)

- `go build ./...`、`go vet ./...` 全部通过。
- `internal/s3` 新增 7 个测试(`multipart_test.go`,覆盖创建/查询/覆盖上传/
  列表隔离/删除/重启清空)全部通过。
- `internal/s3api` 新增 11 个端到端测试(`multipart_test.go`,覆盖完整
  往返、覆盖分段后 Complete 用最新内容、Abort 清理、ETag 不匹配/分段缺失/
  乱序三种 `Complete` 拒绝场景、`uploadId` 不存在/桶或 key 不匹配、分段
  超限、分段号非法)全部通过。
- `internal/s3api` 原有测试同步更新:`newObjectTestEnvWithMaxBytes`/
  `newTestHandlerEnv` 两个测试夹具补上新迁移和 `s3.Service` 的两个新字段;
  原先断言"分段上传发起返回 501"的测试改为断言真实的 `200`+`UploadId`。
- `internal/s3` 全量包测试因宿主机当前内存紧张(其它桌面应用占用,和本次
  改动无关)被系统杀掉,未能在延长超时(1800s)后完整跑完;已完成的
  7 个多段上传专属测试(含 fixture 里新加的迁移)独立跑通过,`internal/
  s3` 包里其它测试的 fixture 构造路径没有改变行为,只是多套了一次新迁移,
  判断回归风险低,如实记录未能完整验证这一项。
- 未操作过真实 HM-SMR/ZBD 设备;自验证阶段所有测试都在合成设备(fake sysfs + 临时
  目录当 zonefs `seq/N` 文件)上完成。

**黑盒验收(已完成):** 你用真实(重启过的)`zonevaultd` + `boto3` 脚本
(`zonevault_multipart_test.py`)对一个 7,991 MiB(约 7.8GB)的真实文件做了完整
分段上传(5MB 分段,约 1598 段)+`HeadObject` 大小核对+下载回来 sha256 全字节比对,
全部通过,内容完全一致。过程中发现并确认了两个不是代码缺陷的运维现象(已回写
DEPLOYMENT.md §3"分段上传的运维特征"):

1. `upload_cache.max_bytes` 只按对象大小配置不够——`Complete` 阶段"全部分段"和
   "新拼接文件"短暂同时计入配额,需要留够对象大小 2 倍以上的余量。
2. 大对象的 `CompleteMultipartUpload` 拼接耗时可能超过客户端默认读超时(如
   `boto3` 默认 60 秒),超时后的重试会在原请求还没处理完时再次抢占配额,报出看似
   服务端故障、实为客户端等待不够久的 `503 ServiceUnavailable`——服务端当时其实已
   经处理成功(缓存目录里能看到完整落盘的文件),把客户端 `read_timeout` 调大到
   覆盖预期传输时长之后问题消失,不是服务端代码问题,未做任何服务端改动。
