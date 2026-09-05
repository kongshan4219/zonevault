# 切片 28：Range 部分读取

状态：设计中（可行性待确认）。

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

### 1.3 技术方案：在 `internal/zonewrite` 层加一个分段裁剪函数

`ContentLocation.Segments` 已经是一份按 `segment_order` 排好序的 `zone`/`offset`/`length`
列表，底层 `internal/storage.ZoneFS.OpenSection(zone, offset, length)` 本来就支持任意偏移
读取——**存储层不用改**。新增一个函数（暂定 `SliceSegments(segments []Segment, start, end
uint64) []Segment`），把全局字节区间 `[start, end)` 映射成一份裁剪过 `Offset`/`Length` 的
子分段列表：按累积偏移量走一遍已有分段即可（内容一般跨不了几个 zone，不是性能热点）。
`GetObject`/`HeadObject`/`handleDownloadFile` 各自解析请求的 `Range` 头，调用这个函数拿到
子列表，喂给一个新的写出函数（内部逻辑和现有 `WriteContent` 一样，只是分段列表已经被
裁剪过，暂定叫 `WriteContentRange`）。

两个下载入口除了"从哪个 handler 拿到 `loc`/`Range` 头"之外，走的是同一份 `zonewrite`
逻辑，不需要写两遍分段数学。

### 1.4 关键决策

| # | 决策点 | 推荐方案 | 理由 |
| :-- | :--- | :--- | :--- |
| 1 | 多段 Range（`bytes=0-10,20-30`） | **不支持，按 HTTP 规范合法降级成完整 `200`**（忽略 Range，返回整个对象，不返回 `206`） | HTTP 规范允许服务端忽略无法处理的 Range 请求、直接返回完整内容——这是合法行为，不是 bug。真实备份/同步工具（`rclone`/`restic`/`aws-cli`）基本只发单段 Range，`multipart/byteranges` 响应体格式复杂、真实收益很低 |
| 2 | `If-Range` 条件请求 | **本切片不做**，忽略该头，Range 请求无条件按当前内容处理 | `If-Range` 是"续传时校验文件没被改过"的保护机制，属于锦上添花；真实工具下载前后文件通常不变，先把 Range 本身做对，`If-Range` 可以是独立的后续小改动 |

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
- `HEAD` 请求即使带 Range 头也不返回 `206`（HTTP 语义里 HEAD 不返回 body，Range 没有
  意义），响应头依然带 `Accept-Ranges: bytes` 供客户端探测。
- S3 端的 Range 请求同样要过 SigV4 验签；`Range` 头本身不参与签名计算，是 SigV4 标准
  行为，不需要特殊处理。
- Range 只作用于已经提交到 zone 的内容，和"落缓存即返回成功"的 pending 窗口
  （切片 26 §1.4 决策 1）无交互——pending 期间本来就查不到这个对象，Range 头有没有都
  一样返回 404/NoSuchKey。

### 1.6 本轮不做

- `If-Range` 条件请求（决策 2）。
- 多段 Range / `multipart/byteranges` 响应（决策 1）。
- 上传方向的 Range（断点续传上传、`Content-Range` 请求头），本切片只做下载方向。

### 1.7 结论

等你确认第 1.4 节两个决策点之后，进入接口设计。本切片不新增/修改 UI，两个下载接口本身
对用户的交互不变、只是能力变强，不需要走 `/design` 原型阶段（和切片 26 同样的理由）。
