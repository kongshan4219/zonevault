# 切片 09：上传缓存（真实存储引擎接入·一期）

状态：验收通过，已合并 `main`。

上传先流式进入有容量限制的缓存和任务队列，缓存是暂存层。

## 1. 设计依据

同步请求流式写缓存并校验内容，再入任务队列。容量准入阻止缓存超过配额，不用全部文件入内存。
缓存按 `(sha256, user_id)` 命名，只允许用户自己的缓存命中前端免传，避免跨用户探测内容。
真实 zone 的跨用户去重属于[切片 10](10-zone-write.md)，缓存本身是临时且有界的。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/components/upload-panel.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

### 3.1 缓存配置

目录与容量由 `upload_cache` 配置，见[缓存部署](../deployment/upload-cache.md)。

### 3.2 准入与配额

先预留容量，流式暂存失败释放；计数器和实际文件需由启动对账重建。
启动对账按 `(sha256, user_id)` 物理文件去重计费，同一用户多条任务只计一次，
不同用户分别计费。对账仅在监听和后台工作启动前运行，不覆盖运行中的预留。

### 3.3 内容校验

服务端计算并校验 SHA256，不信任客户端仅声明的哈希；同用户内容复用缓存文件。

### 3.4 任务

任务字段见[`upload_tasks`](../schema/upload_tasks.md)。同一缓存可被多个任务引用，不能处理完一行就无条件删文件。

### 3.5 免传与失败

免传只检查自己的可用缓存；未命中走上传字节路径。重名、配额与哈希错误仍需独立校验。
HTTP 请求拥有尚未提交的暂存文件，后续 multipart 解析失败、字段错误、取消和提交失败
均执行暂存清理；删除失败由服务接管并继续计费和重试。每个请求只允许一个 `file` part，重复字段以 `INVALID_REQUEST` 拒绝，
不能覆盖并遗失前一个暂存路径。
对象提交与入队、免传引用和 worker 清理遵循统一的[缓存所有权契约](../engineering/upload-cache-ownership.md)。

### 3.6 前端状态

校验、上传、等待写入、完成、失败、超时未知分别展示。收到 202 不是已完成，
当前写入轮询见[切片 16](16-defer-file-commit.md)和[切片 46](46-upload-poll-timeout.md)。

## 4. 接口

当前接口契约：[7. 文件管理接口(`/api/v1/files/*`)](../http-api/07-files.md)。

原章节编号对应的内容统一在以上契约中维护：

- §4.1：`POST /api/v1/files/upload/commit`（新增）
- §4.2：`POST /api/v1/files/upload`（修改）
- §4.3：`GET /api/v1/files/{id}/content`（行为修改，路径/形状不变）
- §4.4：`POST /api/v1/files/{id}/move`、`DELETE /api/v1/files/{id}`

## 5. 数据

当前表结构：[`upload_tasks`](../schema/upload_tasks.md)。迁移约定见[结构变更](../schema/changes.md)。

原章节编号对应的内容统一在以上契约中维护：

- §5.1：新表 `upload_tasks`
- §5.2：启动时对账（决策 11）
- §5.3：`docs/SCHEMA.md` / `docs/DEPLOYMENT.md`

## 6. 维护约束与验证边界

缓存以用户与内容哈希隔离，任务仍可能共享同一缓存文件；最后一个引用任务结束后才能删除，见[切片 16](16-defer-file-commit.md)。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
