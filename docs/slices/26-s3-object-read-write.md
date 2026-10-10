# 切片 26：S3 对象读写

状态：验收通过，已合并 `main`。

S3 对象读写与 Web 文件树共用内容存储，写入成功响应后存在异步落地窗口。

## 0. 背景

S3 对象接口与 Web 共用文件树、上传缓存、写入 worker 和内容账本。


## 1. 设计依据

- 写入采用流式验签与暂存，接受后异步落地，保留当前客户端可见窗口；不承诺 PUT 返回即可立即读到。
- 覆盖同名对象替换文件内容引用，旧内容不另进回收站，由既有 GC 引用判断回收；显式删除使用回收站。
- key 映射到目录树路径，不能在文件下建子项或把文件写到目录同名位置。
- S3 `max_object_bytes` 默认 5 GiB，限制单次 PUT 与单个分段；完整分段对象可更大。
- MD5 用于 ETag，SHA256 与大小用于内容去重，二者不能混用。
- 仅支持 Authorization 头 SigV4，查询签名/预签名 URL 不支持；匿名访问用桶公开读或分享链接。

分段上传见[切片 39](39-s3-multipart-upload.md)，大对象同步拉取见[切片 51](51-sync-large-object-pull.md)。

### 1.4 写入模型与上限

接受写入后异步提交；单次 PUT/分段上限、长度要求见[S3 协议](../http-api/15-s3-protocol.md)。

### 1.5 内容语义

MD5 用于 ETag，SHA256 + 大小用于去重；覆盖/删除与路径冲突见当前协议，持久化说明见 §3.5。

## 2. 原型

不新增独立原型；沿用相关页面。设计产物与维护约定见[原型说明](../prototypes/README.md)。


## 3. 字段与状态

### 3.1 文件路径与覆盖

复用 `FindChild`、`EnsureFolderPath`、`PutFile`；对象 key 受节点名、路径冲突和所有者隔离约束。

### 3.2 缓存

流式暂存同时计算 SHA256 与 MD5，任务通过 `Overwrite` 指示覆盖语义。

### 3.3 后台发布

worker 按任务选择 `CreateFile` 或 `PutFile`。空内容写零段账本，不访问 zone。

### 3.4 验签

先验证头，再流式核对 payload；非规范路径的检查须早于 ServeMux 重定向，避免签名失效。
签名使用 `URL.EscapedPath()` 保留有效 `RawPath`，不能再次解码 `URL.Path`，否则字面 `%61.txt`
会与 `a.txt` 混淆。标准 SDK 签名与 Handler 共用同一有效转义路径；具体协议及官方来源见
[签名鉴权](../http-api/15-s3-protocol.md)。

路径回归矩阵覆盖普通、中文、空格、裸百分号、`%61`/`%2F`/`%25`、加号及子目录，核对 SDK
验签、ServeMux 的 bucket/key、PUT 后实际节点及 GET/HEAD/DELETE 往返；变更 key 或有效
RawPath 后原签名必须失败。非规范路径继续提前拒绝，已有跨所有者隔离测试保持有效。

### 3.5 MD5 持久化

只有 `zone_contents.md5` 持久化 MD5；worker 在已有读回校验链路中计算，无额外 I/O，
不需要跨进程保存 `upload_tasks.md5`。历史内容缺 MD5 时不伪造 ETag。


## 4. 接口

当前接口契约：[15. S3 原生协议端点(独立监听器,非 `/api/v1/`)](../http-api/15-s3-protocol.md)。

原章节编号对应的内容统一在以上契约中维护：

- §4.1：原生 S3 协议：新增对象级路由
- §4.2：`PUT /{bucket}/{key}`（PutObject）
- §4.3：`GET /{bucket}/{key}`（GetObject）
- §4.4：`HEAD /{bucket}/{key}`（HeadObject）
- §4.5：`DELETE /{bucket}/{key}`（DeleteObject）


## 5. 数据

当前表结构：[`upload_tasks`](../schema/upload_tasks.md)、[`zone_contents`](../schema/zone_contents.md)。迁移约定见[结构变更](../schema/changes.md)。

原章节编号对应的内容统一在以上契约中维护：

- §5.1：`upload_tasks` 新增列：`overwrite`
- §5.2：`zone_contents` 新增列：`md5`
- §5.3：`config.json`：`s3` 小节新增 `max_object_bytes`
- §5.4：`docs/SCHEMA.md`/`docs/HTTP_API.md` 影响预告


## 6. 验收标准

回归覆盖签名、payload 形式、空对象、缺失长度、覆盖、路径冲突、异步可见性及 Get/Head/List 的内容与 ETag 一致性。


## 7. 维护约束与验证边界

- MD5 在暂存时计算以回复 S3，在 worker 读取缓存校验时再独立计算并持久化；没有 `upload_tasks.md5` 列。
- `ListObjectsV2` 仅读内容 MD5 元数据，不为取 ETag 解析设备与分段，避免设备暂不可用拖垮列表。
- 非规范路径在 `ServeMux` 重定向之前返回 XML `InvalidArgument`，避免重定向使 SigV4 失效。
- `ContentLength == 0` 是已声明空对象，`-1` 才是缺失长度；空对象与空分段均支持。
- 上传后立即删除可能遇到尚未发布的对象；先等 `HeadObject` 成功，再依赖删除结果。

## 8. 空对象与长度语义

Go 请求的 `ContentLength == 0` 表示已声明空对象，`-1` 才表示没有声明长度；缺失且无解码长度
仍拒绝。PUT 与 UploadPart 共用判定，空分段完成后也是合法空对象；回归覆盖 SDK 空对象同步。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
