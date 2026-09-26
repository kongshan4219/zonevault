# 3. 字段与状态

### 3.1 不新增持久化字段

预览是纯请求时行为,不需要在 `files` 表或 `GET /api/v1/files` 响应里加
任何字段——是否可预览完全由文件名后缀在前端/后端各自按同一张白名单实时
判断,不落库、不缓存。

### 3.2 预览白名单(前后端各自维护一份,必须保持一致)

| 类别 | 扩展名 |
| :--- | :--- |
| 图片 | jpg jpeg png gif webp bmp ico |
| 视频 | mp4 webm |
| 音频 | mp3 wav ogg m4a |
| PDF | pdf |
| 文本(强制 `text/plain` 展示) | txt md log json csv yaml yml xml go py js ts java c cpp h sh conf toml css ini |

不在表中的扩展名(含 html/htm/xhtml/svg)一律不可预览。前端用这张表决定
是否出现"预览"入口(§1.4 决策 3);后端用同一张表决定 §4 接口里
`disposition=inline` 请求是否真的按对应类型 inline 返回——两处各自维护
一份静态表,不共享代码(前端 TypeScript / 后端 Go 之间本来就没有共享类型
机制),实现和评审时需要对照检查两份表完全一致。

### 3.3 前端交互状态(`HomeShell.tsx`)

预览弹层是新增的模态状态,和现有的分享/移动/删除弹窗同级(同一时间只有
一个弹层打开):

- `previewTarget`:当前预览的文件节点(`id`/`name`/`sizeBytes`),`null`
  表示弹层未打开。
- `previewPhase`:`"loading" | "loaded" | "error" | "oversize"`。
- `previewErrorMessage`:仅 `error` 态使用,文案见 §3.4。
- `previewText`:仅文本类型且 `loaded` 态使用,承载已拉取的文本内容。

点击"预览"按钮或可点击文件名后的判定顺序:

1. 按 §3.2 白名单算出 `kind`(图片/视频/音频/PDF/文本之一);不在白名单
   里的文件名/操作栏本来就没有预览入口,不会走到这个流程。
2. `kind === "text"` 且 `node.sizeBytes > 2 * 1024 * 1024`:直接进
   `oversize` 态,不发请求(§1.3 的 2MB 上限是纯前端请求前置判断,文件
   列表已经带着 `sizeBytes`,不需要额外一次网络往返才知道大小)。
3. 其它情况先进 `loading` 态:
   - `kind === "text"`:`fetch(GET /api/v1/files/{id}/content?
     disposition=inline)` 读文本内容,成功进 `loaded`(`previewText` = 响应
     文本),失败进 `error`。
   - 其它四种类型:先发一次 `HEAD /api/v1/files/{id}/content?
     disposition=inline` 探活(`net/http.ServeContent` 已经原生支持 HEAD,
     §4 不需要为此改后端),`2xx` 则把
     `<img>`/`<video>`/`<audio>`/`<iframe>` 的 `src` 直接设成同一个
     URL、进 `loaded`(内容由浏览器原生按 Range 自行加载/播放,不经过
     应用层 JS 读取字节);非 `2xx` 或网络错误进 `error`。
   - 这里用 HEAD 预检而不是直接把 `src` 设成内容 URL 再看
     `onerror`/`onload`,是因为 `<iframe>` 对非 2xx 响应不一定触发
     `onerror`(浏览器会把错误响应体本身当成"加载成功"渲染出来),四种
     类型统一走 HEAD 预检可以用同一套错误处理逻辑,不用为 PDF 单独
     处理。

### 3.4 错误文案映射

| 触发条件 | 文案 |
| :--- | :--- |
| `503 CONTENT_UNAVAILABLE` | 存放这个文件的设备当前不可用,请稍后重试。 |
| `404 NOT_FOUND` | 这个文件可能已经被删除或移动,请刷新页面后重试。 |
| 其它非 2xx / 网络错误 | 内容暂时无法读取,请稍后重试。 |

[返回切片目录](../35-file-preview.md)
