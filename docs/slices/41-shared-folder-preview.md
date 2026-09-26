# 切片 41：分享目录浏览页加入预览

状态：验收通过，已合并 `main`。

分享目录中的可预览文件复用既有预览交互，通过匿名分享内容路由读取。

## 1. 设计依据

### 1.1 解决的问题

目录分享浏览页 `SharedFolder.tsx` 使用与登录后文件列表一致的预览弹层。匿名访问仍受分享
令牌、有效期和子树边界约束；单文件分享直接使用浏览器原生内容展示。

### 1.2 内容读取与安全边界

`writeSharedFileContent` 复用 `previewContentType` 白名单：安全媒体类型 inline，代码与
文本强制 `text/plain`，HTML/SVG 和未知类型作为附件下载。匿名内容路由无须追加
`disposition=inline`，`sharedFileHref(token, segments)` 可直接作为媒体地址或文本读取地址。

当前“下载”链接也使用此内容路由，可预览类型可能直接在浏览器中打开，未承诺强制保存对话框。

### 1.3 决策

复用[切片 35](35-file-preview.md)的视觉和状态：可预览文件名及操作栏按钮打开弹层，覆盖
图片、视频、音频、PDF、文本、加载、失败与文本超限。类型白名单和文本上限统一复用
`web-ui/src/api/files.ts`，不维护另一份规则。

### 1.4 项目边界

纯前端改动，不新增依赖、不新增页面、不改任何接口/数据库。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/public/shared-folder.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

`SharedFolder.tsx` 维护和 `HomeShell.tsx` 预览部分同构的状态（`PreviewPhase`、
`previewItem`/`previewSegments`/`previewErrorMessage`/`previewText`），用
`segments.join("/")` 当异步竞态守卫的 key（分享清单不回传内部 id，见
`sharedItemResponse` 现有注释，没有 `node.id` 可用）。

`web-ui/src/api/publicShare.ts` 提供两个无认证版本的辅助函数，和 `api/files.ts`
里认证态的 `checkPreviewAvailable`/`fetchPreviewText` 一一对应，内部用普通
`fetch`（不带 cookie，和文件里 `fetchSharedFolder` 现有风格一致）替代
`adminFetch`：

- `checkSharedPreviewAvailable(token, segments)`：`HEAD` 探活，给图片/视频/
  音频/PDF 四类用。
- `fetchSharedPreviewText(token, segments)`：直接读正文，给文本类用。

`previewKindOf`/`PREVIEW_MAX_TEXT_BYTES`/`PREVIEW_GENERIC_ERROR` 直接从
`api/files.ts` 原样导入复用；`PREVIEW_STATUS_MESSAGES`作为导出的 404/503 文案表供两个页面复用，避免复制文案。

## 4. 接口

当前接口契约：[16. 分享内容访问(独立路由,非 `/api/v1/`)](../http-api/16-shared-content.md)。

## 5. 数据

当前表结构：[`file_shares`](../schema/file_shares.md)。迁移约定见[结构变更](../schema/changes.md)。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
