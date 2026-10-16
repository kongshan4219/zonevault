# Issue #33 M17/M18 真机验证结果

状态：2026-10-16 用户已验收 4 项真机验证、门禁与清理结果；Issue #33 已按用户批准的完成范围关闭，剩余缺口由下列独立 Issue 跟踪。
开发分支为 `test/storage-failure-validation`，真机验证提交 `ef29400`，基于 M07 修复提交 `3d85b0f`；用户已明确批准合并、推送 main，交付状态见 Issue #33。
本阶段实际写入已授权 HM-SMR 盘、临时切换 zonefs 只读并恢复、执行显式 GC/Reset；使用独立配置、
SQLite、缓存、端口和账号。没有读取生产配置或正式库，没有停止或改动用户实例，未操作其它块设备、宿主服务或电源。

## 结果与范围

| 用例 | 实际故障与观测 | 恢复判定 |
| :--- | :--- | :--- |
| M17 单区容量 | 实际 `AppendFrom` 将第 3 顺序区写到 **268,435,456 字节**，再追加 4,096 字节，内核返回 **EFBIG / errno 27**；写指针仍为满区，整区 SHA-256 与填充数据一致 | 其它活动/回收站内容不变；启动保留可解释的整区孤儿，随后显式 GC 回收。只证明单区容量边界，不代表整盘满或端到端分配耗尽 |
| M18 上传打开 | 分配到第 2 区非零偏移后，在 `OpenFile` 前屏障切只读，实际返回 **EROFS / errno 30**；无新文件发布，失败任务及缓存按现行规则清理并有写失败消息 | 只读期间另一个 12,345 字节任务保留队列/缓存，worker 日志证明已因不可写退避；恢复挂载、启动对账后预算精确计入 12,345 字节，随后正常消费并逐字节读回 |
| M18 GC 目标打开 | 已选源/目标位置，目标 `OpenFile` 前切只读，实际返回 **EROFS / errno 30** | GC 报 `failed=true`、回收数/字节均为 0；源映射与存活字节保持完整。恢复后手动 GC 成功迁移，读回活动/回收站/跨用户引用均一致 |
| M18 GC Reset | 存活段已迁移且位置已提交，源第 0 区没有段引用；`Truncate(0)` 前切只读，实际返回 **EROFS / errno 30** | GC 报失败且回收数/字节为 0；新位置可完整读取，源仍满且作为孤儿保留。启动没有自动 Reset；恢复后显式 GC 成功回收 |

以上是**真实盘上的实际文件系统错误**。没有伪造 errno，没有 SIGKILL，没有介质/链路故障或物理掉电。
探针控制文件中的旧动作名 `kill` 在本阶段只表示管道暂停；父进程均放行调用，实例退出记录均为
`SIGTERM (15)`，不能把该字段误解为执行过 SIGKILL。普通模拟入口及前一阶段结论见[模拟结果](../results.md)。

只读期间 HTTP 下载按现有设备状态规则返回 `503 CONTENT_UNAVAILABLE`，即使区内字节仍完整。
本次先按账本直接读取并核对 SHA-256，恢复原可写状态后再核对 HTTP 下载；回收站内容先在保留状态
核对，再经正常还原接口下载。没有为了测试通过修改下载契约、提交顺序、fsync 或持久化协议。

## 身份、独占与数据判定

- 执行前按[设备专项身份](../../../../development.md#本机真实设备)比对 WWN、序列号、型号、
  host-managed 类型及 zone 几何，通过 by-id 定位当前设备，不将 `/dev/sda` 名称视为授权。
- 原挂载为 `rw,noatime,errors=remount-ro`，51,632 个顺序区全部为空。持有性能专项锁、设备专项锁和
  fixture 锁；每例及每次 remount 前后重查设备身份、块设备 holders、相关进程和 `/proc/*/fd`、cwd/root。
  最初及最终 `fuser` 仅有内核挂载；未发现用户活动实例或外部占用。
- 切只读前无打开的写句柄。GC 可以保留**本实例的源区只读句柄**；校验其 PID、路径及 FD flags，
  不把它与外部占用或写句柄混同。停止自己的实例后再次核对独占，再恢复原挂载参数。
- 每例使用独立 `zvtest-real-fault-*` 配置、真实迁移 SQLite、512 MiB 缓存及随机回环端口。
  只写有限测试区，实际使用第 0–3 区；最大观测占用 **805,314,560 字节**。共享缓存保留至少 8 GiB 空闲，
  未填满缓存 SSD、整盘或额外创建 loop/dm/镜像文件系统。
- 基线包括 64 MiB 活动文件、8 MiB + 123 字节回收站内容、4,097 字节非对齐尾部、空文件、
  256 MiB + 4,097 字节跨区文件、跨用户去重引用。填充后彻底删除填充文件构造 GC 候选。
- 在故障前、调用屏障、故障后、启动对账后、手动 GC 后及清理时，核对精确长度和完整 SHA-256，
  files/trashed_files → committed 内容 → 稳定设备 → 分段、无错误重叠、对齐边界、物理占用与孤儿、
  队列/缓存、启动预算和 SQLite `integrity_check=ok`。实际 `blkzone report` 写指针与 zonefs 文件大小逐区一致。
- 最终 4 例共记录 **14 次 Reset 尝试前的账本保护**（包括错误和清理）；有存活引用的源区不会 Reset。

## 证据与清理

[机器证据](cases.jsonl)首行为汇总，其后为 4 个完整用例，包含时点事件、实际 errno、HTTP/GC 结果、
前后内容清单、位置账本、队列/缓存、预算、内核 zone report、挂载与占用快照、PID/启动标识/退出信号。
重复的成功缓存分块写事件按次数/字节数聚合；所有屏障、错误和 Reset 核对事件保留，原 trace 的 SHA-256
及本地忽略目录路径一并记录。
[构建清单](manifest.json)固定源码及二进制 SHA-256；[清理证明](cleanup.json)覆盖正式用例和调试期间的全部
**9 个自有真机 fixture**，包括两次测试器断言中止后的独立复核与清理。

两次中止分别来自“只读期间仍要求 HTTP 下载成功”和“将 GC 源只读句柄视为禁止占用”。
前者按现有 503 契约修正判定，后者改为精确校验本实例只读 FD；两者均未发现存储内容损坏，
也不计入最终 4 项通过数。第一个中止尚未保留临时清理凭据，仅在该独立测试库重置临时账号后执行清理；
后续控制器把清理凭据限制在 0700 fixture 内的 0600 文件，不归档凭据或整库。

最终所有本轮实例退出、配置/库/WAL/缓存目录删除、活动/回收站/内容账本/队列及测试区占用归零，
512 MiB 缓存预算全部归还；[最终只读检查](postflight.json)确认原挂载恢复、无真机 fixture 或顺序区残留。
SMART 总体健康为 PASSED；本轮筛选的设备/zonefs 内核日志为空。这些健康查询不构成硬件故障或掉电验收。
原始 SQL 文件和临时账号不入库，归档证据见 [SHA256SUMS](SHA256SUMS)。

## 可执行入口与门禁

[真机控制器](../../../../../scripts/storage-real-failure-validation.py)和
[M17 追加工具](../../../../../scripts/storage-real-append.go)仅用于这块已授权盘。
真机服务必须显式 `zvfault,zvreal` 双标签构建，启动前验证父进程、专用目录及设备稳定身份，
保留真实 sysfs/挂载扫描器，禁止格式化命令。真实探针只允许调用前/启动屏障，软件错误和部分写注入会在写前拒绝。
原 `zvfault` 模拟构建仍拒绝真实环境，普通构建不读取故障环境，ELF 中无探针或真盘守卫实现符号。

```sh
env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp \
  go build -buildvcs=false -tags zvfault,zvreal -o build/zonevaultd-real-fault ./cmd/zonevaultd
env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp \
  go build -buildvcs=false -o build/storage-real-append scripts/storage-real-append.go
env PYTHONDONTWRITEBYTECODE=1 python3 scripts/storage-real-failure-validation.py \
  --binary build/zonevaultd-real-fault --helper build/storage-real-append \
  --out build/storage-real-failure-validation/new-run
```

需要当前授权盘空闲、固定几何/布局和可执行只读检查及 remount 的 sudo 权限。`--out` 必须为新目录；
`--case` 可选单例。失败停止自己的实例、恢复本轮改变的挂载并保留现场；后续可用同一命令的
`--cleanup-result <失败用例/result.json>` 与新 `--out`，重新核对独占后只清理该 fixture，不重新注入故障。
不得绕过外部进程占用检查或清理不明数据。此脚本不进入普通 `make test` 的硬件依赖。

本次[相关回归](relevant-tests.log)、[make test](make-test.log)、[make build](make-build.log)通过；
[模拟 M06 部分写 SIGKILL 回归](synthetic-regression.json)再次通过，证明共用判定器及原模拟入口仍可运行。
另完成 5 个[父控制器占用检查](host-guard-tests.json)、Python 语法、文档链接/章节及 diff 空白检查。
没有新增依赖、HTTP API、表结构或界面，不需要 UI 原型或截图。

## 仍保留的缺口

- [Issue #35](https://github.com/kongshan4219/zonevault/issues/35)：缓存与 SQLite/WAL 所在文件系统的实际 ENOSPC。M17 仅证明单区容量边界，不代表整盘耗尽。
- [Issue #36](https://github.com/kongshan4219/zonevault/issues/36)：M19 介质/链路 EIO；受控装置和相应隔离条件仍未落实，M18 的 EROFS 不能替代。
- [Issue #37](https://github.com/kongshan4219/zonevault/issues/37)：M20 物理掉电；没有单盘/整机断电证据，不从 O_DIRECT、SQLite 提交或正常重启推断掉电耐久。
- [Issue #38](https://github.com/kongshan4219/zonevault/issues/38)：前阶段未穷举的 multipart 接收中 SIGKILL、清理系统调用边界及 SQLite COMMIT 回执丢失。

用户已验收当前完成范围，批准 #33 关闭及合并、推送 main；以上缺口继续保持未测，后续 Issue 仍开放。

[专项入口](../../../storage-failure-validation.md) · [方案](../../../../design/storage-failure-validation.md) · [Issue #33](https://github.com/kongshan4219/zonevault/issues/33)
