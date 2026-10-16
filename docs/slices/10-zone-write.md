# 切片 10：zone 写入

状态：验收通过，已合并 `main`。文件 pending 节点设计已由[切片 16](16-defer-file-commit.md)替代。

按 zone 顺序分配并写入内容，文件节点的发布时机由切片 16 确定。

## 1. 设计依据

| 原决策号 | 当前约束与理由 |
| :--- | :--- |
| 1–2 | 每轮写入必须恰有一个已登记且实时 `status=ok` 的设备；不引入多设备分配与故障转移 |
| 3 | 按 zone 编号顺序分配，对齐追加；文件可跨 zone，小文件可共享剩余空间，避免整 zone 浪费 |
| 4 | 内容账本的 pending/committed 状态兼作写入意图；回滚边界见[切片 16](16-defer-file-commit.md) |
| 5 | 真实 zone 按 SHA256 + 大小跨用户去重；前端免传仍只检查本人缓存 |
| 6 | `files` 保存用户节点，内容账本保存物理内容，多节点可引用同一内容 |
| 7 | 单一全局写锁串行化真实写入与分配，细分 zone 锁不能为单游标分配带来有效并发 |
| 8 | Web 请求先入队、后台写入；用户文件节点在写完后创建，见[切片 16](16-defer-file-commit.md) |

浅/深 GC 分别由切片 13、17 定义，均由管理员手动执行。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/components/upload-panel.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

### 3.1 持久化架构

`files` 是邻接节点表，文件夹也持久化，内存树是其运行时镜像。移动目录只改自身父节点，
不级联改写子孙路径字符串，避免整路径存储带来的写放大。

### 3.2 文件节点

当前字段见[`files`](../schema/files.md)。根目录使用全零 UUID 哨兵，使同目录名称唯一索引
能够保护根目录重名；不使用唯一索引允许重复的 NULL 父节点。`files` 已无 `status` 字段。

### 3.3 内容账本

[`zone_contents`](../schema/zone_contents.md) 与[分段表](../schema/zone_content_segments.md)兼作
写入意图和成功内容账本。挂载点不持久化，读取时按设备身份实时解析。

### 3.4 上传任务与节点关联

不再提前创建 pending 文件，`target_file_id` 已删除。worker 用任务 `path` 在发布时解析
当前父目录并检查冲突，具体见[切片 16 §3](16-defer-file-commit.md)。

### 3.5 消费与恢复

重试缓存清理、按需恢复遗留 pending → 取最早任务 → 查已提交内容去重 → 必要时分配段、插 pending 账本、写入并校验 → 提交内容 →
创建文件节点 → 清理任务与最后一份共享缓存。失败恢复不破坏已被其它文件引用的去重内容。
启动先取得[实例锁](../engineering/instance-lock.md)，再对账并处理遗留 pending 内容。
非零偏移不能 truncate 回退，详见[切片 16](16-defer-file-commit.md)。

### 3.6 Zone 分配

不另存持久化游标。每次扫描 `seq/`、按编号排序，从有剩余空间的 zone 开始分配；zone 文件
大小是当前写入进度的依据。代价是扫描开销，收益是避免游标与物理写指针脱节及恢复时双重维护。

### 3.7 唯一可写设备

每轮按设备身份重新探测；当前正常设备数不等于 1 时保留任务并等待后续轮次，不盲写登记时的旧路径。

## 4. 接口

当前接口契约：[7. 文件管理接口(`/api/v1/files/*`)](../http-api/07-files.md)。

原章节编号对应的内容统一在以上契约中维护：

- §4.1：文件响应不再含 `status`；当前发布规则见[切片 16](16-defer-file-commit.md)
- §4.2：`GET /api/v1/files/{id}/content`（下载）行为改写

## 5. 数据

SQLite 当前结构由[切片 54](54-sqlite-metadata.md)建立基线；下列旧 SQL 定位仅供历史追溯，
运行时迁移见[结构变更](../schema/changes.md)。

当前表结构：[`files`](../schema/files.md)、[`zone_contents`](../schema/zone_contents.md)、[`zone_content_segments`](../schema/zone_content_segments.md)。迁移约定见[结构变更](../schema/changes.md)。

原章节编号对应的内容统一在以上契约中维护：

- §5.1：`internal/migrate/sql/0007_zone_contents.up.sql`
- §5.2：`internal/migrate/sql/0008_zone_content_segments.up.sql`
- §5.3：`internal/migrate/sql/0009_files.up.sql`
- §5.4：`internal/migrate/sql/0010_upload_tasks_add_target_file_id.up.sql`
- §5.5：典型查询
- §5.6：`docs/SCHEMA.md` 影响预告

## 6. 维护约束与验证边界

写入真实顺序 zone 使用 `O_DIRECT`，缓冲区地址、长度与偏移均须对齐。合成普通文件验证不能证明真实 zonefs 允许缓冲写。非零偏移不能通过 truncate 回退；恢复边界见[切片 16](16-defer-file-commit.md)。

实际单区容量 EFBIG、上传调用前只读 EROFS、队列保留与恢复后的精确读回证据，见
[M17/M18 真机验证](../engineering/storage-failure-validation/2026-10-16/real-device/results.md)；不代表整盘耗尽、介质 EIO 或掉电耐久通过。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
