# 切片 34：目录分享链接

状态：验收通过，已合并 `main`。

目录分享允许匿名在分享子树内浏览和下载，不能越出分享根。

## 1. 设计依据

### 1.1–1.4 范围与模型

复用节点的 token 分享机制扩展目录，不复制一套公开权限表。匿名访问只能在该分享根的子树内解析。

### 1.5 递归浏览

允许进入子目录，提供正式匿名浏览页而不是原始文件名列表；访问者需要面包屑、空态和错误态。

### 1.6 桶根目录

绑定为桶根的目录禁止单独分享，避免与桶级公开读重叠；前端禁用操作，后端校验 `FOLDER_BOUND_AS_BUCKET`。

### 1.7 共同规则

有效期、撤销和重生成沿用[切片 33](33-file-share-links.md)。目录分享内容随子树变化动态解析，
不能越出根目录；分享目录内预览由[切片 41](41-shared-folder-preview.md)定义。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/public/shared-folder.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

### 3.1 节点

复用 `Node.Share`，文件与文件夹均可有分享。桶根校验前后端一致。

### 3.2 路径解析

`ResolveSharedPath` 从 token 对应根逐级解析路径，返回 root 与 target。空路径指向根，
不存在的路径、越界路径和穿过文件继续下钻都拒绝；不能用用户目录树外的任意 ID 替代路径。

### 3.3 URL

文件链接进入 `/public/s/{token}`，目录浏览页进入 `/shared/{token}`；后者以匿名内容接口取目录 JSON。

### 3.4 浏览页

独立 `/shared/:token/*` 路由不依赖登录恢复；目录清单包含 `rootName`，用于根面包屑。
路径分段编码，下载与预览都不能逃离分享子树；正常、空态、失效与网络错误分别显示。

## 4. 接口

当前接口契约：[7. 文件管理接口(`/api/v1/files/*`)](../http-api/07-files.md)、[16. 分享内容访问(独立路由,非 `/api/v1/`)](../http-api/16-shared-content.md)。

原章节编号对应的内容统一在以上契约中维护：

- §4.1：`GET /public/s/{token}` 与 `GET /public/s/{token}/{path...}`（改造，替代原来的单一文件字节流路由）
- §4.2：`POST/DELETE /api/v1/files/{id}/share`（行为扩展，路径和方法不变）

## 5. 数据

当前表结构：[`file_shares`](../schema/file_shares.md)。迁移约定见[结构变更](../schema/changes.md)。

## 6. 维护约束与验证边界

分享路径逐级限制在分享根子树。绑定为桶根的目录禁止单独分享，`FOLDER_BOUND_AS_BUCKET` 返回 400；目录清单保留 `rootName` 供面包屑展示。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
