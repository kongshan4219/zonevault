# 接收、清理与提交回执的崩溃边界

[Issue #38](https://github.com/kongshan4219/zonevault/issues/38) 补充既有 M01–M03、M07–M11、M15–M16 的全服务时点。
本项沿用已批准的普通文件 zone、独立 SQLite/缓存和自有子进程验证，不改变产品行为、HTTP 契约、
数据库结构或持久化协议。无新依赖、无界面变化，不需要原型。用户验收与合并批准单独记录。
66 个场景的正式自验证、用户委托的 AI 验收及剩余限制见[执行结果](2026-10-17/crash-boundaries/results.md)。

## 执行与隔离

入口为 [storage-crash-boundaries.py](../../../scripts/storage-crash-boundaries.py)，复用
[原有全服务 fixture](../../../scripts/storage-failure-validation.py)。只用 Python 标准库；S3 请求由独立
SigV4 客户端发出，同步用例使用同一模拟实例的两个桶，不访问公网或真实设备。

```sh
env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp \
    TMPDIR=/srv/cache/zonevault-go-tmp \
    go build -buildvcs=false -tags zvfault -o build/zonevaultd-fault ./cmd/zonevaultd
python3 scripts/storage-crash-boundaries.py --out build/validation/crash-boundaries
```

输出目录必须不存在；`--case` 接受完整用例 ID 或分组前缀。禁止 `python -O`，不能绕过断言。
服务仅接受带 marker 的规范 fixture 路径、父控制器管道及 `127.0.0.1` 非零端口；Web 与 S3 端口必须不同。
普通构建忽略故障环境变量，删除包装直接调用标准库。真盘双标签入口仍只接受原有调用前/启动屏障，
不会接受本项的 SQL 屏障、部分写或软件 EIO。

父进程持有 fixture 锁和专项锁，记录父子 PID、启动标识及退出信号。屏障通过管道确定性通知，
仅终止本次创建的服务。失败时停止自己的实例并保留 fixture；成功时经正常接口删除本例数据、清空回收站、
手动 GC，核对队列/缓存/内容/zone 归零，再重启确认预算全额恢复，最后移除独立目录。

## 逐调用覆盖矩阵

“前/后”是应用调用或 SQL 返回边界，不是标准库、SQLite 或内核内部每个系统调用。
已有覆盖见 [2026-10-16 结果](2026-10-16/results.md)，以下 ID 对应脚本中的确定性场景。

| 实际调用与路径 | 原有覆盖 | 本项补充 |
| :--- | :--- | :--- |
| HTTP multipart / S3 UploadPart → `Upload.Stage` → `StageWriter.Write` | 暂存完成后 SIGKILL、软件写错误 | `receive-http` / `receive-s3`：声明 32,768 字节，只发送 8,192 字节，实际暂存 1,024 字节后 SIGKILL；S3 保留两个完整旧 part 作对照 |
| `discardOwnedLocked` → `os.Remove` | 请求取消、校验失败及权限失败组件测试 | `cache-discard-*`：错误 SHA-256 走实际请求关闭，删除前/后各中断 |
| `RetryCleanup` → `os.Remove` | 删除重试、所有权与预算组件测试 | `cache-retry-*`：先确定性注入清理 EIO，转交清理所有者后在重试删除前/后中断 |
| `FinishTask` → `RemoveFileIfExists` → `os.Remove` | 删除成功后业务屏障、权限失败 | `cache-file-*`：实际删除前/后，后屏障早于预算释放；`shared-cache-file-*` 追加同用户共享、跨用户独立缓存 |
| `FinishTask` → `DELETE upload_tasks` | DELETE 触发器失败 | `queue-delete-*` 前/后；`shared-queue-delete-*` 验证仍有共享任务时保留物理缓存 |
| `Reconcile` → 孤儿 `os.Remove` | 调用前 EIO 拒绝启动 | `startup-orphan-*` 前/后及 EIO；解除故障后重启 |
| `Reconcile` → 缺缓存任务 `DELETE upload_tasks` | 孤儿队列组件测试 | `startup-queue-*` 前/后及 EIO，缺文件源由前一次 `cache.removed` SIGKILL 产生 |
| GC 死账本 `DELETE zone_content_segments`、`DELETE zone_contents` | 两条 SQL 完成后屏障 | `gc-zone_content_segments-*` / `gc-zone_contents-*`：逐条 SQL 前/后 |
| 启动 pending 回滚的同两条 DELETE | M07 删除失败及共区保护组件回归 | `startup-pending-*`：每条 SQL 前/后及 EIO；pending 由跨 zone 写完、未提交内容时中断产生 |
| Abort / Complete → `cleanupMultipartParts` → 每个 part 的 `os.Remove`、会话目录 `os.Remove` | 正常路径及失败组件测试 | `abort-part-*` / `complete-part-*`：两个 part 各前/后；`*-directory-*`：目录前/后。Complete 只选 part 1，仍清理未选的 part 2 |
| Abort / Complete → `DELETE s3_multipart_parts`、`DELETE s3_multipart_uploads` | 正常会话删除 | `abort-s3_multipart_*` / `complete-s3_multipart_*`：每条 SQL 前/后 |
| 启动 `ResetAllMultipartUploads` 两条 DELETE | 正常启动清空 | `startup-s3_multipart_*`：每条 SQL 前/后及 EIO |
| 启动 `os.RemoveAll(multipart)` | 正常启动清空 | `startup-multipart-directory-*`：整个调用前/后及 EIO，未逐个覆盖其内部递归 unlink |
| Reset → `os.Truncate(path, 0)` | 原有 SIGKILL 前/后、软件 EIO、M07 共区保护 | 沿用既有用例与回归；本项所有实际 Reset 继续核查前置引用保护 |
| `CommitStaged` / `DiscardStaged` 中直接 `os.Remove` | fixture 低层辅助方法 | 不适用于生产上传；生产路径使用 `Upload.Commit` / `Upload.Close`，不作为新全服务调用 |

本矩阵聚焦上传缓存、分段会话、队列和内容账本的清理。同步目标/基线的管理级级联删除、
`prunePublications` 的孤儿回执删除沿用现有组件回归，本项未逐个中断，不能据此声称所有元数据清理均已穷举。

## 成功提交但未返回的证据

[数据库包装](../../../internal/database/database.go) 在真实 `sql.Tx.Commit` 或自动提交 `ExecContext`
成功后进入 `sqlite.commit.return` / `sqlite.exec.return` 屏障，业务调用者尚未获得返回值。
只对选中的 SQL 文本记录事件，不记录参数。返回屏障只允许进程中断，不伪造驱动提交失败。

| 用例 | 实际提交 | 独立连接的判定 |
| :--- | :--- | :--- |
| `receipt-queue` | 上传队列事务 COMMIT | 一条持久队列、对应物理缓存；预算尚未完成请求交接 |
| `receipt-content` | 内容 `status=committed` 自动提交 | committed 内容已可见，尚无新文件节点 |
| `receipt-file` | `CreateFile` INSERT 自动提交 | 新文件已可见，任务仍在；重启按至少一次消费处理同名冲突 |
| `receipt-overwrite` | `PutFile` UPDATE 自动提交 | S3 旧版本已经替换为新字节，任务仍在；重放不能回退旧内容 |
| `receipt-gc` | 单段位置 UPDATE 自动提交 | 同一 segment 的 zone/offset 已完整切换；按新位置读回内容，源仍可留下旧字节 |
| `receipt-sync-queue` | 同步任务与持久回执同一 COMMIT | 任务和 state=0 回执同时可见，task ID 相同 |
| `receipt-sync-file` | 条件文件发布与 state=1 回执同一 COMMIT | 新文件与成功回执同时可见，原队列仍在；重启重放不重复发布，后续同步无重复下载 |

事务内部分语句成功不能替代 COMMIT 成功；GC 位置切换本身是单条自动提交，不冒称整个 GC 的事务。
屏障处先用独立 SQLite 只读连接核对实际行、物理内容与位置，再 SIGKILL。首次恢复打开前复制 DB/WAL/SHM
成套取证并记录哈希，之后再执行应用启动路径。证据证明进程异常退出后的 SQLite 可见性与恢复，
不证明设备掉电耐久性，也未注入“提交成功但返回错误、同进程继续执行”的不同故障模型。

## 判定与边界

所有用例保留活动、回收站、跨用户去重、空文件、非对齐及跨 zone 内容，独立读取物理段并核对精确长度/SHA-256，
恢复后另经 HTTP 下载，手动 GC 后再次核对。死账本两条 DELETE 之间允许存在无段的无引用内容残行，
判定器须先证明活动/回收站均不引用该内容；任何存活内容缺段仍立即失败。

共享用例以三个任务、同用户一份及跨用户另一份缓存验证引用关系。启动屏障在 worker 与监听之前核对
物理缓存占用与重建预算；multipart 元数据与目录应全部清空。七种清理 EIO 都要求启动退出 1、Web/S3 均未监听。
至少一次消费允许已发布的普通上传重放产生同名失败消息；文件内容必须保持正确，不改变为恰好一次语义。

剩余未穷举范围包括 `RemoveAll` 内部递归系统调用、SQLite 驱动/内核内部的提交指令、任意并发交错、
提交后错误返回但服务继续运行，以及真实 I/O 故障和物理掉电。它们不能由本项的应用返回屏障替代。

[专项入口](../storage-failure-validation.md) · [缓存所有权](../upload-cache-ownership.md) · [验证方案](../../design/storage-failure-validation.md)
