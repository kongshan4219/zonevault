# 切片 41：分享目录浏览页加入预览

状态：验收通过，已合并 `main`（`6127e06`）。
分支：`feature/slice-41-shared-folder-preview`。

## 1. 可行性

### 1.1 解决的问题

切片 [35-file-preview](35-file-preview.md) §1.4 决策 2 明确把预览范围收在登录后的
"全部文件"页面，分享链接的匿名访问页面"留给后续独立切片"。现在补上其中一半：目录
分享的浏览页（`web-ui/src/pages/public/SharedFolder.tsx`，`GET /shared/{token}/
{path...}`）里的文件目前只有一个"下载"链接，想看一眼内容也要先下载。单文件分享
（切片 29/33，点开链接直接是浏览器原生行为）不在这次范围内——你已经确认单文件分享
保持现状，只给目录浏览页加预览。

### 1.2 技术现状核查（决定了这次改动量很小）

`internal/httpapi/public_handlers.go` 的 `writeSharedFileContent` 早就复用了和
切片 35 认证态预览完全相同的白名单函数 `previewContentType`（`file_handlers.go`），
无条件按文件扩展名决定 `Content-Type`/`Content-Disposition`：命中白名单（图片/
视频/音频/PDF/文本类）就是真实类型 + `inline`，未命中一律 `application/
octet-stream` + `attachment`——这是 2026-09-09 那次 XSS 加固（`fix: 分享链接内容
接口按预览白名单限制 inline MIME 类型`）顺带做好的。也就是说，**分享内容接口本身
已经具备预览需要的全部能力，不需要任何后端改动**：`sharedFileHref(token,
segments)` 这个既有地址本身就能直接当 `<img>`/`<video>`/`<audio>`/`<iframe>` 的
`src`，也能直接 `fetch()` 读文本正文，和认证态预览用 `?disposition=inline` 参数
是同一个效果，只是这条路由没有查询参数、结果是无条件的。

### 1.3 决策

**范围：只加目录浏览页，不碰单文件分享**（已和你确认）。

**具体形状：和"全部文件"页面完全一致的视觉/交互**（复用切片 35 已确认的设计，不
重新设计）：文件名对可预览类型变成可点击按钮，"操作"列"下载"链接旁加一个"预览"
按钮，点击弹出同样结构的弹层（标题栏 + 内容区 + 关闭/下载按钮），支持图片/视频/
音频/PDF/文本五种形态、加载态、失败态、文本超限态。白名单（`previewKindOf`，
`web-ui/src/api/files.ts`）原样复用，不新增/不修改任何类型判断逻辑。

**不做**：不改现有"下载"链接的行为（这次之前，可预览类型点"下载"本来就会被浏览器
按 inline 处理、不一定触发保存对话框——这是 2026-09-09 那次加固引入的既有行为，
不是这次改动的范围，不在这次顺带"修"掉）。

### 1.4 项目边界

纯前端改动，不新增依赖、不新增页面、不改任何接口/数据库。

## 2. 原型

无需新走 `/design`——弹层结构、五种内容形态、各种状态文案，全部是切片 35 已经
确认并实现过一遍的设计，这里只是换一个数据来源（无认证的分享内容地址，而不是
认证态的 `/api/v1/files/{id}/content`），不引入任何新的视觉/交互形状。

## 3. 字段与状态

`SharedFolder.tsx` 新增和 `HomeShell.tsx` 预览部分同构的状态（`PreviewPhase`、
`previewItem`/`previewSegments`/`previewErrorMessage`/`previewText`），用
`segments.join("/")` 当异步竞态守卫的 key（分享清单不回传内部 id，见
`sharedItemResponse` 现有注释，没有 `node.id` 可用）。

`web-ui/src/api/publicShare.ts` 新增两个无认证版本的辅助函数，和 `api/files.ts`
里认证态的 `checkPreviewAvailable`/`fetchPreviewText` 一一对应，内部用普通
`fetch`（不带 cookie，和文件里 `fetchSharedFolder` 现有风格一致）替代
`adminFetch`：

- `checkSharedPreviewAvailable(token, segments)`：`HEAD` 探活，给图片/视频/
  音频/PDF 四类用。
- `fetchSharedPreviewText(token, segments)`：直接读正文，给文本类用。

`previewKindOf`/`PREVIEW_MAX_TEXT_BYTES`/`PREVIEW_GENERIC_ERROR` 直接从
`api/files.ts` 原样导入复用；`PREVIEW_STATUS_MESSAGES`（该文件内部未导出的
404/503 文案表）补一个 `export`，供新函数复用，避免复制一份文案。

## 4. 接口

不涉及。复用既有 `GET /public/s/{token}/{path...}`（HTTP_API.md §16.1/§16.2）。

## 5. 数据

不涉及。

## 6. 实现与验收

### 验收标准

- 打开一个目录分享链接，目录里放几种类型的文件（图片/视频/音频/PDF/白名单内的
  文本/不在白名单里的类型如 docx）。
- 白名单内类型：文件名可点击，"操作"列出现"预览"按钮，点击后弹层里能看到对应
  内容（文本类展示真实正文，其它类型用真实的 `<img>`/`<video>`/`<audio>`/
  `<iframe>` 加载真实字节）。
- 不在白名单内的类型：文件名不可点，没有"预览"按钮，只有"下载"，行为不变。
- 超过 2MB 的文本文件：点击后弹层直接显示"超过 2MB"提示，不发起内容请求。
- 分享链接失效/文件已被删除等场景：预览弹层能展示对应的失败态文案，不是白屏或
  控制台报错。
- 单文件分享链接的行为完全不变（不在这次范围内）。
