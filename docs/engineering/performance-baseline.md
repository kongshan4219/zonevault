# 实际负载性能基线

状态：标准矩阵、资源预算和测试观测方式已获用户确认；工具、项目门禁及合成/真机小数据量烟测通过。
正式性能矩阵尚未完成；用户于 2026-10-16 确认允许后台换入、仍要求入场无换出。
前两轮完整，第三轮进行中，已保留 164 / 201 项完成、完整性通过且清理成功的结果。
用户于 2026-10-16 确认总执行预算扩展为 14 小时、累计下载为 768 GiB，写入仍为 256 GiB。
旧协调器在原 10 小时上限停止新负载并完成清理；续跑继承全部已用预算和有效结果。
流式记录修正及会话中断恢复均保留独立来源，不改写原始失败证据；服务二进制保持一致。
用户验收尚未完成。跟踪 [Issue #31](https://github.com/kongshan4219/zonevault/issues/31)，
负载定义见[方案](../design/workload-performance-baseline.md)，统计与完整性口径见
[测量方法](../design/workload-performance-baseline/measurement.md)。不设置未经依据确认的性能达标线。

正式测量发现的大子树删除失败由 [Issue #34](https://github.com/kongshan4219/zonevault/issues/34)
跟踪：100k 子树生成的 SQL 参数数超过 SQLite 上限。失败现场完整性正常，已保留原始证据并通过
正常 API 按子节点优先顺序清理。专项工具采用这个清理顺序；产品删除逻辑尚未修复，不能将工具
清理成功作为缺陷验收。以下 2026-10-15 烟测结论仅描述当时的小数据量验证。

## 执行结论（2026-10-15）

执行代码为 `53d0202cf978a30d2fa27e62331e8ab27c051ad1`，最终证据记录的 Git 工作区干净。
分支为 `test/workload-performance-baseline`。本机 Ryzen 7 9700X、约 7.4 GiB RAM；SQLite 与
缓存位于 `/srv/cache` 的 ext4 SSD，真机内容位于授权的 HSH721414ALN6M0 / zonefs。
完整机器、版本和二进制哈希见[环境清单](performance-baseline/2026-10-15/environment.json)。

| 范围 | 实际结果 |
| :--- | :--- |
| 项目门禁 | 相关包测试、新增工具/观测 race、`make test`、`make build` 及 `zvperf` 构建通过；[验证证据](performance-baseline/2026-10-15/validation.json) |
| 合成工具烟测 | 64 个普通 zone 文件；8×4 KiB 上传全部发布、哈希与 Range 通过；32 条有效内容引用、深度 8 的路径、搜索分页与账号隔离通过；[汇总](performance-baseline/2026-10-15/synthetic-smoke.json) |
| 真机工具烟测 | 稳定身份匹配后在 51,632 个顺序 zone 上执行同样的小负载，8 个任务均完成，无失败或未完成；[汇总](performance-baseline/2026-10-15/real-smoke.json) |
| 正式矩阵 | 最新正式入口复核（15:03–15:04 UTC）可用内存约 2.142–2.196 GiB，容量门槛满足，但 60 秒内发生换入 446 页、换出 0 页，仍未满足无 swap I/O 条件；未发出正式负载请求；[复核证据](performance-baseline/2026-10-15/resource-recheck.json) |
| 清理 | 自有实例已退出，无 `zvtest-perf-*` 残留；所有 51,632 个顺序 zone 为空，缓存计费和内容文件归零；SQLite `integrity_check=ok` |

烟测是单次工具正确性检查，不能给出标准矩阵的吞吐、尾延迟、波动、观测开销或瓶颈结论。
原始数据中的小样本耗时保留供复核，不作为性能成绩。真实内容新写入为 32 KiB；manifest 中较大的
`reservedWriteBytes` 还包含深 GC 的保守预扣预算，并不表示实际搬移了这些字节。
目前未从这些烟测发现需要另开 Issue 的产品缺陷；正式负载下的缺陷发现仍未完成。

[归档索引与未关闭事项](performance-baseline/2026-10-15/result.json)及
[摘要校验和](performance-baseline/2026-10-15/SHA256SUMS.json)随文档提交。
原始证据包为本机 `build/performance-baseline/issue-31-evidence-2026-10-15.tar.gz`，128,912 字节，
SHA-256 `561cd51901ff371149e6b47b0ec93ef175b96dbc8eaadcbd92f5a6a97689e882`；未上传远端。
资源恢复后继续标准矩阵、三次重复及普通构建对照，再形成瓶颈和适用范围结论。无需重新确认已经
批准的设备操作或方案；Issue 保持开放，尚未进行用户验收或合并。

最新资源复核在文档提交 `c869ee7ebb9d5455d7c6955b8bab41c8117669fa` 的干净工作区执行，使用上述同一
代码版本的已验证构建。设备身份、空 zone、活动进程及缓存盘余量检查通过。用户要求尝试清理内存后，
对项目构建产物和 Go 构建缓存发出 `POSIX_FADV_DONTNEED` 文件页回收请求，未删除文件、停止应用或
更改全局内存设置；未观察到即时可用内存的明显增益。后续容量门槛满足，但仍有换入活动，不能宣称
测量资源条件全部通过。这次没有启动测试实例、创建 fixture 或写入设备；本地清理及复核证据包路径
与哈希见复核证据，原烟测证据包保持原样。正式性能结果、重复波动和瓶颈结论仍待执行。

## 构建与运行

入口是 [scripts/performance-baseline.go](../../scripts/performance-baseline.go)，实现位于
[internal/perfbaseline](../../internal/perfbaseline)。使用现有 Go 标准库及仓库依赖，不安装新的压测工具。
先执行项目门禁，再构建两个待测服务与协调器；测量期间不运行测试、构建或 profile。

```sh
make test
make build
env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp TMPDIR=/srv/cache/zonevault-go-tmp \
  go build -tags zvperf -buildvcs=false -o build/zonevaultd-perf ./cmd/zonevaultd
env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp TMPDIR=/srv/cache/zonevault-go-tmp \
  go build -tags zvperf -buildvcs=false -o build/zvperf-run scripts/performance-baseline.go
```

默认只显示矩阵，不启动实例或创建数据库。`-execute` 才执行。默认 `-mode both` 串行执行合成、
真机及真机普通构建对照，共用 14 小时、读写字节预算；M 和 L 只在独立合成环境执行。
每次重复按固定种子排列场景，并将实际顺序存入 `order-r*.json`。M 的并发档位按重复次数轮换。

```sh
./build/zvperf-run
./build/zvperf-run -profile smoke -mode synthetic -execute
zvperf_log="build/performance-$(date -u +%Y%m%dT%H%M%SZ).log"
nohup ./build/zvperf-run -execute > "$zvperf_log" 2>&1 < /dev/null
```

长时间测量把 stdout/stderr 直接写入独立文件，避免终端或工具连接消失后丢失进度输出管道。
监控读取该日志和场景证据；连接恢复后先按命令、PID 与启动时间核对既有进程，不能重复启动。
`nohup` 不替代正常清理或资源保护。原运行若缺少最终清单，不能直接当作已结束运行续跑；先确认
自有进程已退出、fixture 已清理，再在独立目录核验完整场景、原始记录与累计预算。无法证明完整性
或预算时保留为未完成证据，不自动补写成功。恢复目录必须说明重建字段、依据和时间计量边界。

| 参数 | 含义 |
| :--- | :--- |
| `-mode both / synthetic / real` | 环境选择；真实环境只接受文档已授权的稳定设备身份 |
| `-profile standard / smoke` | 标准实验 / 小规模工具自检；烟测结果不能作为性能基线 |
| `-cases '正则'` | 场景选择，例如 `'^W-4096-c4$'`；过滤后的执行只是对应子集 |
| `-repetitions 1..3` | 默认 3 次；少于 3 次不能声称已测重复波动 |
| `-binary`、`-ordinary-binary` | 默认 `build/zonevaultd-perf` 与 `build/zonevaultd`，记录二进制 SHA-256 |
| `-plain -mode real` | 单独运行普通构建对照；配合 `-binary build/zonevaultd` |
| `-out` | 必须不存在的新证据目录，默认 `build/performance-baseline/<UTC>-<环境>-<profile>` |
| `-carry-budget-from <已结束运行目录>` | 显式继承累计预扣读写和已执行时间；全部 fixture 重新创建 |
| `-resume-from <已结束运行目录>` | 自动继承预算，只复制同矩阵、同服务二进制且完成并清理成功的证据；失败场景重新执行 |
| `-accounted-cleanup-time <Go duration>` | 把额外恢复清理的实际耗时计入累计十四小时预算，不能为负 |
| `-cleanup-retained <场景证据目录> -execute` | 核对自有 fixture 标记、路径、账号、锁及设备身份后，通过正常 API 恢复清理；不计为性能测量 |
| `-summarize <证据目录>` | 只读取原始 JSONL 重算汇总、波动及哈希，不启动服务 |

分拆多次调用时须合并核算整个专项的时间与字节预算；使用 `-carry-budget-from` 或 `-resume-from`
显式继承前轮预算，额外清理另计时。续跑核对来源校验和，复制文件而不建立硬链接；每个复用场景的
`provenance.json` 保留来源提交和运行清单哈希，源证据不改写。混合负载沿用原校准到达率。
不要用多次重跑绕过已确认的总预算。正式执行需要宿主进程可见的 `/proc`，以及 `/srv/cache`
和授权 zone 文件的读写权限；在仅能看到沙箱进程的环境中不能声称已排除用户实例。

## 负载与结果解释

- 上传、下载、列表、搜索、删除、回收站和 GC 均通过独立 `net/http` 客户端走真实 TCP。
  流式 AES-CTR 数据由对象种子确定，SHA-256 独立计算；正式上传不自动重试 `CACHE_BUSY`。
- 元数据场景在自有服务停止后批量插入，引用已正常上传的 4 KiB 内容池。文件大小一致、修改时间
  分布在 1,000 个秒级取值；大小排序包含大量同值，不能外推成任意大小分布的排序成绩。
  100k 元数据节点不表示执行过 100k 次上传。分页逐一核对名称、ID 和类型，并核对账号隔离。
- W 分开保存 HTTP 接受、轮询排空上界和精确发布阶段。R 的校验、预热与计时分开；达到字节上限
  时输出实际时长，不声称持续运行满 120 秒。1 GiB 对象另测跨 256 MiB 边界的 Range。
- R 数据预置按每批最多 32 个对象或 256 MiB 顺序提交，每批排空后继续；超过该批字节数的单个
  跨 zone 对象独立提交，仍受缓存总预算限制。避免每个小对象都重复等待空队列轮询；GC 源布局
  准备仍逐个排空，计时负载不变。完整预置数据读回校验之后才预热与测量。
- X/G 按固定到达时间投递；在途工作者不足时记录 `CLIENT_SATURATED`，与实际发出请求的错误率
  分开。上传速率由第一次试跑及每窗口 1 GiB 预算决定，同环境/zone 数的后续重复复用该速率。
  该码表示非阻塞派发时没有就绪接收者，也包含窗口初始工作者尚未就绪的调度影响，不能直接
  解释为服务端容量不足；零时刻的未发出记录保留，不能删掉后宣称完全按计划发出了请求。
  未发出组的 `scheduledMS` 只到派发失败决策时刻，并无完成响应。
- GC 用正常上传和删除形成八个满 zone，保留回收站和跨账号引用，校验 50% 阈值边界。
  `gc-progress.jsonl` 保留完整终态；HTTP 200 中的 `failed`/`error` 仍然判为失败。
  已回收 zone 可以被并发上传再次使用，最终长度不能单独证明 Reset 没有发生。
  慢读者诊断同样预扣累计读预算，`diagnostic/slow-download` 的总耗时包含持有响应、读回及等待
  GC 收尾；它不是常规下载带宽或纯 HTTP 响应耗时。读保护等待和 GC 执行耗时由阶段事件另行给出。
- L 使用另外一个真实迁移的独立文件库，报告 1/4/16 写者、1 秒读快照及外部写锁注入。
  它不是自然 HTTP 负载成绩，不改变运行时 `busy_timeout=5000`。
- B 的重复内容从空数据集开始突发，实际去重命中以 `contentCommitKinds` 的 `deduplicated` 事件
  计数为准。内容相同不代表所有请求都已获准入或命中去重；该场景没有预置热内容或另行测量热去重吞吐。
  停止提交后的恢复证据是排空及缓存配额归零，没有额外的恢复后上传窗口。

## 观测边界

`zvperf` 标签提供阶段事件、连接池统计和每秒采样，只在带项目 fixture 标记的
`/srv/cache/zonevault-sqlite-tests/zvtest-*` 下启用。校验在连接业务库前执行，拒绝数据库、
缓存及观测目录的软链接别名。合成 scanner 只接受该 fixture 内的 sysfs、mounts 和 zone 目录。
普通构建不读取这些环境变量，不提供新的 HTTP 接口或运行配置项。

| 证据 | 解释 |
| :--- | :--- |
| `requests.jsonl` | 每次请求开始、首字节、完成、状态、字节和错误；超时/取消标记右删失 |
| `events-*.jsonl`、`stages.json` | 入队、消费、内容提交、节点发布、清理、GC 读/写锁阶段及 Reset |
| `samples-*.jsonl` | 服务 heap、goroutine、GC pause、队列、缓存计费、读写连接池和 SQL 累计统计 |
| `host-samples.jsonl` | 服务/客户端 `/proc`、主机 CPU/内存/swap/PSI、块设备 I/O、DB/WAL 大小；缓存每 10 秒盘点 |
| `resources.json` | 分开给出计时请求跨度和 `wholeScenario` 场景采样区间；后者从首次启动和登记之后开始，包括负载准备、排空和校验，不包括 fixture 创建、首次启动和采样停止后的 API 清理。零采样意味着未知，瞬时峰值可能高于一秒采样峰值 |
| `requests-swap.jsonl`、`swap-activity.json` | 每请求按相邻采样区间标记换入、换出或覆盖不足，并单列分组统计。v2 标签用 `line` 关联原始 `requests.jsonl` 的一基行号，字段为 `class/covered/in/out`，同时保存原始文件哈希；旧 v1 文件嵌入完整请求。重叠不能归因于服务端 |
| `summary.json/csv`、`variation.json` | 独立运行的统计及重复波动；N<100 不报 p95，N<1000 不报 p99，不平均百分位数 |
| `objects*.json`、`dataset*.json`、`integrity*.json` | 数据生成依据、逐对象读回、节点引用与只读 SQLite 完整性核对 |
| `cleanup.json`、`processes.jsonl` | 自有实例、最终 zone 与缓存状态、fixture 是否删除 |
| `aggregation.json` | 离线聚合器、代码来源与时间；未完成或未清理成功的场景保留原始结果，但不计入重复波动 |

SQL `exec`、`begin`、`commit` 等耗时含各自调用中的等待；`query_open` 只计打开结果集，
`row_scan` 只计扫描，不是完整查询生命周期。SQL 错误统计也会包含预期的 `sql.ErrNoRows`，
须与 BUSY/LOCKED、取消单独解释。读写池 WaitCount/WaitDuration 是 Go 连接池排队，不能当作
SQLite 引擎锁等待。成功语句内部的 busy 等待不能从总耗时中精确拆分。
L 场景从 `sqlite-samples.json` 内的主机样本生成同样的换页标签。较早运行只在自然窗口采样，
外部锁注入的覆盖不足仍保留，不推定为零换页；当前工具在整个诊断期间连续采样，执行内存、数据库、
盘余量、其他测试/服务及记录错误保护，失败或取消时也保存样本。不同运行以来源版本和实际采样范围为准。

主结果标明观测构建；普通构建仅在真机做 W 1 MiB/C=1、4、X 4+4 和深 GC 对照，
普通构建没有合成 scanner 注入。普通构建的发布时刻只有批次排空/列表观测上界。
合成 zone 是 SSD 上的普通文件，其扫描、页缓存及介质行为不能代表 HM-SMR。
CPU/磁盘的原始计数需按采样区间差分；磁盘统计包括宿主其他进程的流量。
汇总按 PID 和启动时间区分进程 CPU/I/O 计数；CPU tick 须按原测量主机的 `CLK_TCK` 换算，
磁盘 sector 固定按 512 字节解释，不能把物理盘、分区和映射层的计数相加。SQL 和连接池只对
可累加计数相减，不把累计最大值解释成区间最大值。普通构建缺少发布事件时，事件终态计数标为
未知，实际完成状态仍由对象和完整性证据确定。

`stages.json.gcWorkloadWindows` 只关联正式计时 GC，列触发前、读保护等待、写锁等待、执行及恢复
窗口；普通构建只能给出 GC HTTP 请求边界。延迟按发起窗口分组，保留跨窗口请求的完整耗时；
完成吞吐把完整成功响应字节归入完成窗口，不表示线上字节在该窗口内传完。跨界请求数另外列出。
SQLite 诊断的 `wholeScenario.byPhase` 按有采样的窗口汇总同进程 CPU/I/O、数据库文件和连接池；
较早运行的外部锁注入缺少连续资源采样，不能把这段未知开销填为零。

请求在线直接写完整 JSONL，不在协调进程中保留所有请求副本。离线按行读取，只保留计算精确分位数
所需的数值，仍使用 nearest-rank，不做请求抽样。每场景的 1 GiB 证据预算分配为原始请求最多
512 MiB、行号标签最多 384 MiB，其余留 128 MiB；不扩大既定资源预算。触及上限会停止并标记失败，
截断场景不计为有效重复。日志与聚合器改动记入执行来源，不能把旧日志缺失补写成完整请求。

## 保护与清理

正式测量要求可用内存至少 2 GiB，连续 60 秒无 swap-out，且没有其他 ZoneVault 服务、Go
测试或构建；运行中执行已确认的内存、RSS、磁盘余量及字节预算保护。烟测只验证工具，使用更小
数据量和独立的 512 MiB 内存起点，并明确标记为非性能结果。两者均不停止用户应用来腾资源。

用户已确认允许入场窗口的主机后台换入；这是一台有其他应用的共享主机，不能宣称隔离、零换页成绩。
原始主机采样保留完整累计计数。聚合按两个相邻采样之间的换页增量标记与其时间区间重叠的请求，
同时保留全体与分组统计；无完整采样覆盖的请求单列，不能当作未受影响。分组吞吐使用该组样本首尾
时间跨度，不代表仅在换页活跃期间的吞吐；短窗口不足两个采样时不推断零换页。

协调器持有专项锁和 fixture 锁。真实磁盘按 WWN、序列号、型号、几何和空 zone 状态定位，
不依赖 `/dev/sda` 名字，不初始化或格式化设备。配置、口令、账号和数据库均为本轮独立创建，
不读取仓库根 `config.json` 或正式业务库。

退出时先等待队列和 GC，关闭本轮读取，按正常 API 删除数据、清空各测试账号回收站并手动浅 GC；
核对 zone 与缓存后 SIGTERM 自有实例，执行只读 `integrity_check`，复制证据后删除 fixture。
离线造数失败后也先恢复自己的实例完成清理。无法确认 GC 终态时保留实例和现场，不能通过删库
掩盖未完成操作；查看 `cleanup.json` 后处理，禁止在仍有测试或 GC 时运行 `make test-clean`。

证据目录不包含明文口令/Cookie，生成 `SHA256SUMS`。小型汇总与校验结论提交到工程文档，原始
请求与采样留在已忽略的 `build/`；只保存在本机时不得声称已远端归档。测试通过、工具烟测、正式
测量和用户验收分别记录；未经用户验收批准不合并 `main`、不关闭 Issue。

因工具修正需要重跑时，使用 `-carry-budget-from <已结束运行目录>` 继承累计预扣读写字节和已执行时间，
保留来源 manifest 哈希。该选项仅继承预算，全部数据与实例重新创建；不复用、覆盖旧测量结果。
链式重跑从最近一次带累计预算的运行继承，不将各轮累计值重复相加。全量门禁和工具开发时间不计入测量预算。

[工程目录](README.md) · [SQLite 约束](sqlite.md) · [fixture 隔离](sqlite-fixtures.md)
