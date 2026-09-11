# 切片 35：文件预览

状态:验收通过,已合并 `main`(`08901c1`)。

分支:`feature/slice-35-file-preview`。

## 1. 可行性

### 1.1 解决的问题

"全部文件"页面(`HomeShell.tsx`)目前只有"下载"(`GET
/api/v1/files/{id}/content`,固定 `Content-Disposition: attachment` +
`Content-Type: application/octet-stream`),文件名本身是不可点击的
`<span>`(只有文件夹是可点击的 `<button>`,点击后 `openFolder` 进入)。想看
一眼图片、视频截图、PDF 或日志文件的内容,唯一路径是先下载到本地,再打开
另一个程序查看——对图库式的扁平文件夹(切片 34 §1.4 只读诊断发现真实数据
里 `pichub` 就是 828 个文件的图床式文件夹)或者需要经常回看的文本/日志文件
来说,这个步骤是纯粹的摩擦。本切片要解决的就是"不下载,直接在 Web UI 里看
内容"。

### 1.2 项目边界

- 不改后端语言/前端框架/元数据库,不新增运行时依赖:
  - 后端 MIME 类型推断用标准库(`mime.TypeByExtension` 或直接维护一张扩展名
    到 `Content-Type` 的白名单表),不引入 `libmagic`/内容嗅探类第三方库。
  - 前端渲染完全依赖浏览器原生能力(`<img>`/`<video>`/`<audio>`/`<iframe>`
    承载 PDF/`<pre>` 展示文本),不引入新的 npm 依赖(不做 PDF.js 之类的
    自渲染)。
- 复用切片 [28-range-reads](28-range-reads.md)已经做好的
  `net/http.ServeContent` 管线(Range/ETag/`If-*` 条件请求),预览只是让这条
  管线的 `Content-Type`/`Content-Disposition` 从固定值改成按类型 + 是否
  inline 分支,不是另起一套内容服务代码。
- Web UI 仍是唯一管理入口——预览只是"全部文件"页面里的新交互,不涉及新增
  管理入口或 API 边界。

### 1.3 技术方案对比

**方案 A(推荐):后端按扩展名白名单推断 MIME、inline 返回;前端弹层用浏览器
原生标签渲染,不做服务端转码/缩略图**

- 后端:预览请求命中时,按文件名后缀查一张显式白名单,只允许"浏览器原生
  只会被动渲染、不会被当成可执行内容解析"的几个 MIME 大类直接用真实类型
  inline 返回:
  - `image/*`(jpg/jpeg/png/gif/webp/bmp/ico——**不含 svg**,理由见下)
  - `video/*`(mp4/webm)
  - `audio/*`(mp3/wav/ogg/m4a)
  - `application/pdf`
  - 其余在白名单里的"文本/代码类"扩展名(txt/md/log/json/csv/yaml/yml/
    xml/go/py/js/ts/java/c/cpp/h/sh/ini/conf/toml/css 等)**一律强制用
    `text/plain; charset=utf-8` 展示,不按语言/格式细分 `Content-Type`**——
    即使是 `.js`/`.css`/`.xml` 这类文件,预览时也只当纯文本显示,不给浏览器
    任何"按脚本/样式表解析"的机会。
  - 不在白名单里的扩展名(包括 **html/htm/xhtml/svg**)一律回退到现状
    (`application/octet-stream` + `attachment`,只能下载,不提供预览)。
  - **关键安全取舍**:HTML/SVG 即使内容本身无害,浏览器也会把 inline 返回
    的 `text/html`/`image/svg+xml` 当成可执行文档解析——两者都能嵌入
    `<script>`。如果预览时按真实 MIME inline 返回,等于在 ZoneVault 自己的
    Origin 下执行攻击者上传的任意脚本;`zv_session` Cookie 是 `HttpOnly`
    (脚本读不到),但脚本仍能以当前登录用户身份发起同源请求,存在越权调用
    后台管理接口的风险。所以这两类**不放进"真实类型 inline"名单,也不放进
    "强制 text/plain"名单,直接落回现状的下载态**,不提供预览。
  - 文本类预览设大小上限(建议 2MB),超过上限的文本文件不提供 inline
    预览、只保留下载入口,避免把几百 MB 的日志整个塞进浏览器标签页。
    图片/视频/音频不设专门上限——本来就要整段/分段交给
    `<img>`/`<video>`/`<audio>`,且已有 Range 支持,大文件由播放器按需
    分段加载,和现在下载大文件的网络开销数量级一致。
  - 复用 `ServeContent` 管线,改动集中在"按类型决定 `Content-Type` 是真实
    类型还是强制 `text/plain`,以及 `Content-Disposition` 是 `inline` 还是
    `attachment`"这一层判断,Range/ETag/条件请求行为不变。
- 前端:文件列表操作栏("下载"按钮旁)按可预览类型出现"预览"按钮,点击弹出
  居中弹层承载对应的原生标签;不可预览类型只有"下载",没有"预览"。
- 优点:改动集中、复用现有 Range 管线、无新依赖、每种类型都交给浏览器原生
  能力渲染,不用为每种格式写专门渲染器。
- 缺点:预览效果受限于浏览器原生渲染能力(冷门格式可能显示不出来,但这些
  格式本来就不在白名单里,会走"不可预览"分支,不是渲染失败);大图片/长
  视频没有缩略图/转码降级,首次预览仍会按实际大小走网络。

**方案 B:额外做服务端缩略图/转码(视频截帧、PDF 首页栅格化、图片压缩缩略图)**

- 需要引入新的运行时依赖(如调用 `ffmpeg` 外部二进制做视频截帧、PDF 渲染
  库做首页栅格化),按第 1 节"新增运行时依赖前必须获得用户明确同意"的
  约束,这本身就是一次独立的技术选型决策;工作量上还要设计缩略图生成、
  缓存、失效策略,是方案 A 的数倍。
- 优点:文件列表可以直接显示缩略图,体验更接近网盘产品;大文件预览打开
  更快。
- 缺点:明显超出这一个切片该有的量级。建议方案 A 验收之后,如果确实需要
  缩略图再单独立项,不在本切片一次性做完。

**方案 C:只优化"暂不支持预览"的提示文案,不做真正的 inline 展示**

- 几乎不改代码。缺点是没有解决"要预览"这个诉求本身,不构成一个真正的
  切片,不予采纳。

### 1.4 决策点(已确认)

以下三点已和你确认:

1. **预览范围**:图片(jpg/jpeg/png/gif/webp/bmp/ico)+ 视频(mp4/webm)+
   音频(mp3/wav/ogg/m4a)+ PDF + 文本/代码类(强制 `text/plain` 展示,2MB
   大小上限),不含 html/htm/xhtml/svg(出于 §1.3 所述 XSS 风险,始终只能
   下载)。
2. **覆盖范围**:本切片只做登录后"全部文件"页面(`HomeShell.tsx`)的预览,
   不覆盖切片 33/34 分享链接的匿名访问页面——分享页面预览留给后续独立
   切片(分享页面是无认证路由,权限模型不同,值得单独过一遍设计和风险
   评估,不搭这次的车;其中目录分享浏览页那部分已由切片
   [41-shared-folder-preview](41-shared-folder-preview.md)补上,单文件
   分享链接仍保持浏览器原生行为,不做专门预览 UI)。也不覆盖回收站
   (`TrashPage.tsx`)、S3 存储桶管理页面,范围收在"全部文件"这一个页面。
3. **预览入口**:文件名对可预览类型变为可点击(点击直接触发预览,和现有
   "点文件夹名进入"的交互习惯一致);同时在操作栏"下载"按钮旁加一个
   "预览"按钮。不可预览类型的文件名保持现状(不可点、无"预览"按钮)。

下一步进入 `/design` 原型,覆盖:预览弹层的正常态(图片/视频/音频/PDF/
文本五种内容形态)、加载态、失败态(设备不可用/内容读取失败)、文本超限
提示态、不可预览类型的文件名/操作栏现状(确认不受影响)。

## 2. 原型

已产出,已确认。

产出见 `designs/zonevault/pages/front/all-files.html`——原地改造,不新建
页面:

- 文件名对可预览类型从纯文本 `<span>` 变成可点击 `<button
  class="entry-name is-previewable">`,列表视图/网格视图都覆盖;操作栏
  "下载"按钮旁新增"预览"按钮,同样只在可预览类型上出现。不可预览类型
  (含 `.xlsx`/`.docx`/`.svg` 等)文件名和操作栏保持现状,不受影响。
- 预览弹层复用分享弹窗(切片 33/34)的视觉语言(圆角、遮罩、关闭按钮
  位置、按钮样式),弹层加宽到 720px 以容纳图片/视频/PDF 内容。
- 9 个新增场景(`?scenario=preview-image|preview-video|preview-audio|
  preview-pdf|preview-text|preview-loading|preview-error|preview-oversize|
  preview-not-available`)覆盖五种内容形态、加载态、失败态(文案"存放这个
  文件的设备当前不可用,请稍后重试。")、文本超限态(文案"这个文本文件超过
  2MB,不支持预览,请下载后查看。"+"下载"按钮)、不可预览类型对照态。用
  无头 Chrome 逐一截图核对过,并通过完整外壳(`pages/front/index.html?
  scenario=preview-image`)验证过侧栏/品牌头下的实际布局。
- 图片/视频/音频/PDF 四种类型在原型里用统一的占位卡片(图标 + 文件名 +
  大小/类型 + "原型演示"说明文字)表示——原型没有真实二进制内容可展示,
  但弹层骨架(标题栏/关闭按钮/底部按钮)本身就是这个切片要确认的正式
  设计,不是占位;文本类型展示真实的示例文本内容。真实实现里图片/视频/
  音频/PDF 会是指向真实内容的 `<img>`/`<video>`/`<audio>`/`<iframe>`,
  不是占位卡片,具体见 §3/§4。

## 3. 字段与状态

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
   - 其它三种类型:先发一次 `HEAD /api/v1/files/{id}/content?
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

## 4. 接口

只改一个已有接口,不新增路由。

### 4.1 `GET /api/v1/files/{id}/content` 新增 `disposition` 查询参数

现状(切片 08/28,详见 [docs/HTTP_API.md §7.5](../HTTP_API.md)):鉴权/
404/503 判定、Range/ETag/条件请求行为全部不变,固定
`Content-Type: application/octet-stream` +
`Content-Disposition: attachment; filename="download";
filename*=UTF-8''<真实文件名>`。

新增行为:

- **不带 `disposition` 参数,或值不是 `inline`**:行为和现在完全一致
  (向后兼容,现有"下载"按钮不需要改调用方式)。
- **`disposition=inline`**:按 §3.2 白名单用真实文件名后缀(大小写不敏感)
  判定:
  - 命中"图片/视频/音频/PDF"四类之一:`Content-Type` 用对应真实类型
    (如 `image/png`、`video/mp4`、`application/pdf`),
    `Content-Disposition: inline; filename*=UTF-8''<真实文件名>`。
  - 命中"文本"类:`Content-Type: text/plain; charset=utf-8`(不按
    `.js`/`.css`/`.xml` 等细分),`Content-Disposition: inline; ...`。
  - **未命中白名单(含 html/htm/xhtml/svg 和任何未知扩展名)**:忽略
    `disposition=inline` 请求,按现状返回(`application/octet-stream` +
    `attachment`)——即使前端存在 bug 对不可预览类型发起了带
    `disposition=inline` 的请求,后端仍然拒绝把它当成可执行内容 inline
    返回,不依赖前端白名单作为唯一防线。
  - `HEAD` 请求同样支持(`net/http.ServeContent` 已有行为,只探活/拿
    响应头,不传输响应体),用于 §3.3 的预检。
- 错误响应(`404 NOT_FOUND`/`503 CONTENT_UNAVAILABLE`)和现状完全一致,
  `disposition` 参数不影响错误判定顺序。
- 文本类的 2MB 预览上限**只在前端请求前做判断**(§3.3),后端不做任何
  基于大小的限制或拒绝——`disposition=inline` 对文本类只是换一个
  `Content-Type`,不改变响应体大小或是否可读,不是安全边界,没有必要在
  后端重复实现一次大小上限。

### 4.2 前端调用方"下载"行为不变

`downloadFile(id)`(`HomeShell.tsx` 现有函数)继续不带 `disposition`
参数调用,行为和现状完全一致;预览是一条新的、独立的调用路径
(`disposition=inline`),两者共享同一个后端 Handler,不是互斥关系。

## 5. 数据

**不涉及任何数据库改动。** `files` 表(`docs/SCHEMA.md` §3.6)已有的
`name`/`size_bytes` 字段足够支撑本切片全部前后端逻辑(§3.1),不新增列、
不新增表、不写迁移文件。

下一步进入实现:后端在 `/api/v1/files/{id}/content` Handler 里按 §4.1
加 `disposition=inline` 分支;前端在 `HomeShell.tsx` 按 §3.2/§3.3 加
预览入口和弹层交互,复用原型已确认的弹层结构和文案。
