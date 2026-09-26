# 切片 11：后台看板

状态：验收通过，已合并 `main`。

后台看板聚合账号、设备、文件及上传队列统计。

## 1. 设计依据

看板展示可直接聚合的设备、用户、文件内容和上传队列信息，作为 `/admin` 落地页。
不引入主机监控系统；存储物理用量由[切片 14](14-zone-usage.md)独立查询，避免重扫描阻塞基本统计。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/admin/dashboard.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

### 3.1 页面状态

页面独立处理加载、刷新、成功、错误及会话失效。后台入口只提供给管理员，后端再次鉴权。

### 3.2 聚合口径

用户数/禁用/锁定/在线按[看板接口](../http-api/08-overview.md)的时间与去重口径计算；
文件数来自已发布节点，排队中内容只属于上传队列。逻辑字节和物理内容字节用于不同指标，不能混算。

### 3.3 文件与内容

文件节点无 pending/committed 状态；队列积压由 `upload_tasks` 的任务数与字节数表示。
物理 zone 写入进度另见[Zone 用量](14-zone-usage.md)。

## 4. 接口

当前接口契约：[8. 后台看板接口(`/api/v1/admin/overview`)](../http-api/08-overview.md)。

## 5. 数据

当前表结构：[`users`](../schema/users.md)、[`devices`](../schema/devices.md)、[`upload_tasks`](../schema/upload_tasks.md)、[`files`](../schema/files.md)。迁移约定见[结构变更](../schema/changes.md)。

## 6. 验收标准

核对聚合计数、时间边界、权限、空数据库与错误态；看板请求不能因后台真实写入等待全局写锁。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
