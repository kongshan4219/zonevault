# 功能与设计依据

按功能主题定位当前行为、设计理由与验证结论；接口、数据和部署细节仍由各自规范定义。
新增说明按主题命名，复杂变更按[开发流程](../development-workflow.md)形成设计，不新增切片编号。

下列部分说明仍位于 `docs/slices/`，迁移前继续维护其有效正文与验收结论；已被替代的设计沿
文内链接阅读现行说明。文件名中的编号只用于兼容旧引用，不表示任务顺序或新的开发单位。
迁移方式见[文档维护](../maintenance/documentation.md#旧切片文档的迁移)，按旧编号查找可用
[旧切片索引](../slices/README.md)。

## 基础与账号

| 主题 | 行为与设计依据 |
| :--- | :--- |
| 登录与会话 | [登录](../slices/01-login.md)、[会话恢复](../slices/03-session-restore.md)、[停用账号](../slices/38-disabled-account-session-revocation.md)、[会话清理](../slices/49-session-expiry-sweep.md) |
| 管理与权限 | [管理控制台](../slices/04-admin-console.md)、[管理员保护](../slices/05-super-admin-protection.md)、[管理员解锁](../slices/12-admin-unlock.md)、[用户列表范围](../slices/15-admin-list-scope.md)、[修改密码](../slices/19-web-change-password.md) |
| 导航与浏览器环境 | [首页导航](../slices/02-home-shell.md)、[HTTP/HTTPS 边界](../deployment/http-https.md) |
| 元数据库 | [SQLite 运行约束](../engineering/sqlite.md)、[结构与迁移](../SCHEMA.md)、[切换设计与验收](../slices/54-sqlite-metadata.md) |

接口从 [HTTP API](../HTTP_API.md) 的登录、会话与后台管理章节进入。

## 设备、写入与回收

| 主题 | 行为与设计依据 |
| :--- | :--- |
| 设备管理 | [发现与登记](../slices/06-device-discovery.md)、[格式化](../slices/07-device-format.md)、[部署与设备要求](../deployment/devices.md) |
| 上传与落地 | [上传缓存](../slices/09-upload-cache.md)、[zone 写入](../slices/10-zone-write.md)、[文件延迟落库](../slices/16-defer-file-commit.md)、[落地轮询](../slices/46-upload-poll-timeout.md) |
| 故障与消息 | [缓存所有权与恢复](../engineering/upload-cache-ownership.md)、[写入失败消息](../slices/24-write-failure-notifications.md)、[存储故障专项验证](../engineering/storage-failure-validation.md) |
| 用量与可见性 | [后台看板](../slices/11-admin-dashboard.md)、[Zone 用量](../slices/14-zone-usage.md)、[无效数据](../slices/32-zone-invalid-data-visibility.md)、[存储统计与回收站保留](../slices/44-storage-stats-and-trash-retention.md) |
| 手动 GC | [浅 GC](../slices/13-shallow-gc.md)、[深 GC](../slices/17-deep-gc.md)、[孤儿 zone](../slices/18-orphan-zone-reclaim.md)、[执行进度](../slices/45-gc-execution-progress.md) |

真实设备与服务操作遵守 [AGENTS.md §6](../../AGENTS.md#6-真实环境安全)；测试环境选择见
[开发环境](../development.md#开发环境)。

## 文件、搜索与分享

| 主题 | 行为与设计依据 |
| :--- | :--- |
| 文件浏览与操作 | [文件浏览器](../slices/08-file-browser.md)、[列表分页](../slices/20-file-list-pagination.md)、[目录上传](../slices/21-directory-upload.md)、[批量操作](../slices/22-batch-file-operations.md)、[回收站](../slices/23-recycle-bin.md) |
| 搜索与筛选 | [列表搜索、排序与类型](../slices/42-file-list-search-sort-filter.md)、[全局搜索与完整路径](global-search.md)、[设计依据](../design/global-search-navigation.md) |
| 下载与预览 | [Range 读取](../slices/28-range-reads.md)、[文件预览](../slices/35-file-preview.md)、[下载 ETag](../slices/52-web-download-etag.md)、[目录与多选打包下载](../slices/53-web-archive-download.md) |
| 分享 | [文件分享](../slices/33-file-share-links.md)、[目录分享](../slices/34-folder-share-links.md)、[分享页预览](../slices/41-shared-folder-preview.md) |

接口见[文件管理](../http-api/07-files.md)和[分享访问](../http-api/16-shared-content.md)，界面参考见
[原型说明](../prototypes/README.md)。

## S3 协议与同步

| 主题 | 行为与设计依据 |
| :--- | :--- |
| 端点、密钥与桶 | [端点与绑定](../slices/25-s3-endpoint-and-buckets.md)、[桶级公开读](../slices/31-s3-bucket-public-read.md)、[部署](../deployment/s3.md) |
| 对象读写 | [对象读写](../slices/26-s3-object-read-write.md)、[分段上传](../slices/39-s3-multipart-upload.md)、[协议范围](../http-api/15-s3-protocol.md) |
| 双向与定时同步 | [双向同步](../slices/36-s3-bucket-sync.md)、[定时同步](../slices/37-s3-scheduled-sync.md)、[R2 公网验证](r2-s3-compatibility.md)、[部署](../deployment/s3-sync.md) |
| 同步状态与生命周期 | [列表自动刷新](../slices/40-s3-sync-list-auto-refresh.md)、[解绑联动](../slices/50-bucket-unbind-sync-cascade.md)、[大对象拉取](../slices/51-sync-large-object-pull.md) |

## 跨模块机制

- 模块与代码位置：[架构概览](../architecture.md)。
- 启动互斥：[单实例锁](../engineering/instance-lock.md)。
- SQLite fixture、浏览器证据等共同约束：[工程目录](../engineering/README.md)。
- 设计、确认和验证状态的表达：[开发流程](../development-workflow.md#状态与证据)。

[返回文档目录](../README.md)
