# 切片 39：S3 分段上传

状态：验收通过，已合并 `main`。

S3 分段暂存在磁盘，完成时拼接成一个对象后交给既有写入流程。

## 0. 背景

分段 API 让大对象按段重试，复用对象缓存和最终写入路径。

## 1. 设计依据

### 1.1–1.3 范围

单次 PUT 与单段上限继续由 `s3.max_object_bytes` 控制，完整分段对象可以超过该值；
不能仅调大 PUT 上限来替代客户端的分段协议。

### 1.4 设计选择

| 决策 | 当前选择与理由 |
| :--- | :--- |
| 完成方式 | 本地重新拼接，再走既有内容写入；避免为此重做原生内容布局与 GC |
| ETag | 完整对象真实 MD5，与 Web/S3 去重内容的现有口径一致；不使用复合 ETag |
| 接口范围 | 创建、上传段、完成、终止四个核心操作；不实现 ListParts/ListMultipartUploads |

### 1.5 行为边界

同 uploadId + partNumber 可覆盖重传；不校验最小分段尺寸，允许空段。
完成时按客户端提交的段号和 ETag 检查并拼接。重启丢弃未完成分段会话，客户端须重传。
配额包含各段和拼接文件的短暂双份占用，运行要求见[分段运维](../deployment/s3.md)。

## 2. 原型

不新增独立原型；沿用相关页面。设计产物与维护约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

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
先用新分段的声明大小 `Reserve`，流式读取也以该声明值为上限；新文件原子替换成功后，
按旧物理文件大小释放旧占用。替换期间需要容纳新旧两份字节，失败不提前释放旧文件。

同一会话的 UploadPart、Complete、Abort 在查询会话前取得同一互斥锁，覆盖文件、元数据
和配额核销。Complete 入队后清理所有分段（包括完成列表未引用的段），Abort 使用相同
清理逻辑；只对实际删除成功的物理字节释放配额。重复清理不再次释放，删除失败保留剩余
占用和会话，便于 Abort 重试；完成对象已入队时，清理失败记日志而不撤回成功结果。
拼接暂存文件在提交失败时随请求清理。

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

当前接口契约：[15. S3 原生协议端点(独立监听器,非 `/api/v1/`)](../http-api/15-s3-protocol.md)。

原章节编号对应的内容统一在以上契约中维护：

- §4.1：`InitiateMultipartUpload`
- §4.2：`UploadPart`
- §4.3：`CompleteMultipartUpload`
- §4.4：`AbortMultipartUpload`
- §4.5：错误码补充

## 5. 数据

当前表结构：[`s3_multipart_uploads`](../schema/s3_multipart_uploads.md)、[`s3_multipart_parts`](../schema/s3_multipart_parts.md)。迁移约定见[结构变更](../schema/changes.md)。

原章节编号对应的内容统一在以上契约中维护：

- §5.1：`s3_multipart_uploads`
- §5.2：`s3_multipart_parts`
- §5.3：迁移文件

## 6. 维护约束与验证边界

完成分段上传时，全部分段与拼接文件会短暂同时计入缓存配额，通常须留对象大小两倍以上余量；客户端读超时须覆盖拼接时长，见[部署说明](../deployment/s3.md)。

回归使用合成 zone、独立 SQLite 和本地 Handler，覆盖完成后 worker 消费、未引用段、
失败重试、取消、重复终止、重启和 UploadPart/Abort 交错；不代表真实硬件验收。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
