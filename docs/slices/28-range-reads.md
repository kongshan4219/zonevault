# 切片 28：Range 部分读取

状态：原切片验收通过，已合并 `main`；存储安全修复已完成模拟回归与本机真机 AI 黑盒复验，用户已接受本轮验证结果并批准合并。

Web 和 S3 内容读取支持 HTTP Range，跨 zone 的内容使用可 Seek 的分段读取器。

## 0. 背景

统一内容读取器，交给 `net/http.ServeContent` 处理 Range 与条件请求。


## 1. 设计依据

- 不重新实现 HTTP Range 解析；单段、后缀、多段和条件请求由标准库处理。
- 分段读取器将多个 zone 段组成一个可 Seek 的逻辑文件，定位后只读取请求区间。
- 多段响应使用标准 multipart/byteranges；读错误仍须遵守 HTTP 已发送头后无法改写状态的边界。
- S3 416 转 XML `InvalidRange`，Web/分享 416 保留标准库纯文本；当前条件请求见[切片 52](52-web-download-etag.md)。

### 1.3 分段读取

逻辑偏移按分段顺序映射到 zone 文件，读取范围不包含对齐填充。
物理 EOF 早于当前段声明末尾时返回 `io.ErrUnexpectedEOF`，不能反复打开同一位置。
`NewSegmentReaderContext` 在读取/Seek 前检查取消并关闭当前段；不承诺中断已进入内核的文件读取。
保留原构造器兼容后台上下文，`Close` 后不能重新打开文件。

### 1.4 HTTP Range

由 ServeContent 解析请求，S3 的 416 转换见 §8。

### 1.5 HEAD 与条件请求

HEAD 不写响应体；条件请求的当前 ETag 规则见[切片 52](52-web-download-etag.md)。

## 2. 原型

不新增独立原型；沿用相关页面。设计产物与维护约定见[原型说明](../prototypes/README.md)。


## 3. 字段与状态

### 3.1 读取器

`SegmentReader` 实现 `io.ReadSeeker` 与 `io.Closer`，保留 `WriteContent` 作为整份读出辅助函数。

### 3.2 区间与资源

Seek 依据逻辑偏移选择段；跨段顺序读取不能夹带 zone 对齐填充字节。释放读取器时关闭已打开资源。
Web 下载、预览与分享从定位前获取 `AcquireContentRead`，持有到 `ServeContent` 返回并关闭读取器。
锁顺序为内容保护 → 内容定位/文件树访问；不能持有文件树锁或全局写锁等待内容保护。GC 先取独占保护再取写锁。
同步 `uploadToRemote` 同样在定位前取得共享保护，上传完成、失败或取消后关闭读取器并释放保护。
S3 签名 GET/HEAD 与公共 GET/HEAD 也在定位前取得保护，覆盖 `serveObjectContent` 全程并使用带 context 的读取器。
生产读取入口均遵守同一契约；`WriteContentContext` 等低层工具不自行重入保护，调用方必须保证生命周期。

| 生产入口 | 定位与读取保护 |
| :--- | :--- |
| Web 下载/预览 `handleDownloadFile` | 共享保护覆盖定位、Range/条件响应和 Reader 关闭 |
| 分享 `writeSharedFileContent` | 同上 |
| S3 签名 `handleGetObject` / `handleHeadObject` | 共享保护覆盖定位与 `serveObjectContent` |
| S3 公共 `handlePublicObject` | GET/HEAD 共用共享保护与 context Reader |
| 同步 `uploadToRemote` | 共享保护覆盖定位及整个 SDK 上传调用，完成/失败/取消后释放 |
| archive `checkArchiveContent` / `writeArchiveEntry` | 检查与每个文件读取分别持有共享保护，读取时重新定位 |
| 深 GC `migrateOneSegment` | 已在 GC 独占保护和全局写锁内，不重入共享保护 |

`WriteContent` 仅保留为兼容工具，当前没有生产调用者；上传 `writeAndVerify` 读取上传缓存，并非物理 zone 内容。

### 3.3 HTTP 响应

Web 和 S3 均先确定内容长度、类型与校验器再交给 ServeContent；HEAD 不写响应体。


## 4. 接口

当前接口契约：[7. 文件管理接口(`/api/v1/files/*`)](../http-api/07-files.md)、[15. S3 原生协议端点(独立监听器,非 `/api/v1/`)](../http-api/15-s3-protocol.md)。


## 5. 数据

当前表结构：[`zone_contents`](../schema/zone_contents.md)、[`zone_content_segments`](../schema/zone_content_segments.md)。迁移约定见[结构变更](../schema/changes.md)。


## 6. 验收标准

覆盖单段/开放式/后缀/多段、跨 zone 边界、空文件、越界、If-Range、HEAD 和无条件全量读取。
新增合成回归覆盖提前 EOF、读取间取消、Web/分享/S3 定位后暂停、同步上传暂停、GC 等待与释放、源迁移及源复用负对照。
2026-10-15 的[本机真机 AI 黑盒复验](17-deep-gc.md#56-回归)使用当前构建产物，通过真实 Web 下载接口暂停 TCP
接收，确认深 GC 等待读取结束后才迁移并 Reset 源 zone；非对齐起止位置的 66,060,258 字节
Range 响应的字节数及 SHA-256 均一致，迁移后完整内容再次校验通过；并发发起的第二次 GC
返回 `409 GC_ALREADY_RUNNING`，客户端主动断开后 GC 也能继续完成。
本轮真机验证覆盖 Web 下载入口；分享、S3 与同步读取入口的精确暂停及错误注入仍由合成回归
证明，不据此宣称对应入口已完成真机专项或用户黑盒验收。
具体状态、响应头与错误体以当前接口契约为准。


## 7. 维护约束与验证边界

- `SegmentReader` 提供 Seek/部分读取，`WriteContent` 保留给整份读回等调用，两者并存。
- S3 带 Range 的请求通过 `rangeErrorWriter` 仅转换 `416` 为 XML `InvalidRange`，保留 `Content-Range`；HEAD 不写正文，其它状态原样透传。
- Web 下载和分享的 `416` 仍由标准库提供纯文本；ETag 当前由[切片 52](52-web-download-etag.md)定义。
- S3 和 Web 的协议脚本黑盒验收已通过；真实播放器拖动尚无对应客户端验证。
  客户端验证范围见[开发指南](../development.md#测试)。

## 8. S3 越界错误

仅对带 Range 的请求包 `rangeErrorWriter`；416 转为 XML `InvalidRange`，保留
`Content-Range`，HEAD 不写正文。其它状态直接透传，Web 下载/分享仍用标准库纯文本错误。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
