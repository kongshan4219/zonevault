# 16. 分享内容访问(独立路由,非 `/api/v1/`)

切片 [33-file-share-links](../slices/33-file-share-links.md),替代切片 29 的
`/public/files/{id}`;切片 [34-folder-share-links](../slices/34-folder-share-links.md)
把同一路由前缀放开到支持文件夹递归浏览。**这一节描述的端点不遵守第 1 节的
通用约定**:无认证(不校验 `zv_session`),文件内容的响应不是
`{error:{code,message}}` JSON 信封而是标准 HTTP 状态+纯文本/二进制内容;
目录清单的响应是普通 JSON 但同样没有 `{error:...}` 信封,错误态一律纯文本
——这条路由面向的是浏览器地址栏、`<img>` 标签、CDN 回源、以及 §16.3 的前端
浏览页面自身发起的 `fetch`,不是本项目自己鉴权后的 API 客户端。和
`/api/v1/`、Web UI 的 `/` 平级注册在同一个监听端口上(`config.json` 的顶层
`listen_addr`),不需要像 S3 协议(§15)那样单独配置端口。

| 方法 + 路径 | 说明 |
| :--- | :--- |
| `GET /public/s/{token}` | `{token}` 对应的分享根节点本身(文件或文件夹) |
| `GET /public/s/{token}/{path...}` | 从分享根节点按 `path` 逐级向下按名字查找(仅当根节点是文件夹时有意义) |

`{token}` 不存在、对应的节点已不存在、分享已过期(按当前时间和
`file_shares.expires_at` 比较,读时判定,不等实际清理)、`path` 中任意一段
按名字找不到、或者 `path` 没走完就落在了一个文件上(文件没有子节点)——
以上情况统一返回 `404`(标准库 `http.NotFound`,纯文本 `404 page not found`),
不区分,避免通过响应差异探测出"这个 token/路径曾经有效"。

### 16.1 目标解析到文件:原始内容

内容所在设备当前不可用返回 `503`(纯文本)。成功响应:`Content-Type`/
`Content-Disposition` 按 §7.5"预览"小节同一张服务端白名单判定——命中
(图片/视频/音频/PDF/文本)用真实类型 + `Content-Disposition: inline;
filename*=UTF-8''<真实文件名>`(**不是** `attachment`——图床场景要求浏览器
直接内联展示图片,不弹下载框;和 §7.5 不带 `disposition` 参数时"强制下载"
的默认语义刻意不同);未命中白名单(含 html/htm/xhtml/svg)一律回退成
`application/octet-stream` + `attachment`,只能下载。响应体是真实 zone
内容,按 `content_id` 从 zonefs 读出。

**历史缺口(已修复,分支 `fix/shared-content-inline-mime-whitelist`)**:
上线时曾无差别用 `mime.TypeByExtension` 猜类型再无条件 `inline` 返回,
`html`/`svg` 也会被浏览器当成可执行文档解析——这条路由本身无认证,访问者
(包括点开链接的登录用户)的浏览器会在 ZoneVault 自己的 Origin 下执行分享
者上传的任意脚本,存在越权调用同源接口的风险。修复后改成和 §7.5 预览
共用同一张白名单,不再无差别 inline。

支持标准 HTTP Range/条件请求,行为和 §7.5 的 Web 下载完全一致(同样复用
`net/http.ServeContent`,见切片 [28-range-reads](../slices/28-range-reads.md)):带
`Range`/`If-Range`/`If-Match`/`If-None-Match`/`If-Modified-Since`/
`If-Unmodified-Since` 时可能返回 `206`/`304`/`412`/`416`,响应始终带
`Accept-Ranges: bytes`。和 §7.5 一样**下发 `ETag`**(内容 md5 的强校验器,切片
[52-web-download-etag](../slices/52-web-download-etag.md)),实体标签条件头的行为、以及历史
内容没有 md5 时不带 `ETag` 的例外,都与 §7.5 写明的完全一致。`416` 响应体是标准库纯文本(响应头仍带
`Content-Range: bytes */<total>`)——这条路由和 §7.5 的 Web 下载一样,是给浏览器用的
下载链接,没有 S3 协议错误信封的约定要遵守,所以维持标准库行为。§15 的 `GetObject`
原本是同一个标准库行为,但它要守 S3 协议一致性,已在切片 28 §8 改成 XML 信封。

### 16.2 目标解析到文件夹:目录清单 JSON(切片 34 新增)

成功 `200`,`Content-Type: application/json; charset=utf-8`:

```json
{
  "rootName": "项目文档",
  "name": "2026-Q3",
  "items": [
    { "name": "子文件夹", "type": "folder" },
    { "name": "预算.txt", "type": "file", "sizeBytes": 88, "modifiedAt": "2026-09-08T13:35:00Z" }
  ]
}
```

`rootName` 是分享根节点(`{token}` 本身对应的节点,不是当前这一层)的真实
名字——根节点的名字不出现在 `path` 里(`path` 只由"往下钻"的子节点名字
组成),前端拼面包屑"根目录名 / ... / 当前目录名"需要这个字段。`name` 是
当前这一层(即 `path` 解析到的目标节点)的名字,裸 `{token}` 请求时
`rootName == name`。`items` 只列出**这一层**直接子节点(不递归展开整棵
子树,下一层由前端携带更长的 `path` 再发一次请求),排序规则和 §7.1
"我的文件"列表一致:文件夹在前、按名称排序。文件夹条目没有
`sizeBytes`/`modifiedAt`。不返回 `id`/`share` 等内部字段——访问者的整个
导航过程只按名字走,子树里某个文件/文件夹自己另外持有的独立分享记录也
不在这个清单里体现(两者互不影响)。

### 16.3 前端浏览页面 `/shared/{token}[/path...]`(切片 34 新增,非本节 API,供参照)

文件夹的 `share.url`(§7.14)指向的是这个前端路由,不是 §16.2 的 JSON 接口
本身——Web UI 里新增的无认证 React 路由,内部用 §16.2 的接口取数据渲染
面包屑+文件/文件夹列表,子文件夹可点击继续下钻,文件行的"下载"直接链接
到 §16.1 的 URL。这个路由和 `/api/v1/`、`/public/s/` 一样在同一个监听
端口上,由现有 SPA 兜底路由(不匹配任何后端路由的路径均返回前端
`index.html`)自然承载,后端未新增路由注册。

[返回HTTP API 目录](../HTTP_API.md)
