# 切片 16：文件延迟落库（推翻切片 10 的 pending 节点设计）

状态：验收通过，已合并 `main`。

真实内容写完后才创建文件节点，202 响应只表示接受上传任务。

## 1. 设计依据

先建立 pending 文件节点会把“内容未写完”的状态泄露到文件树，并让失败清理与目录操作相互耦合。
因此内容真正写好后才创建文件节点，`upload_tasks` 承载排队状态，`zone_contents` 承载写入意图。
HTTP 202 表示已接受请求，不表示持久内容已可读。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/components/upload-panel.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

### 3.1 文件节点

没有 `files.status`；文件节点创建时就持有 `content_id`，文件夹没有内容引用。
字段类型和空值规则见[`files`](../schema/files.md)。

### 3.2 任务路径

`upload_tasks.path` 是消费时的目标路径；上传时校验当前同名节点及排队任务，worker 发布时
仍须重新解析父目录、检查冲突，处理上传后目录被删改的竞态。

### 3.3 发布失败

新写内容发布失败走账本清理和受限回滚；去重命中的已存内容不能回滚或删除。任务释放缓存额度，
仅最后一个共享引用结束才删缓存文件。写入/发布失败记日志和站内消息，不自动重试；
缓存清理失败保留任务行并重试清理，遵循[缓存所有权契约](../engineering/upload-cache-ownership.md)。

### 3.4 启动对账

清理遗留 pending 内容账本，不再维护 `target_file_id` 及不存在的 pending 文件节点。
启动加锁顺序见[实例锁](../engineering/instance-lock.md)。
写入/清理可能遗留 pending 时，消费循环在下一轮分配前重试回滚，使瞬时 SQL 故障解除后能继续；
启动始终完整对账，正常空闲不反复扫描内容表。
零偏移 Reset 前必须核对同设备共区的其它内容账本；存在引用则保留物理字节，核对失败则保留意图并退避。
不能依赖尚未加载的文件树，不能把历史 pending 的零偏移等同于整区无人使用。

### 3.5 GC 引用

存在的文件节点就是已发布内容引用；GC 还须保留回收站持有的内容，见[切片 23](23-recycle-bin.md)。

### 3.6 上传面板

202 后进入 `writing`，按目标目录与名称轮询落地；命中才显示完成并刷新列表。
轮询间隔为 1.2 秒，当前上限 1500 次（30 分钟，见[切片 46](46-upload-poll-timeout.md)）。
超时进入 `unknown`，不自动重传；关闭面板或卸载组件取消轮询。

## 4. 接口

当前接口契约：[7. 文件管理接口(`/api/v1/files/*`)](../http-api/07-files.md)、[8. 后台看板接口(`/api/v1/admin/overview`)](../http-api/08-overview.md)。

## 5. 数据

SQLite 当前结构由[切片 54](54-sqlite-metadata.md)建立基线；下列旧 SQL 定位仅供历史追溯，
运行时迁移见[结构变更](../schema/changes.md)。

当前表结构：[`files`](../schema/files.md)、[`upload_tasks`](../schema/upload_tasks.md)。迁移约定见[结构变更](../schema/changes.md)。

原章节编号对应的内容统一在以上契约中维护：

- §5.1：`internal/migrate/sql/0011_files_drop_status.up.sql`
- §5.2：`internal/migrate/sql/0012_upload_tasks_drop_target_file_id.up.sql`

## 6. 维护约束与验证边界

- 0 字节内容不分配或写入 zone，记录零段内容账本，仍进行唯一可写设备的前置检查。
- 真实 zonefs 不能截断到任意非零偏移；回滚仅对 `Offset == 0` 且共区账本检查通过的段 Reset，其余残留由手动 GC 处理。
- `cleanupTask` 使用原子 `FinishTask`；引用查询、文件删除或任务删除失败时保留可恢复所有者。
- 内容发布失败不得破坏去重命中的已有内容。写入失败不重试，并通过[切片 24](24-write-failure-notifications.md)记录站内消息。
- 相关回归位于 `internal/zonewrite/alloc_test.go` 与 `service_test.go`；原始修复已完成用户真机验收。
- M07 的运行期重试、旧 pending 共区保护及故障边界见[存储故障专项](../engineering/storage-failure-validation.md)；新增修复尚待用户验收。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
