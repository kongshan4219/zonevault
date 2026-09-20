# 切片 52：Web 下载补 `ETag`

状态：验收通过（用户 2026-09-20 对着自己启动的实例独立跑完同一份脚本，23/23 通过），
已合并 `main`（`57d6e48`）。可行性、方案 A、跳过原型均已确认（2026-09-20）。
分支：`feature/slice-52-web-download-etag`（已删除）

## 1. 可行性

**解决的问题。** 同一份内容从两个入口出去，缓存行为不一致：

- S3 端点（[切片 26](26-s3-object-read-write.md)）在 `internal/s3api/objects.go` 的
  `serveObjectContent` 里，只要 `loc.MD5Hex` 非空就下发 `ETag: "<md5>"`。
- Web 这一侧两个内容出口都不下发：`internal/httpapi/file_handlers.go` 的
  `handleDownloadFile`（认证下载 + [切片 35](35-file-preview.md) 的 `?disposition=inline`
  预览）和 `internal/httpapi/public_handlers.go` 的 `writeSharedFileContent`（[切片 29](29-public-file-links.md)
  公开链接、[切片 33](33-file-share-links.md) 文件分享、[切片 34](34-folder-share-links.md)
  文件夹分享里的文件）。

[切片 28 §9](28-range-reads.md) 用只依赖标准库的探针实测过这件事的后果，并已回写
[HTTP_API.md](../HTTP_API.md) §7.5/§16：没有 `ETag` 时 `net/http.ServeContent` 让
`If-None-Match: "<任意值>"` 恒不匹配、**永远拿不到 `304`**，`If-Match: "<任意值>"` 恒
`412`（`*` 是标准库特判的例外）。实际影响是浏览器每次重访图床/分享链接、播放器每次重开
视频，都要把整个文件重新传一遍；`If-Range` 也只能退化成按 `Last-Modified` 的秒级日期比较。
md5 本来就在手边——`zonewrite.ContentLocation.MD5Hex` 是 `ResolveContent` 已经返回的字段，
S3 那侧用的就是它，Web 这侧只是没用。

切片 28 §9 明确记了"给 Web 下载补 `ETag` 会改变已确认的接口行为，按 AGENTS.md §4 须新开
切片"，本切片就是那一次。

**项目边界。** 在 AGENTS.md §1 边界内：纯后端、只多设一个响应头，不新增依赖、不新增管理
入口、不动表结构（`zone_contents.md5` 列自[切片 26](26-s3-object-read-write.md) 起就存在）。
改变的是 §7.5/§16 已验收写明的接口行为，因此按 §4 走新切片而不是挂靠修复。

**决策：**

| # | 决策点 | 选定方案 | 理由 |
| :-- | :--- | :--- | :--- |
| 1 | `ETag` 的取值 | **方案 A：照抄 S3 那侧**——`loc.MD5Hex != ""` 时设 `ETag: "<md5>"`（小写十六进制，双引号包裹的强校验器），为空则完全不设这个头（用户 2026-09-20 确认） | 同一份内容在 Web 和 S3 两个入口拿到**同一个 ETag 值**，文档只需要一套口径；改动是两个 handler 各两行。代价是升级前写入的历史内容没有 md5，这部分仍按原样退化——这和 S3 侧已经被接受的现状完全一致，不引入新的不一致 |
| 2 | 预览（`?disposition=inline`）要不要用不同的 ETag | **共用同一个 ETag** | 严格说 inline 和 attachment 返回的 `Content-Type`/`Content-Disposition` 不同、是两个表示，但它们是两个不同的 URL（查询串不同），HTTP 缓存和条件请求都按完整 URL 键控，各自验证各自的副本，不会互相串味；给 inline 变体加后缀只会让 ETag 值变得难解释，且和 S3 侧的值对不上（决策 1 的收益就没了） |
| 3 | 强校验器还是弱校验器（`W/"…"`） | **强校验器**（不带 `W/` 前缀） | 内容是不可变的：一份 `content_id` 对应的字节写完就不再改（[切片 16 §3.1](16-defer-file-commit.md)），md5 相同即字节相同，满足强校验器"逐字节一致"的语义。弱校验器会让 `If-Range` 失效（RFC 9110 要求 `If-Range` 只接受强校验器），正好丢掉本切片想修的续播场景 |
| 4 | 历史内容（`md5` 为 NULL）要不要补算 | **不补算** | 补算要把整份内容重读一遍，对大文件是真实的磁盘读放大，而且得决定在哪触发（下载时同步算会让首字节延迟不可预测）。这是一个独立的、有明确代价的方向，不塞进本切片 |

**被否的方案：**

- **用 `content_id`（UUID）当 ETag。** 覆盖率 100%、历史内容也有 validator，但同一份字节在
  Web 和 S3 两侧会给出两个不同的 ETag 值，文档要解释两套口径，还和 HTTP_API.md §15 已写明的
  "ETag 是内容的 MD5"冲突。
- **只给分享/公开链接补，认证下载不动。** 图床场景收益最大、改动更小，但预览和普通下载仍然
  白传，缺口只补一半。

**本轮跳过原型**（AGENTS.md §4 第三条）：只多设一个响应头，没有新交互、没有任何视觉变化，
因此原型、以及随之不需要的"字段与状态""数据"两步都跳过（不新增前端状态、不新增表和字段）。
**接口这一步不跳**：§7.5/§16 里"不下发 `ETag`、实体标签条件头退化"那两段说明必须改写。
可行性与验收不跳。

## 2. 接口

不新增接口、不改路径、不改请求参数，只改两条已有路由的响应头，涉及
[HTTP_API.md](../HTTP_API.md) 两处：

| 接口 | 改动 |
| :--- | :--- |
| §7.5 `GET /api/v1/files/{id}/content`（含 `?disposition=inline` 预览） | 新增响应头 `ETag: "<内容 md5 的小写十六进制>"`；`md5` 为空的历史内容不带这个头 |
| §16 `GET /public/s/{token}`、`GET /public/s/{token}/{path}` 解析到文件时 | 同上 |

由此产生的条件请求行为变化（都是 `net/http.ServeContent` 的标准行为，不是自定义扩展）：

| 请求头 | 改前 | 改后 |
| :--- | :--- | :--- |
| `If-None-Match: "<匹配的 ETag>"` | 恒 `200` 全量 | `304`，无响应体 |
| `If-None-Match: "<不匹配的值>"` | `200` 全量 | `200` 全量（不变） |
| `If-Match: "<匹配的 ETag>"` | 恒 `412` | 正常返回 `200`/`206` |
| `If-Match: "<不匹配的值>"` | `412` | `412`（不变） |
| `If-Range: "<匹配的 ETag>"` + `Range` | 实体标签形式的 `If-Range` 无法命中，退化成 `200` 全量 | `206` |
| 不带条件头的请求、纯 `Range` 请求 | — | 行为完全不变 |

`*` 的特判（`If-Match: *` → `200`、`If-None-Match: *` → `304`）本来就由标准库处理，不受影响。
按日期比较的 `If-Modified-Since`/`If-Unmodified-Since` 行为不变。

## 3. 实现

| 文件 | 改动 |
| :--- | :--- |
| `internal/httpapi/file_handlers.go` | `handleDownloadFile` 在设 `Content-Type`/`Content-Disposition` 之后、`ServeContent` 之前，`loc.MD5Hex != ""` 时设 `ETag` |
| `internal/httpapi/public_handlers.go` | `writeSharedFileContent` 同样处理 |
| `internal/zonewrite/zonewrite.go` | `ContentLocation.MD5Hex` 的文档注释原写着"只给 S3 协议的 ETag 展示用"，现在 Web 下载也用它，注释同批更正 |
| `docs/HTTP_API.md` | §7.5、§16 按 §2 改写 |
| `docs/SCHEMA.md` | `zone_contents.md5` 的说明原写着"仅供 S3 `ETag` 展示"，同批更正为两个入口共用 |
| `docs/slices/28-range-reads.md` | 状态行注明 §9 那条"Web 下载不下发 `ETag`"已被本切片推翻（AGENTS.md §3） |

两个 handler 都保留"md5 为空就不设头"的判断，和 `internal/s3api/objects.go` 的
`serveObjectContent` 是同一条规则。

**分享链接的撤销语义不受影响。** `handlePublicShared` 先校验 token 与有效期、再进到
`writeSharedFileContent`，而 `ServeContent` 的条件请求判定发生在这之后——分享被撤销或过期
后，即使客户端带着旧 `ETag` 来重新验证，拿到的也是 `404`，不是 `304`。本切片也没有新增
`Cache-Control`：`Last-Modified` 本来就在下发，浏览器的启发式新鲜期没有变化，变的只是过期
后那次重新验证从"重传整份内容"变成"一个 `304`"。

## 4. 验收标准

1. 认证下载、`?disposition=inline` 预览、公开链接/文件分享/文件夹分享里的文件，响应头都带
   `ETag: "<md5>"`，值与同一份内容走 S3 `GetObject` 拿到的完全相同。
2. 带 `If-None-Match: "<上一次拿到的 ETag>"` 重新请求得到 `304` 且无响应体；值不匹配时得到
   `200` 完整内容。
3. `If-Match` 匹配时正常返回、不匹配时 `412`；`If-Range` 带匹配的 ETag + `Range` 得到 `206`，
   不匹配时退化成 `200` 完整内容。
4. 不带任何条件头的请求、Range 请求（含多段、越界 `416`）行为与[切片 28](28-range-reads.md)
   验收时一致。
5. AGENTS.md §7 门禁：`internal/httpapi` 包测试 → 全量 `make test`，并同步检查
   `docs/HTTP_API.md`。

## 5. 自验证记录（2026-09-20）

**新增测试**（`internal/httpapi/file_handlers_test.go`）：

| 测试 | 覆盖的验收标准 |
| :--- | :--- |
| `TestDownloadFileSendsETagMatchingContentMD5` | §4.1（认证下载 + inline 预览共用同一个 ETag，值等于内容真实 md5） |
| `TestDownloadFileConditionalRequestsUseETag` | §4.2、§4.3（`If-None-Match` 命中/未命中、`If-Match` 命中/未命中、`If-Range` 命中/未命中） |
| `TestPublicSharedContentSendsETag` | §4.1 的分享链接一侧 + `If-None-Match` 命中得到 `304` |

**已运行并通过的门禁**（AGENTS.md §7）：

| 检查 | 结果 |
| :--- | :--- |
| `internal/httpapi` 包测试 | 通过（`-count=1`，137s，含本切片三个新用例） |
| 全量 `make test` | 通过，全部包 `ok`，无跳过（`internal/httpapi` 135s、`internal/zonewrite` 65s、`internal/s3api` 62s，其余命中缓存） |
| `go vet ./...` | 干净 |
| `gofmt` | 本切片改动的文件已格式化 |

前端没有任何改动（`internal/webui/dist` 未触碰），按 AGENTS.md §7 不需要 `make build` 这一档；
`make test` 覆盖的 Go 代码就是本切片改动的全部。

**交付给用户的真实环境验证脚本。** 按 AGENTS.md §6，另附一份只依赖 `requests` 的自包含
脚本（独立第三方库，不复用被测代码），顶部留出 `BASE_URL`/`USERNAME`/`PASSWORD` 变量区，
由用户对着**本分支构建的** `zonevaultd` 运行。脚本自己上传一个几百字节的临时文本文件，依次
验证：认证下载的 `ETag` 等于内容 md5；预览与下载同值；`If-None-Match` 命中得 `304`（无响应
体）、未命中得 `200`；`If-Match` 命中得 `200`、未命中得 `412`；`If-Range` 命中得 `206`、未
命中退化成 `200`；切片 28 的纯 `Range`/越界 `416`/无条件头全量三条未被破坏；分享链接匿名读
的 `ETag` 与认证下载相同且 `If-None-Match` 能拿到 `304`，撤销分享后带旧 `ETag` 得到的是
`404` 而不是 `304`。跑完自动把临时文件移入回收站并彻底删除（底层 zone 空间仍按既定节奏由
手动 GC 回收，脚本不触发 GC）。

**真实服务端黑盒验证结果（2026-09-20，23/23 项通过）。** 用户用 `make dev`（`go run`）启动了
一个实例（pid 120335，22:41:51 起，工作目录即本仓库，因此包含本切片的改动）。按 AGENTS.md §6
只读核对过它的启动时间、命令行和工作目录后，直接对着它跑了上面那份脚本——**没有启动、停止、
重启或替换任何实例**。逐项结果：

| 组别 | 结果 |
| :--- | :--- |
| 认证下载 | `200`；`ETag` = `"2ddd9e8b2eff847ea91452d27f7a6532"`，与脚本本地算出的内容 md5 一致；响应体逐字节相同 |
| 预览 `?disposition=inline` | `200`，`ETag` 与下载**同值**，`Content-Disposition: inline` |
| `If-None-Match` | 命中 `304` 且响应体 0 字节；未命中 `200` 全量 |
| `If-Match` | 命中 `200` 全量；未命中 `412` |
| `If-Range` | 命中 + `Range` 得 `206` 且字节正确；未命中退化成 `200` 全量 |
| 切片 28 回归 | 纯 `Range` → `206` + `Content-Range: bytes 0-9/468`；越界 → `416`；无条件头 → `200` 全量 |
| 分享链接（无 Cookie） | `200` 且 `ETag` 与认证下载同值；`If-None-Match` 命中 `304`、响应体 0 字节 |
| 撤销分享后带旧 `ETag` | `404`（不是 `304`），§3 写明的撤销优先于条件请求得到实测确认 |

**这次确实读写了真实环境**：通过正常使用（登录、上传、下载、分享、删除、彻底删除）写了正式
业务表、真实 zone 和上传缓存目录。脚本创建的那个 468 字节临时文件已移入回收站并彻底删除；它
占用的 zone 空间按既定规则要等管理员手动跑 GC 才回收，本次没有触发 GC（AGENTS.md §1/§6）。

**用户独立复跑（2026-09-20）。** 用户在自己的终端对同一个实例跑了同一份脚本，同样 23/23
通过，`ETag` 值与我这一遍相同——脚本内容固定，两次上传命中的是同一份去重内容
（[切片 09](09-upload-cache.md) 的内容级去重），所以 md5 相同是预期结果，不是缓存假象。
用户据此验收通过。

**未做的验证，如实记录：**

- 没有用真实浏览器观察 `304` 命中和缓存复用：上面是脚本按客户端形态发的请求，能证明服务端这
  一侧的响应头和状态码正确，不能替代浏览器自己的缓存行为。
- 没有操作真实 HM-SMR/ZBD 设备、`zonefs` 挂载点、生产配置、正式业务表或活动服务；测试连的是
  `config.json` 配置的 MySQL，只建 `zvtest_` 前缀表。
- 历史内容（`md5` 为 NULL）的"不带 ETag"分支没有真实数据可验——现有测试数据都是新写入的、
  必然有 md5；该分支由代码上的同一条判断保证，和 S3 侧共用同一条规则。
