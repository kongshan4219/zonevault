# 切片 02：默认首页导航壳

状态：验收通过，已合并 `main`。

登录后进入文件管理外壳，公共导航和用户操作由外壳承载。

## 1. 设计依据

共享外壳负责导航、上传面板、用户菜单和退出登录，内容视图按路由切换。
早期占位入口已由文件、后台、回收站和 S3 切片实现，不再保留“即将开放”的功能草稿。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/front/index.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 已确认的决策

- 路由采用[切片 04](04-admin-console.md)的 React Router 方案。
- 管理员身份由服务端返回，前端仅控制入口展示；权限仍由 Handler 校验。
- 列表/网格是展示偏好，文件行为见[切片 08](08-file-browser.md)。
- 侧栏存储用量按[切片 44](44-storage-stats-and-trash-retention.md)展示，不虚构配额。

## 4. 字段与状态

用户菜单展示真实用户名及角色，管理员可进入后台。退出登录请求结束后回到登录页，
刷新时重新查询会话。当前页面、目录、搜索筛选和上传队列分别持有状态，避免导航相互覆盖。

## 5. 接口

当前接口契约：[3. `GET /api/v1/auth/session`](../http-api/03-session.md)、[4. `POST /api/v1/auth/logout`](../http-api/04-logout.md)。

## 6. 数据

当前表结构：[`sessions`](../schema/sessions.md)。迁移约定见[结构变更](../schema/changes.md)。

## 7. 验收标准

回归关注普通用户/管理员的入口差异、登出、刷新恢复、列表/网格切换与窄屏布局。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
