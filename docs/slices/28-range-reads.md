# 切片 28：Range 部分读取

状态：验收通过，Web 下载一侧的黑盒验证已于 2026-09-20 补齐（§9）；同日的 S3 `416` XML 错误信封修复（§8）验收通过，已合并 `main`（`1a08b98`）。
§9 记录的"Web 下载不下发 `ETag`、实体标签条件头因此退化"这条事实已被[切片 52](52-web-download-etag.md)
推翻：Web 下载与分享链接现在都下发 `ETag`，只有升级前写入的历史内容（`md5` 为 NULL）仍按 §9 的方式退化。

分支：`feature/slice-28-range-reads`。

## 0. 背景

[26-s3-object-read-write.md §1.6](26-s3-object-read-write.md) 明确把 HTTP Range 列为"本轮
不做"（决策 4：只支持完整下载）。现在要补上——范围覆盖两个下载入口：S3 `GetObject`
（`internal/s3api`）和 Web/HTTP API 的 `GET /api/v1/files/{id}/content`
（`internal/httpapi`）。这两个入口目前都调用同一套
`internal/zonewrite.ResolveContent` + `zonewrite.WriteContent`，本切片在这一层加一个"按
全局字节区间裁剪分段列表"的能力，两个入口各自解析请求头、复用同一份底层实现。

**注意编号**：`docs/slices/25-s3-endpoint-and-buckets.md`/`26-s3-object-read-write.md` 和
`internal/s3api` 的多处代码注释已经把"切片 27"预留给分段上传（multipart upload），本切片
不占用那个编号，顺延为 28。

## 1. 可行性

### 1.1 解决的问题

- `rclone mount`（FUSE 挂载）等随机读场景需要 Range 才能工作，不然每次 seek 都要重新拉
  整个文件。
- `restic` 等备份工具按段读取大的 pack 文件做增量恢复。
- 大文件下载中断后，`curl -C -`/`aws s3 cp`（断点续传）/浏览器自身的续传都依赖 Range。
- 不支持 Range 时这些场景要么完全不可用，要么退化成每次全量传输。

### 1.2 项目边界

纯粹是两个既有只读下载接口的能力补齐：不新增网络依赖、不新增数据库表，也不改变现有的
写入模型（切片 26 §1.4 决策 1 的异步落缓存模型不受影响，Range 只作用于已经提交到 zone
的内容）。符合第 1 节项目边界。

### 1.3 技术方案：`internal/zonewrite` 新增一个 `io.ReadSeeker` 适配器，交给 `net/http.ServeContent`

`ContentLocation.Segments` 已经是一份按 `segment_order` 排好序的 `zone`/`offset`/`length`
列表，底层 `internal/storage.ZoneFS.OpenSection(zone, offset, length)` 本来就支持任意偏移
读取——**存储层不用改**。新增一个类型（暂定 `SegmentReader`，实现 `io.ReadSeeker` +
`io.Closer`），把"全局字节偏移"翻译成"第几个分段 + 段内偏移"：`Seek` 只做偏移量计算和
边界检查，`Read` 按当前偏移定位到对应分段、按需打开/复用 `storage.OpenSection` 返回的
`io.ReadCloser`，跨分段边界时自动切到下一段。两个下载入口（`GetObject`/`HeadObject`/
`handleDownloadFile`）都改成：先按现有逻辑拿到 `loc ContentLocation`，用它构造一个
`SegmentReader`，设置好 `Content-Type`/`ETag` 响应头后，调用
`http.ServeContent(w, r, "", node.ModifiedAt, segReader)` 交给标准库处理 Range/条件请求/
`206`/`416`——不用自己解析 `Range` 头，也不用自己判断分段怎么裁剪着写出去（详见 §1.4a）。

两个下载入口除了"从哪个 handler 拿到 `loc`/`node`"之外，走的是同一份 `zonewrite` 逻辑，
不需要写两遍。

### 1.4 关键决策（已按 §1.4a 修订）

| # | 决策点 | 初版推荐（已推翻，见 §1.4a） |
| :-- | :--- | :--- |
| 1 | 多段 Range（`bytes=0-10,20-30`） | ~~不支持，按 HTTP 规范合法降级成完整 `200`~~ |
| 2 | `If-Range` 条件请求 | ~~本切片不做~~ |

### 1.4a 修订：改用标准库 `net/http.ServeContent`，两点全部支持

设计接口时发现 Go 标准库的 `net/http.ServeContent` 本来就完整实现了单段/多段 Range
（`multipart/byteranges`）、`If-Range`/`If-Match`/`If-None-Match`/`If-Modified-Since` 等
条件请求判断、越界 `416`、`Accept-Ranges` 头——只要把现有的分段内容包一层
`io.ReadSeeker` 适配器（把"全局字节偏移"翻译成"第几个分段 + 段内偏移"，内部仍然调用已有
的 `storage.ZoneFS.OpenSection`）喂给它。也就是说，§1.4 两条"不做"的前提（手写这些要多花
不少实现成本）不成立——用标准库，多段 Range 和 `If-Range` 基本不多花实现成本，只是适配器
本身要正确实现 `Seek`（比单纯写一个"裁剪分段列表"的纯函数复杂一点，但逻辑自包含、好
单元测试）。**用户已确认（见下方确认记录）：改用 `ServeContent`，不再手写 Range 解析/裁剪
逻辑，两点全部支持。**

这也意味着 §1.5 里"越界返回 416"、"`Accept-Ranges: bytes`"这两条不再需要我们自己实现——
`ServeContent` 已经处理，§1.5 保留只是为了记录预期行为，不代表需要额外写代码。

一个需要注意的实现细节（不是决策，如实记录）：`ServeContent` 本身不返回错误，真实设备 I/O
中途失败时不会像现在 `WriteContent` 那样把错误传回调用方打日志——需要让适配器的 `Read`
方法自己在返回错误给 `ServeContent` 之前先记一条日志，才能保留现有"响应头已发出、写到一半
失败时至少留痕"的诊断能力。

### 1.5 非分歧事项（延续 HTTP 规范/真实 S3 行为，供你知情）

- 支持三种 Range 语法：`bytes=start-end`（含头含尾）、`bytes=start-`（到末尾）、
  `bytes=-suffixLength`（最后 N 字节）。
- 命中单段 Range 返回 `206 Partial Content` + `Content-Range: bytes start-end/total` +
  `Content-Length: <range 长度>`；不带 Range 头的请求行为完全不变（`200` + 完整内容）。
- 越界 Range（`start` 超过内容长度）返回 `416 Range Not Satisfiable` + `Content-Range:
  bytes */<total>`（HTTP 规范要求的标准行为）。
- `GetObject`/`HeadObject`/`handleDownloadFile` 的所有成功响应都无条件带上
  `Accept-Ranges: bytes`（不只是命中 Range 的那次）——客户端（尤其是 `rclone mount`）靠
  这个头判断服务端支持 Range，不带这个头很多客户端根本不会尝试发 Range 请求。
- `HEAD` 请求带有效 Range 头时，响应头和状态码（含 `206`/`Content-Range`）与对应的 GET
  完全一致，只是不写 body——这是 `net/http.ServeContent` 的既定行为（读过标准库源码
  `net/http/fs.go` 确认），不是我们自己的判断。
- S3 端的 Range 请求同样要过 SigV4 验签；`Range` 头本身不参与签名计算，是 SigV4 标准
  行为，不需要特殊处理。
- Range 只作用于已经提交到 zone 的内容，和"落缓存即返回成功"的 pending 窗口
  （切片 26 §1.4 决策 1）无交互——pending 期间本来就查不到这个对象，Range 头有没有都
  一样返回 404/NoSuchKey。

### 1.6 本轮不做

- 上传方向的 Range（断点续传上传、`Content-Range` 请求头），本切片只做下载方向。
- 除 `If-Range`/`If-Match`/`If-None-Match`/`If-Modified-Since`/`If-Unmodified-Since`（均由
  `ServeContent` 免费处理）之外，不额外新增任何自定义条件请求语义。

### 1.7 结论（已确认，见 §1.4a）

改用 `net/http.ServeContent` + `SegmentReader` 适配器，单段/多段 Range、`If-Range` 等条件
请求全部支持，用户已确认（见 §1.4a）。本切片不新增/修改 UI，两个下载接口本身对用户的
交互不变、只是能力变强，不需要走 `/design` 原型阶段（和切片 26 同样的理由）。下一步进入
第 3-5 节字段/接口/数据设计。

## 2. 原型

不需要。两个下载接口（Web `/api/v1/files/{id}/content`、S3 `GetObject`/`HeadObject`）本身
已经存在，交互对用户不变——浏览器下载/`aws-cli`/`rclone` 该怎么用还怎么用，只是底层现在
支持了 Range，不产生任何新页面或新交互（和切片 26 §2 同样的理由）。

## 3. 字段与状态

本切片是纯后端能力补齐，不涉及前端状态，这里是内部 Go API 设计。

### 3.1 `internal/zonewrite`：新增 `SegmentReader`，删除不再使用的 `WriteContent`

新文件 `segmentreader.go`：

```go
// SegmentReader 把一份按 zone/offset/length 排好序的分段列表包装成
// io.ReadSeeker + io.Closer，交给 net/http.ServeContent 使用（§1.3/§1.4a）。
// 内部维护"当前打开的分段"：Seek 只做偏移量计算和边界检查、关闭当前打开的
// 分段（下一次 Read 再按新偏移重新定位/打开，不在 Seek 里就近判断"是否还在
// 同一段里"——分段数量通常个位数，重新定位的开销可以忽略，换来实现更简单、
// 不容易在边界算错）；Read 按当前偏移定位到对应分段，按需打开
// storage.OpenSection，读到该分段末尾就关闭当前分段、继续定位下一段，直到
// 满足调用方要的字节数或者到达内容末尾。
type SegmentReader struct { ... }

func NewSegmentReader(mountPoint string, segments []Segment, totalLength uint64) *SegmentReader

func (r *SegmentReader) Read(p []byte) (int, error)
func (r *SegmentReader) Seek(offset int64, whence int) (int64, error)
func (r *SegmentReader) Close() error
```

- 调用方(`internal/s3api`/`internal/httpapi`)负责在用完之后 `defer segReader.Close()`——
  `net/http.ServeContent` 的参数类型是 `io.ReadSeeker`，不认识 `io.Closer`，不会替调用方
  关闭。
- `totalLength == 0`（空文件）时 `Seek(0, io.SeekEnd)` 必须正确返回 `0`，`Read` 直接返回
  `io.EOF`，不能 panic 或死循环——`net/http` 的 `parseRange` 对 `size == 0` 有专门的
  兜底（忽略 Range，按 `200` 处理），但前提是我们的 `Seek`/`Read` 本身对空内容要表现正常。
- **删除 `WriteContent`/`copySegment`**：改造后仅有的两个调用方（`internal/httpapi`
  `handleDownloadFile`、`internal/s3api` `handleGetObject`/`handleHeadObject`）都转去用
  `SegmentReader` + `ServeContent`，`WriteContent` 不再有调用方，直接删除，不留死代码。

### 3.2 `internal/s3api/objects.go`：`handleGetObject`/`handleHeadObject` 改造

两个 handler 在拿到 `loc ContentLocation`（`ResolveContent` 那一段判断 404/503 完全不变）
之后，不再手动 `w.WriteHeader(http.StatusOK)` + `WriteContent`，改成：

```go
w.Header().Set("Content-Type", "application/octet-stream")
if loc.MD5Hex != "" {
    w.Header().Set("ETag", `"`+loc.MD5Hex+`"`)
}
segReader := zonewrite.NewSegmentReader(loc.MountPoint, loc.Segments, loc.TotalLength)
defer segReader.Close()
http.ServeContent(w, r, "", node.ModifiedAt, segReader)
```

`Content-Length`/`Last-Modified`/`Accept-Ranges`/`Content-Range`/状态码（`200`/`206`/
`304`/`412`/`416`）全部交给 `ServeContent` 决定，不再手动设置——两个 handler 合并成一份
逻辑，`writeObjectHeaders` 这个 helper 收窄成只设 `Content-Type`/`ETag` 两个头（或者直接
内联，不再单独成一个函数，看实现时哪种更清楚）。`HeadObject` 不再需要和 `GetObject` 分开
写：`ServeContent` 自己按 `r.Method == "HEAD"` 跳过写 body，两个 handler 现在可以共用同一段
逻辑（是否值得合并成一个内部函数，实现时再定，不影响接口行为）。

### 3.3 `internal/httpapi/file_handlers.go`：`handleDownloadFile` 改造

同样的改法，`Content-Disposition` 头（下载文件名）不受影响，照常设置；`Content-Type`/
`Content-Length`/其它头的设置方式和 §3.2 一致。

## 4. 接口

不新增路由。以下三个既有接口的请求/响应行为按 §1.4a/§1.5 扩展（均为标准 HTTP 语义，不是
ZoneVault 自定义扩展）：

| 接口 | 新增支持 |
| :--- | :--- |
| `GET /api/v1/files/{id}/content`（Web 下载，见 `docs/HTTP_API.md` §7.5） | `Range`/`If-Range`/`If-Match`/`If-None-Match`/`If-Modified-Since`/`If-Unmodified-Since` 请求头；响应可能是 `200`/`206`/`304`/`412`/`416`，始终带 `Accept-Ranges: bytes` |
| `GET /{bucket}/{key}`（S3 `GetObject`） | 同上 |
| `HEAD /{bucket}/{key}`（S3 `HeadObject`） | 同上（不写 body） |

不带 `Range`/条件请求头的请求行为完全不变（`200` + 完整内容），这三个接口原有的 `404`/
`503`/`NoSuchKey`/`NoSuchBucket` 等错误路径也完全不变——Range/条件请求判断发生在"已经
确认对象存在且可读"之后。

交付时同步更新 `docs/HTTP_API.md` §7.5 和 §15(按 CLAUDE.md 第 7 节门禁表"HTTP API"一行的
要求)。

## 5. 数据

无变更。不新增表、不新增字段——`zone_content_segments` 已有的 `zone`/`offset`/`length`
信息就足够支撑 Range，`SegmentReader` 是纯内存计算 + 复用既有 `storage.OpenSection`，符合
§1.2 的项目边界判断。

## 6. 验收标准(草案)

- `curl -r 0-99 <url>` 返回恰好 100 字节、状态码 `206`、`Content-Range: bytes
  0-99/<total>` 正确。
- `curl -r 100- <url>`（从第 100 字节到末尾）、`curl -r -50 <url>`（最后 50 字节）都返回
  正确的字节区间。
- 越界 Range(如 `-r 999999999-` 对一个远小于这个偏移的小文件)返回 `416` +
  `Content-Range: bytes */<total>`。
- 多段 Range(`-r 0-9,20-29`)返回 `206` + `multipart/byteranges`，每个 part 的内容和
  边界正确(用 `curl` 或写个小脚本按 boundary 切开校验)。
- 不带 Range 头的请求行为和切片 28 之前完全一致(`200` + 完整内容、既有 `ETag`/
  `Content-Length`/`Content-Disposition` 不变)——回归测试,不能因为这次改造破坏现有
  下载功能。
- `If-Range` 带一个不匹配的 ETag 时退化成完整 `200`(不是 `206`)。
- 内容跨多个 zone 分段时,Range 请求跨越分段边界依然能读出连续正确的字节(这是
  `SegmentReader` 最容易写错的地方,需要专门构造跨段测试用例)。
- `rclone mount` 挂载后对一个较大文件做随机偏移读取(如用 `dd skip=`/`seek=` 或播放器
  拖动进度条模拟)不需要重新下载整个文件。
- `internal/zonewrite`(`SegmentReader` 单元测试,含跨多个 zone 分段的场景)/
  `internal/s3api`/`internal/httpapi` 相关包测试 + 全量 `go test ./...` 通过;
  `go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd` 通过。
- 黑盒验收:你用 `curl`/`rclone`/浏览器实际发 Range 请求验证上述场景。

## 7. 实现与验收

**实现范围。** 按第 3-5 节设计原样实现:

- `internal/zonewrite` 新增 `segmentreader.go`(`SegmentReader` 类型 + `NewSegmentReader`
  构造函数),实现 `io.ReadSeeker`/`io.Closer`。
- `internal/s3api/objects.go`:`handleGetObject`/`handleHeadObject` 改成构造
  `SegmentReader` 后调用 `http.ServeContent`,原来的 `writeObjectHeaders` 收窄成新的
  `serveObjectContent`(只设 `Content-Type`/`ETag`,其余头交给 `ServeContent`)。
- `internal/httpapi/file_handlers.go`:`handleDownloadFile` 同样的改法,
  `Content-Disposition` 不受影响。

**和 §3.1 设计的一处偏差:保留 `WriteContent`/`copySegment`,没有删除。** 设计阶段只检查了
生产代码里的调用方(确认只有这两个 handler),据此判断"改造后没有调用方了,可以删除"；
实现时发现 `internal/zonewrite` 自己的测试(`service_test.go`/`deepgc_test.go`,一共 4 处)
一直在用 `WriteContent` 把内容整个读进一个 `bytes.Buffer` 做字节级断言,是这些测试里现成、
好用的"读回全部内容"手段。删除会牵连着改一批和本切片无关的既有测试,不删除也不影响本切片
的任何目标——`WriteContent` 继续留着当一个通用的"整份读出"辅助函数,`SegmentReader` 是
"支持 Seek/部分读"的独立能力,两者并存没有冲突。

**自验证。**

- `internal/zonewrite` 新增 7 个 `SegmentReader` 单元测试(含跨多个 zone 分段边界读取、
  空内容、越界 Seek 等场景),`internal/s3api`/`internal/httpapi` 新增的 Range/多段
  Range/`If-Range`/无 Range 头回归等测试全部通过,真连 `config.json` 配置的 MySQL、
  `zvtest_` 前缀隔离表,对象/文件内容在合成(非真实)HM-SMR 设备上写入后验证。
- `internal/zonewrite`(784s)/`internal/s3api`(439s)/`internal/httpapi`(1168s)三个包
  单独用 `-timeout=1800s` 跑通过——延续切片 26 已经记录过的已知现象
  ([[feedback-go-test-timeout-is-migration-replay-not-hang]]):默认 600s 超时对这几个
  包本来就偏紧,不是本切片引入的新问题。
- `go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd` 通过。
- **全量 `go test ./...` 没有跑成功**:自验证过程中这台机器同时开着 GoLand/PyCharm/
  Chrome 等,系统级可用内存不足,全量测试(含 `-p 1` 降并发、只跑本切片未单独验证过的
  剩余包两种变体)连续 3 次被系统杀掉,不是测试本身失败,是环境资源不足,如实记录不
  掩盖——本切片实际改动到的三个包(`zonewrite`/`s3api`/`httpapi`)已经各自单独跑通过
  (见上一条),未改动的其它包在切片 26 交付时的全量跑里已经通过、本切片没有碰它们的
  代码。
- **黑盒验收:你用真实(重启过的)`zonevaultd` + `boto3` 脚本
  (`/home/kongshan/Documents/project/python/script/zonevault_range_test.py`)验证了 S3
  `GetObject`/`HeadObject` 的单段/后缀/开放式/越界/多段 Range 和无 Range 头回归,
  9/9 通过,字节级比对正确(含多段 Range 按 boundary 拆开后逐段核对)。**

**已知问题(不修,如实记录):** S3 `GetObject`/`HeadObject` 的 `416` 响应体是纯文本
(`net/http.ServeContent` 内部走的是标准库自己的 `http.Error`,不知道 ZoneVault 的 S3 XML
错误信封约定),不是本切片其它错误路径统一用的 `writeXMLError` 那种
`<Error><Code>...</Code>...</Error>` 形状——状态码 `416` 本身是对的,只是错误体格式和
S3 端点其它地方不一致。你确认验收时知情但选择不在本切片修——需要更严格的 S3 协议一致性
时再单独处理。

**未验证:** 没有操作过真实 HM-SMR/ZBD 设备;Web `/api/v1/files/{id}/content` 下载接口的
Range 支持(测试脚本里对应的部分,因为 `WEB_USERNAME`/`WEB_PASSWORD` 没填而跳过了)和
`rclone mount` 随机读、真实播放器拖动进度条这些场景还没有做过黑盒验收——`internal/httpapi`
的自动化测试已经覆盖了这部分(见上方自验证记录),但和 S3 那一半不同,没有再额外做一轮
真实服务器黑盒验证。

## 8. 修复记录

### 2026-09-20：S3 `416` 响应体换成标准 XML 错误信封

**原因。** §7 如实记录过、当时你知情并选择不在本切片修的那条：S3
`GetObject`/`HeadObject` 越界 Range 的 `416` 响应体是纯文本。根因是
`net/http.ServeContent` 内部走标准库自己的 `http.Error`，它不知道 `internal/s3api`
的 XML 错误信封约定；而本切片的决策又是"Range 解析全部交给标准库，不自己解析一遍"，
所以 ServeContent 这条错误路径漏在了 `writeXMLError` 之外。状态码 `416` 和
`Content-Range: bytes */<total>` 一直都是对的，不一致的只有响应体格式。

影响面是 S3 端点的三个入口（都共用 `serveObjectContent`）：签名的 `GetObject`/
`HeadObject`，以及切片 31 的匿名桶公开读。

**改动。** `internal/s3api/objects.go` 新增 `rangeErrorWriter`，包一层
`http.ResponseWriter`，只拦 `WriteHeader(416)` 这一个状态码：把 `Content-Type` 换成
`application/xml`、写出 `<Error><Code>InvalidRange</Code>…</Error>`，并丢掉 ServeContent
紧接着写的那行纯文本；`Content-Range` 原样保留（RFC 9110 §14.4 要求 `416` 带上它）。
`HEAD` 和 `writeXMLError` 同一个约定，只回状态码和响应头、不写 body。其余状态码
（`200`/`206`/`304`/`412`）一律原样透传，Range 解析仍然一行都不自己写。

两处刻意的收窄：

- **只在请求真的带了 `Range` 头时才包这一层**。没有 `Range` 就不可能出现 `416`，普通
  下载路径保持零包装，不会因为多一层 `ResponseWriter` 丢掉底层实现的可选接口。
- **不动 §7.5 的 Web 下载和 §16 的分享链接**。这两条路由是给浏览器用的下载入口，没有
  S3 协议错误信封的约定要守，`416` 维持标准库纯文本；[HTTP_API.md](../HTTP_API.md)
  §7.5/§16 原本写着"和 §15 是同一个标准库行为"，本次同批改成写明两边的取舍不同。
  [切片 29 §6](29-public-file-links.md) 里"和切片 28 s3api 端点已知的同一个遗留问题"
  那句记录的是当时的事实，按 AGENTS.md §3 不改写已验收切片正文，以本节为准。

`s3StatusForCode` 补上 `InvalidRange → 416`，这样这个错误码走 `writeXMLError` 也能得到
正确状态码，不留下一个"用了就是 500"的陷阱。

**新增测试。** `internal/s3api/objects_test.go` 的
`TestHandleGetObjectOutOfRangeReturnsXMLError`：越界 GET 返回 `416` +
`Content-Type: application/xml` + 可解析的 `InvalidRange` 信封 + `Resource` 是对象路径 +
`Content-Range: bytes */<size>` 仍在；HEAD 同样 `416` 且无响应体；未越界的
`bytes=3-7` 仍然是 `206` + 精确字节，确认这一层没有误伤正常 Range。
`internal/s3api/public_test.go` 的 `TestPublicObjectAccess` 补上匿名读取路径的同一组
断言（XML 信封 + 既有的 `Cache-Control: no-cache` 约束 + HEAD 416）。

**验证。** 相关用例先单独跑通，再跑 `make test` 全量门禁；真连 `config.json` 配置的
MySQL、`zvtest_` 前缀隔离，设备侧是合成 HM-SMR 设备。没有操作过真实 HM-SMR/ZBD 设备、
生产配置、活动服务或正式业务表。

**黑盒验收（2026-09-20，用户执行）。** 对着跑在生产 `config.json` 上的 `zonevaultd`，
用真实 `aws-cli` 和 `curl --aws-sigv4`（两个独立的第三方客户端）对一个已有对象发越界
Range，四项证据齐全：`aws-cli` 把响应解析成 `An error occurred (InvalidRange)`（修复前
是解析不了的纯文本）；原始响应头是 `HTTP/1.1 416 Requested Range Not Satisfiable` +
`Content-Range: bytes */206220` + `Content-Type: application/xml`；响应体是
`<Error><Code>InvalidRange</Code>…<Resource>/ttt/…</Resource></Error>`；`bytes=0-9` 仍是
`206`，正常 Range 没被误伤。`botocore --debug` 的独立取证与 `curl` 完全一致。

两条实际响应里可以看到、但代码没有显式设置的头，记录留档：`Content-Length: 185` 是
`net/http` 在 handler 返回后自动补的（整个 XML 体都还在缓冲区里），和其它 XML 错误信封
一样；`X-Content-Type-Options: nosniff` 是 `http.Error` 留下的，`rangeErrorWriter` 没有
删它——对一个 XML 错误体是无害且略微更稳妥的，所以维持原样，代价是 `416` 比其它 S3 错误
响应多这一个头。

**发现的一处文档空白（同批修，不属于本修复）。** 写验证脚本时第一版用
`aws s3 presign` 取 URL 再交给 `curl`，被端点以
`403 SignatureDoesNotMatch: Query authentication is not supported.` 挡下——端点只认
`Authorization` 头签名，不支持预签名 URL。这是 `internal/s3api/handlers.go`
`hasQueryAuthentication` 一直以来的行为、切片 31 §1 也确认过，但
[HTTP_API.md](../HTTP_API.md) §15 只写了头签名那一条，没说查询串签名会被拒。已补上
（提交 `6450480`），并指向桶级匿名公开读和 §16 分享链接两个可用替代。

**对应提交。** `094102c`（分支 `fix/slice-28-range-416-xml-error`），已合并 `main`
（`1a08b98`）。

## 9. 补充验证记录

### 2026-09-20：Web 下载一侧的黑盒验证补齐

§7 末尾"未验证"那段记录过一个缺口：当时的验收脚本只跑通了 S3
`GetObject`/`HeadObject` 一半（9/9），Web `GET /api/v1/files/{id}/content` 的 Range
支持因为脚本里 `WEB_USERNAME`/`WEB_PASSWORD` 没填被跳过，一直没有做过真实服务器黑盒
验证。本次补齐。

**做法。** 新写一个只依赖 `requests` 的自包含脚本（独立第三方库，不复用被测代码），
由用户填地址和账号后对着跑在生产 `config.json` 上的 `zonevaultd` 执行。脚本自己上传一个
1 MiB 的临时文件（取名 `.mp4`，顺带覆盖切片 35 `?disposition=inline` 的预览路径——
播放器拖进度条走的就是 inline + Range 这条组合），跑完自行删除。

**结果：18/18 全部通过**（2026-09-20，用户执行）。覆盖：不带 Range 的 `200` + 完整内容 +
`Accept-Ranges: bytes`；单段 `bytes=3-7`、开放式 `bytes=N-`、后缀 `bytes=-512`；多段
Range 的 `multipart/byteranges` 逐段字节比对；越界 `416` + `Content-Range: bytes */<total>`；
`If-Range` 命中（`206`）与未命中（退化成 `200` 完整内容）；`If-Modified-Since` 等于
`Last-Modified` 得到 `304` 且无响应体；`If-Unmodified-Since` 早于 `Last-Modified` 得到
`412`；`HEAD` 与 `HEAD` + `Range` 都不写响应体；`?disposition=inline` + `Range` 返回
`206` + `video/mp4` + `inline`；最后 20 次随机 Range 读逐段字节级比对全部正确（模拟播放器
拖进度条和 `rclone mount` 的随机访问）。

**顺带确认的一条既有事实（非缺陷，已回写文档）。** Web 下载**不下发 `ETag` 响应头**
（`internal/httpapi/file_handlers.go` 和 `public_handlers.go` 都没有设，而 §15 的 S3
`GetObject` 会设 `zone_contents.md5`）。用一个只依赖标准库的探针实测确认了没有 `ETag` 时
`net/http.ServeContent` 的判定：`If-Match: "<任意值>"` 恒 `412`、`If-None-Match: "<任意值>"`
恒 `200`（永远拿不到 `304`），只有 `*` 是标准库特判的例外。所以
[HTTP_API.md](../HTTP_API.md) §7.5/§16 原本"同时支持 `If-Match`/`If-None-Match`"的笼统说法
会误导调用方，本次同批改成写明这两个头的退化行为、以及真正可用的是按 `Last-Modified`
比较的 `If-Range`/`If-Modified-Since`/`If-Unmodified-Since`。给 Web 下载补 `ETag` 会改变
已确认的接口行为，按 AGENTS.md §4 须新开切片，不在本次范围。

**仍未覆盖。** `rclone mount` 随机读和真实播放器拖进度条这两个场景仍然没有用对应的真实
客户端跑过——本次是用脚本按同样的访问形态（随机 Range + inline 预览）模拟的，能证明服务端
这一侧的字节和状态码正确，不能替代那两个客户端自己的端到端行为。没有操作过真实
HM-SMR/ZBD 设备。
