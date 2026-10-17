# Issue #33 模拟故障与 SIGKILL 结果

状态：2026-10-16 用户已验收本阶段实现与验证结果；Issue #33 已按用户批准的完成范围关闭，剩余缺口由下表的独立 Issue 跟踪。
开发分支为 `test/storage-failure-validation`；用户已明确批准合并、推送 main，交付状态见 Issue #33。本模拟阶段没有真实 HM-SMR/ZBD 写入、
挂载变更、物理掉电或用户服务操作。没有新增备份恢复、冗余、自动 GC 或持久化协议。

本页记录模拟阶段；之后完成的实际 zonefs 容量及只读拒写/Reset 验证见[M17/M18 真机结果](real-device/results.md)。

## 结论与证据入口

- **M07 两项缺陷已复现并修复**；修复前四个子例失败，修复后包括历史共区残留在内的专项回归通过。
- **34 个独立全服务用例通过**：20 个实际子进程 SIGKILL、14 个软件错误注入。
  数据均在普通文件模拟 zone，不能据此声称真实 I/O 故障或物理掉电通过。
- 精确长度及 SHA-256、活动/回收站与跨用户引用、段位置、物理占用、队列、缓存预算均已核对；
  记录并检查了 **159 次 Reset 尝试前的账本保护**，包括失败注入及清理阶段。
- `make test`、`make build`、相关包与 `zvfault` 构建回归通过；全部自有实例与 fixture 已清理。

机器可读证据为 [cases.jsonl](cases.jsonl)：首行为汇总，其余每行一个完整用例，包含精确时点事件、
父进程记录的 PID/启动标识/退出信号、HTTP/GC 返回、重启前后快照、失败消息、Reset 检查及清理。
[manifest.json](manifest.json) 固定源码 SHA-256、二进制 SHA-256、基线及门禁；
[cleanup.json](cleanup.json) 记录 34 个正式用例和 4 个调试残留的最终清理证明。
[postflight.json](postflight.json) 记录清理后无专项残留目录/进程、共享缓存仍有约 15.8 GiB 可用空间。
[SHA256SUMS](SHA256SUMS) 覆盖本目录证据。SQLite 主库/WAL/SHM 在杀进程后、恢复前成套复制取证，
归档大小和 SHA-256；独立库、测试账号及会话不提交到仓库，检查后随 fixture 删除。

## M07 缺陷与修复

基线为 `9bbbd70fc2e0b4afa179dc886ff9e95fbc7f316e`。使用正常上传所有权入口、生产消费路径和 SQL 触发器，
没有移除唯一索引、手工删队列或靠人工拼接证明生产可达性。

| 缺陷 | 修复前证据 | 当前处理 |
| :--- | :--- | :--- |
| 内容提交失败后队列停滞 | committed UPDATE 被拒绝后解除故障，0 字节及 4,097 字节任务下一轮均撞 pending 的 `(sha256,size_bytes)` 唯一键 | 写入/清理可能遗留 pending 时，下一轮分配前恢复；失败退避并保留意图。启动始终完整对账，正常空闲不反复扫表 |
| 旧 pending 误 Reset 后来内容 | 写失败先 Reset，段 DELETE 失败留下 pending；后来任务正常发布。重启后后来内容从 4,097 字节变成 0 字节 EOF；活动和回收站均复现 | 所有生产回滚在零偏移 Reset 前检查同设备共区其它账本；存在引用保留物理字节，查询失败不 Reset、不删意图；不依赖尚未加载的文件树 |

失败最小证据见 [m07-before.log](m07-before.log)，测试补丁见 [m07-reproducer.patch](m07-reproducer.patch)。
复现二进制由上述基线 `git archive` 加该补丁构建，哈希见 manifest。当前回归位于
[failure_recovery_test.go](../../../../internal/zonewrite/failure_recovery_test.go)，还覆盖部分段 INSERT、
共区历史残留、核对 SQL 失败、满区队列保留、截短缓存拒绝发布及 GC 位置 SQL 失败。
修复是防止后续误 Reset，不提供已丢失内容的恢复能力。

## 故障时点覆盖

用例 ID 与 [方案矩阵](../../../design/storage-failure-validation.md) 一致；下表的“通过”只覆盖列出的注入。
所有服务用例均经真实迁移、实例锁、启动对账、文件树加载和 worker 路径；Python 标准库 HTTP 客户端
独立下载并计算 SHA-256。子进程到达屏障后才发 SIGKILL，不靠随机等待猜窗口。

| 范围 | 本阶段实际运行 | 结果与边界 |
| :--- | :--- | :--- |
| M01 缓存空间/写入 | 准入与预留回归；普通文件写入 1,024 字节后注入 ENOSPC、零字节后注入 EIO | 无队列或新文件发布，清理及预算归零；是软件 errno，不是 ext4 真耗尽 |
| M02 暂存与 rename | 暂存关闭后、rename 后且队列提交前 SIGKILL | 启动清孤儿，未入队新上传不发布 |
| M03 队列与计费交接 | 提交成功而预算交接前 SIGKILL；另以 3 个任务、同用户共享及跨用户两份缓存 SIGKILL | 队列重建后继续消费；共享例启动计费为 131,074 字节（两份 65,537 字节），不是三份 |
| M04 分配不足 | 4 个模拟 zone 全满；已有零/多设备和对齐空间回归 | 保留队列及缓存，已提交字节不变；显式 GC 释放本例空间后消费成功 |
| M05 意图账本 | 内容/第一段/第二段 INSERT 错误；内容行后、各段 INSERT 后 SIGKILL | 不提前发布；重启回滚部分意图并消费；非零偏移存活内容保留 |
| M06 zone 追加 | 零/4,096/61,440 字节后 EIO、短写、第二段 EIO、零偏移 EIO；部分写及各段写后 SIGKILL | 返回错误的新任务按既有消息/丢弃语义结束；SIGKILL 的已入队任务恢复消费；非零尾部可留孤儿 |
| M07 提交/清理 | 上节两项复现与修复回归；额外历史共区残留及查询错误 | 通过；不再以单个零偏移记录推定 Reset 安全 |
| M08 发布边界 | 内容 committed 后、文件发布后且清理前 SIGKILL | 已发布内容保留；发布后重复消费会因同名冲突产生一条失败消息，内容仍正确，是现有至少一次语义 |
| M09 缓存/任务清理 | 删除缓存后、删除任务前 SIGKILL；既有 DELETE/权限/共享所有权回归 | 重启清孤儿任务；不重复退还预算 |
| M10 启动对账 | 孤儿删除注入 EIO，子进程退出 1 且未监听；截短缓存回归 | 解除故障后正常启动。17 字节缓存按声明 8,193 字节暂计费，消费以短读拒绝，不把 Reconcile 当内容校验 |
| M11 SQLite | 原生页数上限 SQLITE_FULL、只读、锁等待、取消、sample 表事务中 SIGKILL；上传/GC 提交后由上列服务用例覆盖 | 已提交状态保留、未提交事务不部分可见；integrity_check=ok；不是文件系统/WAL 实际 ENOSPC |
| M12–M13 GC 准入 | 既有身份断链、缺内容账本、查询失败、目标不足、源排除与孤儿候选回归 | 通过；不可凭错误身份继续迁移或 Reset |
| M14–M15 GC 迁移 | 源读取 EIO、目标首/次段部分写 EIO、位置切换前软件错误及真实 SQL 触发器；目标部分写、UPDATE 前/后及第二段 UPDATE 后 SIGKILL | 保留未切换的源位置，已切换段使用完整新位置；所有基线活动/回收站/跨用户内容均可读 |
| M16 GC 清账/Reset | 清死账本后、Reset 前后 SIGKILL，Reset 注入 EIO | Reset 前无引用；失败不虚增回收成功数，残留由显式 GC 回收 |

基线数据包含空文件、4,097 字节活动文件、5,003 字节回收站文件、65,537 字节跨 zone 文件及跨用户去重引用。
每个故障例均先核对基线；杀进程后先取证，再启动对账；恢复后先核对回收站账本读取，再还原并通过 HTTP 下载。
例如 M06 部分写 SIGKILL 后保留了 4,096 字节非零尾部孤儿，只有后续显式 GC 才回收，不能把启动对账写成自动 GC。

## 可重复执行与门禁

只使用已存在的 Go、Python 标准库，不新增依赖。普通构建的故障环境变量无效，
`TestOrdinaryBuildIgnoresFaultEnvironment` 验证此边界；故障构建拒绝错库、错缓存、非 loopback 监听和软链接 zone。

在仓库根目录运行：

```sh
env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp TMPDIR=/srv/cache/zonevault-go-tmp \
  go build -buildvcs=false -tags zvfault -o build/zonevaultd-fault ./cmd/zonevaultd
python3 scripts/storage-failure-validation.py --binary build/zonevaultd-fault --out build/storage-failure-validation/new-run
```

`--out` 使用新目录；`--case 07` 可单独运行某编号。脚本只创建随机的 `zvtest-fault-*`，
持有 fixture 锁及共用专项锁，使用 16 个 64 KiB 普通 zone 文件、4 MiB 缓存并要求至少 8 GiB 可用空间。
不接受真实设备或既有生产配置参数。失败会停止自有实例、保留本例证据与目录，禁止无差别删其它 fixture。

本次门禁日志：[相关故障/所有权/GC 测试](component-tests.log)（41 个顶层测试）、
[全量 make test](make-test.log)、[make build](make-build.log)、[故障构建测试](fault-build-tests.log)。
Python 语法解析、文档路径/章节/入口核对和 `git diff --check` 亦已完成。
未修改 HTTP API、SQLite schema 或前端行为，无 UI 原型/截图门禁。

## 保留缺口

| 未测范围 | 状态与所需条件 |
| :--- | :--- |
| 缓存与 SQLite/WAL 实际文件系统 ENOSPC | 本阶段未覆盖；[Issue #35 的独立验证](../2026-10-17/filesystem-enospc/results.md)已补齐限容镜像实际 ENOSPC，2026-10-17 重跑 6/6 通过用户委托的 AI 验收 |
| M19 实际介质/链路 I/O 错误 | [Issue #36](https://github.com/kongshan4219/zonevault/issues/36)：后续已补充[固件 UNC 读取证据](../2026-10-17/media-io/results.md)；用户确认无外部装置，物理链路/自然介质及写入/Reset 故障仍未验证，不能由相邻场景替代 |
| M20 单盘或整机物理掉电 | [Issue #37](https://github.com/kongshan4219/zonevault/issues/37)：供电控制与现场恢复条件未证实。单盘授权不扩展到整机或共享控制器上的其它磁盘 |
| multipart 接收中 SIGKILL、清理调用边界、SQLite COMMIT 回执丢失 | 本阶段只有组件回归或相邻边界证据；[Issue #38 的后续验证](../2026-10-17/crash-boundaries/results.md)补充接收、应用删除前后及真实提交成功但未返回的窗口。仍未穷举驱动/内核内部时点，不把触发器失败称为成功提交回执丢失 |
| 掉电后的内容耐久性 | 随 [Issue #37](https://github.com/kongshan4219/zonevault/issues/37) 跟踪；O_DIRECT 写返回、输入流哈希、SQLite 提交和 SIGKILL 均不证明盘内缓存耐久；当前未增加 fsync 或改变提交/Reset 协议，相关取舍须另行确认 |

用户已验收本阶段完成范围，批准 #33 关闭及合并、推送 main。#35、#36 状态以其独立结果为准；
#36–#38 的剩余缺口不能由模拟通过或父 Issue 关闭抵消。

[专项入口](../../storage-failure-validation.md) · [方案](../../../design/storage-failure-validation.md) · [Issue #33](https://github.com/kongshan4219/zonevault/issues/33)
