# 旧切片文档索引

日常开发从[功能与设计依据](../features/README.md)按主题进入，流程见[需求驱动的开发流程](../development-workflow.md)。
本页保留旧编号的检索与链接兼容，不再用于安排新任务，也不新增或补齐编号。

尚未迁移的正文继续维护有效行为、设计理由与验收结论；已有状态描述的是原有交付范围，不能
替代新变更的验证。迁移后沿旧入口的链接阅读现行说明，规则见[迁移约定](../maintenance/documentation.md#旧切片文档的迁移)。

## 基础与账号

- [00 · Schema 引导与启动校验](00-schema-bootstrap.md)
- [01 · 登录](01-login.md)
- [02 · 默认首页导航壳](02-home-shell.md)
- [03 · 会话恢复](03-session-restore.md)
- [04 · 后台管理控制台](04-admin-console.md)
- [05 · 管理员权限保护](05-super-admin-protection.md)
- [12 · 管理员解锁](12-admin-unlock.md)
- [15 · 普通管理员用户列表可见范围收紧](15-admin-list-scope.md)
- [19 · Web 端修改密码](19-web-change-password.md)
- [30 · 局域网 HTTP 兼容修复](30-lan-http-support.md)
- [38 · 停用账号阻断已有会话](38-disabled-account-session-revocation.md)
- [49 · 会话过期行清理](49-session-expiry-sweep.md)
- [54 · SQLite 元数据库切换](54-sqlite-metadata.md)

## 设备、内容写入与回收

- [06 · 设备发现与登记](06-device-discovery.md)
- [07 · 设备格式化](07-device-format.md)
- [09 · 上传缓存（真实存储引擎接入·一期）](09-upload-cache.md)
- [10 · zone 写入](10-zone-write.md)
- [11 · 后台看板](11-admin-dashboard.md)
- [13 · 浅 GC](13-shallow-gc.md)
- [14 · Zone 用量卡片](14-zone-usage.md)
- [16 · 文件延迟落库（推翻切片 10 的 pending 节点设计）](16-defer-file-commit.md)
- [17 · 深 GC](17-deep-gc.md)
- [18 · 孤儿 zone 回收](18-orphan-zone-reclaim.md)
- [24 · 写入失败消息通知](24-write-failure-notifications.md)
- [32 · Zone 无效数据可见性](32-zone-invalid-data-visibility.md)
- [44 · 存储用量统计 + 回收站保留策略](44-storage-stats-and-trash-retention.md)
- [45 · GC 执行进度条](45-gc-execution-progress.md)
- [46 · 上传落地轮询延长超时](46-upload-poll-timeout.md)
- [47 · 单实例锁](47-single-instance-lock.md)

## 文件、搜索与分享

- [08 · 文件浏览器](08-file-browser.md)
- [20 · 文件列表分页 / 无限滚动切换](20-file-list-pagination.md)
- [21 · 目录上传](21-directory-upload.md)
- [22 · 文件列表批量操作](22-batch-file-operations.md)
- [23 · 回收站](23-recycle-bin.md)
- [28 · Range 部分读取](28-range-reads.md)
- [29 · 文件公开链接（图床场景）](29-public-file-links.md)
- [33 · 文件分享链接（替代切片 29 公开链接机制）](33-file-share-links.md)
- [34 · 目录分享链接](34-folder-share-links.md)
- [35 · 文件预览](35-file-preview.md)
- [41 · 分享目录浏览页加入预览](41-shared-folder-preview.md)
- [42 · 文件列表搜索 / 排序 / 类型筛选](42-file-list-search-sort-filter.md)
- [43 · 全局跨目录搜索](43-global-file-search.md)
- [52 · Web 下载补 `ETag`](52-web-download-etag.md)
- [53 · Web 目录与多选文件打包下载](53-web-archive-download.md)

## S3 协议与同步

- [25 · S3 端点与桶绑定](25-s3-endpoint-and-buckets.md)
- [26 · S3 对象读写](26-s3-object-read-write.md)
- [31 · S3 桶级公开读](31-s3-bucket-public-read.md)
- [36 · S3 桶双向同步](36-s3-bucket-sync.md)
- [37 · S3 定时同步](37-s3-scheduled-sync.md)
- [39 · S3 分段上传](39-s3-multipart-upload.md)
- [40 · S3 同步列表页自动刷新](40-s3-sync-list-auto-refresh.md)
- [50 · 解绑存储桶时联动删除同步目标](50-bucket-unbind-sync-cascade.md)
- [51 · S3 同步拉取方向的大对象](51-sync-large-object-pull.md)

## 测试工程

- [48 · 测试 fixture 提速](48-test-fixture-speedup.md)

[功能与设计依据](../features/README.md) · [返回文档目录](../README.md)
