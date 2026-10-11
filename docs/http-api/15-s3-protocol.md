# 15. S3 原生协议端点(独立监听器,非 `/api/v1/`)

切片 [25-s3-endpoint-and-buckets](../slices/25-s3-endpoint-and-buckets.md)(桶级操作、
只读对象列表)、[26-s3-object-read-write](../slices/26-s3-object-read-write.md)
(`PutObject`/`GetObject`/`HeadObject`/`DeleteObject`)和
[28-range-reads](../slices/28-range-reads.md)(`GetObject`/`HeadObject` 的 Range/条件
请求支持)。**这一节描述的端点不遵守第 1
节的通用约定**:不在 `/api/v1/` 之下,监听在 `config.json` 的 `s3.listen_addr` 配置的
独立端口上(不配置则完全不监听,见 DEPLOYMENT.md §3),请求/响应体是 S3 标准 XML 信封而
不是 JSON,鉴权是 AWS Signature Version 4(SigV4)而不是 `zv_session` Cookie。目标是让
`aws-cli`/`rclone`/备份软件/应用 SDK 等标准 S3 客户端可以直接读写 ZoneVault。

**架构**:一个桶绑定一个已存在的目录(14.5 节),桶内对象就是该目录下的 `files` 树节点
本身——同一份数据,S3 客户端传进来的文件在 Web UI 里直接可见,反之亦然。

**签名鉴权**:`Authorization` 头按 SigV4 解出 `access key id` → 查 14.1 节的密钥表拿
`user_id`+`secret_access_key` 明文 → 按标准算法重算签名并比对。支持三种请求体声明形态:
`UNSIGNED-PAYLOAD`、直接给出内容 sha256 哈希、`STREAMING-AWS4-HMAC-SHA256-PAYLOAD`
(aws-chunked 分块编码,逐块验签)。**验签失败一律返回 `403 SignatureDoesNotMatch`**,不
区分空认证头/密钥不存在/签名不匹配等具体原因。完全没有认证信息的请求按下方
“桶级匿名公开读”规则处理（切片 31），不再一律报签名错误。

请求头接收时，`X-Amz-Date` 与服务端时钟之差须在 **±15 分钟（含边界）** 内，
且 Credential scope 日期须完整等于其 UTC 日期；超过窗口仍返回 `403 SignatureDoesNotMatch`。
流式上传仅在验头时检查时间，传输过程中仍逐块验签，不因传输跨过窗口而拒绝。
签名规范 URI 使用 Go `URL.EscapedPath()`，保留有效 `RawPath` 的编码和路径段边界，
不再次解码 `%61`、`%2F`、`%25` 等字面 key 内容；非规范路径仍在 ServeMux 前按既有规则拒绝。
依据：[AWS S3 请求时效](https://docs.aws.amazon.com/AmazonS3/latest/developerguide/sig-v4-authenticating-requests.html)、
[规范请求与 URI](https://docs.aws.amazon.com/AmazonS3/latest/developerguide/sig-v4-header-based-auth.html)、
[Go URL.EscapedPath](https://pkg.go.dev/net/url#URL.EscapedPath)。

**只支持 `Authorization` 头签名，不支持预签名 URL（查询串签名）。** 带
`X-Amz-Algorithm`/`X-Amz-Credential`/`X-Amz-Signature`/`X-Amz-Expires` 等查询参数
（或旧式 `AWSAccessKeyId`/`Signature`/`Expires`）的请求一律返回
`403 SignatureDoesNotMatch`，`Message` 为 `Query authentication is not supported.`，
不会被降级当成匿名请求处理。这意味着 `aws s3 presign` 生成的链接、以及任何依赖预签名
分享单个对象的用法，对这个端点都不可用；要把单个对象公开出去，用
[31-s3-bucket-public-read](../slices/31-s3-bucket-public-read.md) 的桶级匿名公开读，或
§16 的分享链接。查询参数验签需要单独实现，切片 31 §1 已确认当时不做。

错误信封(S3 标准形状,状态码按 `Code` 决定):

```xml
<?xml version="1.0" encoding="UTF-8"?>
<Error><Code>NoSuchBucket</Code><Message>The specified bucket does not exist.</Message><Resource>/mybucket</Resource></Error>
```

| 方法 + 路径 | 说明 |
| :--- | :--- |
| `GET /` | `ListBuckets`——仅列当前签名用户自己的桶 |
| `PUT /{bucket}` | `CreateBucket`——在当前用户根目录下新建一个同名文件夹并绑定;已存在且是自己的桶视为幂等成功。`400 InvalidBucketName`/`409 BucketAlreadyExists` |
| `HEAD /{bucket}` | `HeadBucket`——存在性探测,仅限当前用户自己的桶,否则 `404`(无响应体) |
| `DELETE /{bucket}` | `DeleteBucket`——**遵守 S3 规范,桶必须为空才能删除**,非空返回 `409 BucketNotEmpty`。和 14.6 节的 Web 解绑是两条独立入口,互不影响;和 14.6 节一样在同一个事务里连带删除这个桶的 S3 同步目标及其基线(切片 50),响应不变 |
| `GET /{bucket}?list-type=2` | `ListObjectsV2`——支持 `prefix`/`delimiter`/`max-keys`/`continuation-token`/`start-after`,按 UTF-8 字节序排序,目录节点产生 `CommonPrefixes`。不带 `list-type` 参数时按同一逻辑处理 |
| `GET /{bucket}?location` | `GetBucketLocation`——固定返回空 region(本地部署没有区域概念) |
| `GET /{bucket}?versioning` | `GetBucketVersioning`——固定返回"未启用"的合法空文档 |
| `GET /{bucket}?acl` 等其它子资源 | `acl`/`cors`/`lifecycle`/`policy`/`tagging`/`notification`/`replication`/`encryption`/`website`/`logging`/`requestPayment`/`accelerate`/`uploads`/`versions` 等统一返回标准 `501 NotImplemented`,不静默返回 200 空文档 |
| `PUT /{bucket}/{key}` | `PutObject`——见下方"对象写入模型"。目标路径中间目录不存在时隐式创建;`key` 校验规则见 14.5 节(`a//b`、开头 `/`、单段超 255 字符 `400 InvalidArgument`;和已存在的同名文件/文件夹冲突同样 `400 InvalidArgument`) |
| `GET /{bucket}/{key}` | `GetObject`——下载对象内容,响应头带 `ETag`/`Content-Length`/`Last-Modified`/`Accept-Ranges`。目标不存在或是一个目录前缀返回 `404 NoSuchKey`;内容所在设备当前不可用返回 `503 ServiceUnavailable`。**支持标准 HTTP Range/条件请求**(切片 [28-range-reads](../slices/28-range-reads.md),单段/多段 Range、`If-Range` 等,详见 §7.5) |
| `HEAD /{bucket}/{key}` | `HeadObject`——同 `GetObject` 的错误/响应头语义,不返回响应体 |
| `DELETE /{bucket}/{key}` | `DeleteObject`——复用 Web UI 同一套回收站(`Files.Delete`),删除的对象可在 Web UI 里还原。目标 key 不存在按 S3 规范静默返回 `204`(天然幂等,不是 `404`) |
| `POST /{bucket}/{key}?uploads` | `InitiateMultipartUpload`(切片 39)——新建一次分段上传会话,返回 `UploadId`,详见下方"分段上传"小节 |
| `PUT /{bucket}/{key}?partNumber=N&uploadId=X` | `UploadPart`(切片 39)——上传一个分段,`handlePutObject` 按有没有这两个查询参数分流,不是独立路由,详见下方"分段上传"小节 |
| `POST /{bucket}/{key}?uploadId=X` | `CompleteMultipartUpload`(切片 39)——请求体是 XML 分段列表,按顺序拼接完成,详见下方"分段上传"小节 |
| `DELETE /{bucket}/{key}?uploadId=X` | `AbortMultipartUpload`(切片 39)——放弃一次进行中的分段上传,`handleDeleteObject` 按有没有 `uploadId` 分流,详见下方"分段上传"小节 |
| `GET /{bucket}?uploads`、`GET /{bucket}/{key}?uploadId=`(`ListMultipartUploads`/`ListParts`)及其它未识别的路径/方法组合 | 统一返回标准 `501 NotImplemented`(切片 39 §1.4 决策 3 已确认不做这两个只读列表接口) |

签名 `ListParts` 请求先完成认证与桶归属检查，再按 `uploadId` 参数是否存在返回
`501 NotImplemented`，不读取对象或分段。有效、未知、空值及裸 `?uploadId` 均如此；
不存在或不属于当前用户的桶仍返回 `404 NoSuchBucket`，认证失败保持原有错误优先级。
普通无 `uploadId` 的 GET、HEAD 及四个已支持的分段写操作保持不变。

**对象写入模型(`PutObject`,切片 26 §1.4 决策 1)**:请求体流式落本地上传缓存(边落盘边
算 `sha256`/`md5`)、插入 `upload_tasks` 队列任务(`overwrite=true`,见 SCHEMA.md §3.5)
后立即对客户端
返回 `200`+`ETag`,**不等待后台 worker 真正把字节写进 zone**——把"字节落进本地缓存"视为
S3 协议层面的写入成功。这意味着紧接着的 `GetObject`/`HeadObject`/`ListObjectsV2` 存在一个
短暂(通常 1-2 秒,理论上在队列积压时无上界)的读己之写不一致窗口:写完之后立刻读可能还看
不到刚写的内容。这是已知的、明确记录的权衡(复用既有异步队列,不新增同步写入路径),不是
bug;`aws-cli`/`rclone` 等同步/备份场景的典型使用方式不依赖立即读到刚写的内容。同一个窗口
里对刚 `PUT`、还没落地的 key 发 `DeleteObject`,会按上表的幂等规则静默返回 `204` 而实际删
不到任何东西(那一刻这个 key 还解析不到对象),该对象随后照常落地并留在桶里——"上传后立刻
删除"这种用法要等对象可见(`HeadObject` 返回 `200`)之后再删。PUT 覆盖一
个已存在的 key 时,被覆盖的旧内容不进回收站,直接变成孤儿内容交给既有 GC 机制回收。

`ListObjectsV2`/`PutObject`/`GetObject`/`HeadObject` 的 `ETag` 都是内容的 MD5(小写十六
进制,双引号包裹,`zone_contents.md5` 列,切片 25 §2.1 遗留的空 ETag 缺口已在切片 26 补
上);升级前已存在的历史内容没有 md5,`ListObjectsV2` 输出空字符串 `""` 作为 `ETag`,
`GetObject`/`HeadObject` 则不带 `ETag` 响应头(不是带空字符串)。

- [分段上传(切片 39)](15-s3-protocol/01.md)
- [桶级匿名公开读（切片 31）](15-s3-protocol/02.md)

[返回 HTTP API 目录](../HTTP_API.md)
