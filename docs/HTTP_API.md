# ZoneVault HTTP API

接口契约入口；前后端共同遵守。按接口组查看请求、响应与错误细节，相关设计与验证结论从
[功能目录](features/README.md)进入。接口定义不代表已经执行并通过验收。

Web JSON 接口、内容下载、分享入口和独立 S3 端点分别遵守各自的响应约定。

## 1. 通用约定

[查看本章](http-api/01-conventions.md)。

## 2. `POST /api/v1/auth/login`

[查看本章](http-api/02-login.md)。

## 3. `GET /api/v1/auth/session`

[查看本章](http-api/03-session.md)。

## 4. `POST /api/v1/auth/logout`

[查看本章](http-api/04-logout.md)。

## 5. 后台管理接口(`/api/v1/admin/*`)

[查看本章](http-api/05-admin-users.md)。

## 6. 设备发现与登记接口(`/api/v1/admin/devices/*`)

[查看本章](http-api/06-devices.md)。

## 7. 文件管理接口(`/api/v1/files/*`)

[查看本章](http-api/07-files.md)，包含目录、全局搜索分页及当前位置/完整路径。

## 8. 后台看板接口(`/api/v1/admin/overview`)

[查看本章](http-api/08-overview.md)。

## 9. 浅 GC 接口(`/api/v1/admin/gc/run`)

[查看本章](http-api/09-shallow-gc.md)。

## 10. Zone 用量接口(`/api/v1/admin/zones/usage`)

[查看本章](http-api/10-zone-usage.md)。

## 11. 深 GC 接口(`/api/v1/admin/gc/deep/*`)

[查看本章](http-api/11-deep-gc.md)。

## 12. `POST /api/v1/auth/change-password`

[查看本章](http-api/12-change-password.md)。

## 13. 失败消息通知接口(`/api/v1/messages/*`)

[查看本章](http-api/13-messages.md)。

## 14. S3 密钥与桶管理接口(`/api/v1/s3/*`)

[查看本章](http-api/14-s3-management.md)。

## 15. S3 原生协议端点(独立监听器,非 `/api/v1/`)

[查看本章](http-api/15-s3-protocol.md)。

## 16. 分享内容访问(独立路由,非 `/api/v1/`)

[查看本章](http-api/16-shared-content.md)。

## 17. S3 桶双向同步接口(`/api/v1/s3-sync/targets*`)

[查看本章](http-api/17-s3-sync.md)。

[返回文档目录](README.md)
