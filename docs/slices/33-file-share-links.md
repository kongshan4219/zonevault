# 切片 33：文件分享链接（替代切片 29 公开链接机制）

状态：验收通过，已合并 `main`。

文件分享使用随机 token，支持有效期、撤销和重新生成。

## 1. 设计依据

### 1.1 授权能力

以不可猜测的随机 token 分享内容，不以文件 ID 直接公开。token 可以撤销或重新生成。

### 1.2 管理入口

生成、撤销和重生成由 Web 管理，匿名内容路由只有读取能力。

### 1.3 范围

单文件机制由[切片 34](34-folder-share-links.md)扩展到目录，不维护第二套授权。

### 1.4 旧机制替代

旧 `is_public` 和 `/public/files/{id}` 已移除，当前接口见[分享访问](../http-api/16-shared-content.md)。

### 1.5 迁移

迁移 0035 将旧公开文件转为永久 token 分享，不能丢弃原有公开状态。

### 1.6 单一活跃分享

每个节点至多一条分享，重生成使旧 token 立即失效；不引入多接收人、多链接管理界面。

### 1.7 有效期

默认永久，也可指定到期时间。过期按不存在返回 404，读时判断而非额外后台清理。

### 1.8 内容安全

改名移动不改变 token，删除节点使分享失效。MIME 与 inline/attachment 的安全白名单由当前分享接口维护。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/front/index.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

### 3.1 内存索引

`Node.Share` 与 `shareTokens` 反向索引受同一把锁保护；加载、生成、重生成、撤销和删除必须同步更新。

### 3.2 到期

记录不因到期立刻删除；列表和匿名请求每次检查有效期，过期视为未分享。

### 3.3 响应

节点带 `share` 对象或 null，`expiresAt: null` 表示永久；文件与目录都可以有分享，桶根目录例外。
字段与链接形式见[分享接口](../http-api/16-shared-content.md)。

### 3.4 展示

前端根据绝对到期时间计算相对文案，后端不保存“7 天”等预设选项。

### 3.5 重新生成

界面重生成保留当前到期时间，只换 token；换有效期先取消后重新生成。

### 3.6 弹窗

确认/生成中与已分享/重生成中/撤销中共用两套表单骨架，忙碌时禁用重复提交，失败保留错误和可重试状态。

## 4. 接口

当前接口契约：[7. 文件管理接口(`/api/v1/files/*`)](../http-api/07-files.md)、[16. 分享内容访问(独立路由,非 `/api/v1/`)](../http-api/16-shared-content.md)。

原章节编号对应的内容统一在以上契约中维护：

- §4.1：`POST /api/v1/files/{id}/share`（生成或重新生成分享链接）
- §4.2：`DELETE /api/v1/files/{id}/share`（取消分享）
- §4.3：`GET /public/s/{token}`（新增，无认证，替代切片 29 的 `/public/files/{id}`）

## 5. 数据

SQLite 当前结构由[切片 54](54-sqlite-metadata.md)建立基线；下列旧 SQL 定位仅供历史追溯，
运行时迁移见[结构变更](../schema/changes.md)。

当前表结构：[`file_shares`](../schema/file_shares.md)。迁移约定见[结构变更](../schema/changes.md)。

原章节编号对应的内容统一在以上契约中维护：

- §5.1：新表 `file_shares`
- §5.2：迁移 `internal/migrate/sql/0035_files_share_links.up.sql`
- §5.3：文件删除时联动清理 `file_shares`

## 6. 维护约束与验证边界

分享 token 是独立授权能力；账号禁用、内容删除、到期或撤销的行为以当前[分享契约](../http-api/16-shared-content.md)为准。迁移 0035 保留原公开文件的可分享状态并删除旧 `is_public` 列。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
