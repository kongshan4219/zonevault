# 存储故障专项验证

状态：2026-10-16 已完成现状分析、只读环境检查和[验证方案](../design/storage-failure-validation.md)，
方案待审阅；本专项尚未实现新增测试或执行故障注入。跟踪入口为
[Issue #33](https://github.com/kongshan4219/zonevault/issues/33)，不得据此关闭 Issue。
分析基线为 `9bbbd70fc2e0b4afa179dc886ff9e95fbc7f316e`，工作分支为 `test/storage-failure-validation`。

## 现有覆盖与证明范围

下表是源码及既有验收记录核对，**不是本轮重新运行通过的测试清单**。

| 机制 | 已有测试或记录 | 尚缺的专项证据 |
| :--- | :--- | :--- |
| 缓存接收、交接、清理 | [lifecycle_test.go](../../internal/uploadcache/lifecycle_test.go) 的 INSERT/DELETE 触发器、权限失败、取消和清理重试；[receipt_lifecycle_test.go](../../internal/uploadcache/receipt_lifecycle_test.go) 的事务回执 | rename、队列提交、预算交接、删除之间的真实进程中断；实际文件系统耗尽 |
| 启动缓存对账 | [uploadcache_test.go](../../internal/uploadcache/uploadcache_test.go) 的孤儿文件/任务和锁文件保留；[reconcile_budget_test.go](../../internal/uploadcache/reconcile_budget_test.go) 的共享计费 | 子进程重启全链路、截短缓存与声明大小差异、孤儿删除失败时不监听 |
| zone 分配与回滚 | [alloc_test.go](../../internal/zonewrite/alloc_test.go) 的空间不足、非零偏移不截断；[service_test.go](../../internal/zonewrite/service_test.go) 的短源读取、发布失败、pending 对账 | 部分写成功后 EIO、内容提交失败后继续消费再重启、真实 zone 容量边界 |
| 深 GC | [deepgc_test.go](../../internal/zonewrite/deepgc_test.go)、[storage_safety_test.go](../../internal/zonewrite/storage_safety_test.go) 的目标不足、源排除、孤儿尾部、源读取权限失败 | 目标写入/位置切换/Reset 时点中断，活动及回收站内容逐文件精确长度和 SHA-256 |
| Reset 与身份保护 | [gc_test.go](../../internal/zonewrite/gc_test.go) 的合成文件权限导致 Reset 失败；[legacy_identity_safety_test.go](../../internal/zonewrite/legacy_identity_safety_test.go) 的断链和 SQL 失败拒绝 GC | 真实文件系统 Reset 失败，以及 pending 启动回滚与后续存活段共区 |
| SQLite | [database_test.go](../../internal/database/database_test.go) 的 `max_page_count`、只读、锁等待、取消；[crash_test.go](../../internal/database/crash_test.go) 的子进程 SIGKILL | 现有 crash 测试使用 sample 表，未覆盖上传/GC 联动；页数上限不等于文件系统或物理盘满 |
| 已有正常真机结果 | [深 GC §5.6](../slices/17-deep-gc.md#56-回归)、[SQLite 验收](../slices/54-sqlite-metadata.md#3-测试与验收) | 正常真机验收继续有效，不扩展为硬件故障或掉电通过 |

## 当前实现与优先核查点

1. [ConsumeOne](../../internal/zonewrite/zonewrite.go) 在唯一设备不满足或分配失败时保留队列；
   写入/发布失败通常通知并丢弃任务，清理失败另行重试。内容提交 SQL 失败则返回错误并保留任务，
   不等同于写入失败的丢弃路径。用例必须区分这些结果，不能统一期待“自动重传”。
2. 内容行及各段 INSERT 分别执行；`commitContent` 失败后 pending 账本和已写字节可能保留。
   [唯一索引](../schema/zone_contents.md)覆盖 pending/committed，下一轮同任务不能直接再插一份账本，
   应优先验证瞬时故障解除后仍被 pending 唯一键阻塞的队列行为。
   另一个静态风险序列为：写入失败并完成零偏移回滚 → `deleteContent` 删除段时 SQL 失败、旧 pending
   仍在 → 任务清理成功 → 另一任务在空出的同一 zone 成功发布 → 重启按旧 pending 段零偏移 Reset。
   [rollbackPendingContents](../../internal/zonewrite/zonewrite.go) 直接调用
   [truncateSegments](../../internal/zonewrite/alloc.go)，未复用 GC 的存活引用检查。
   这是**待复现的高优先级风险**，不是已确认缺陷；先执行方案 M07，证明后再按既定不丢存活内容
   的契约修复和补回归。不能把绕过队列或唯一索引人为拼出的状态写成已证明的生产可达路径。
3. [AppendFrom](../../internal/storage/zonefs.go) 使用 `O_DIRECT|O_APPEND`，检查 Write 错误与短写，
   当前没有显式 Sync，延迟 Close 的错误未参与返回值。
   [writeAndVerify/writeSegments](../../internal/zonewrite/alloc.go) 对缓存输入流计算哈希，没有落盘读回；
   [GC 搬移](../../internal/zonewrite/deepgc.go) 在 AppendFrom 返回后更新位置，确认源无段引用再 Reset。
   [Linux open(2)](https://man7.org/linux/man-pages/man2/open.2.html) 说明 O_DIRECT 本身不提供 O_SYNC 的保证；
   [zonefs 文档](https://docs.kernel.org/filesystems/zonefs.html#io-error-handling) 还说明写缓存延迟错误可能在 fsync 才暴露。
   因此目前不能从 SQL 已提交推出 zone 已耐久；增加 flush、改变提交/Reset 顺序属于持久化协议取舍，
   必须另行给出影响与方案并确认，不能在测试补丁中顺手改变。
4. 缓存 [StageFile](../../internal/uploadcache/uploadcache.go) 关闭暂存文件，
   [CommitWithReceipt](../../internal/uploadcache/lifecycle.go) rename 后提交队列；当前无文件/目录显式同步。
   HTTP 202 仅接受任务，未发布上传和 multipart 不具备新的掉电保留承诺。启动缓存对账按文件名存在性
   匹配任务并以任务 `size_bytes` 重建计费，不检验文件实际长度或哈希；截短文件需独立观测，
   不能把成功完成 Reconcile 当成内容校验。
5. 启动实际顺序为缓存/数据库锁 → 迁移检查 → 缓存对账 → multipart 清空 → 同步孤儿清理 →
   pending 回滚 → 文件树加载 → worker/监听，见 [main.go](../../cmd/zonevaultd/main.go)。
   pending 回滚遇到无法定位设备或 Truncate 失败会记录日志并继续删除账本；残留物理占用可能留给手动 GC。
   它不是启动自动执行 GC，也不保证所有孤儿归零。缓存孤儿删除失败则会中止启动。

## 本机环境可行性

[只读证据](storage-failure-validation/2026-10-16/preflight.json) 记录 2026-10-16 16:43–16:46
（Asia/Shanghai）的宿主机观察。最初沙箱视图中的只读挂载不代表宿主机 remount-ro；结论来自宿主机只读检查。

| 检查 | 观察与影响 |
| :--- | :--- |
| Git | 起始 main 与本地 origin/main 均为上述基线，工作区干净；已创建独立 test 分支，未重置或删除其它分支 |
| 授权设备 | 型号、序列号和 WWN 均匹配[设备专项授权](../development.md#本机真实设备)，当前路径 `/dev/sda` |
| 布局 | `/mnt/smr/sda` 为 `zonefs rw,noatime,errors=remount-ro`；51,632 个 seq 文件均为 0 字节，每区容量 268,435,456 字节；完整 `blkzone report` 同样为 51,632 个 EMPTY 顺序区、524 个常规区 |
| 占用 | 常见服务/测试进程、相关锁、块设备 holders 均未发现；带权限的 `fuser` 仅显示内核挂载。只是瞬时观察，执行前须重查并持有专项锁 |
| 硬件状态 | SMART 总体健康为 PASSED、固件 T108；sysfs 与 SMART 均报告写缓存启用。未做硬件自检，健康状态不证明可耐受掉电 |
| 独立元数据与缓存 | `/srv/cache` 是 ext4 SSD，观察时可用 17,056,059,392 字节；拟保留至少 8 GiB 空闲，限制专项新增占用，不填满共享文件系统 |
| 工具 | Go/Python、flock、blkzone、smartctl、unshare、loop/ext4/dm 工具已存在；未验证 loop/dm 的隔离运行能力，也未加载模块、挂载镜像或增加依赖 |
| 物理故障条件 | 尚未证实受控硬件 EIO 注入、单盘断电接线和现场恢复条件；工具清单不能证明硬件不存在，需补充实际条件 |

用户要求进一步检查单盘断电可行性后，已于同日 16:56（Asia/Shanghai）完成
[供电控制可行性只读核对](storage-failure-validation/2026-10-16/power-feasibility.json)：授权盘为
**主板直连 SATA**，位于 AMD 600 Series AHCI 控制器 `0000:0e:00.0` 的 `ata2`；
承载 `/srv/cache` 的 SSD `/dev/sdb` 位于**同一控制器**的 `ata3`。不能把控制器解绑/复位当作
隔离的单盘断电，它会涉及授权盘之外的缓存 SSD。

系统未枚举 IPMI/BMC 设备或 enclosure 槽位电源接口，目标也不是 USB 供电盘；已见接口是
runtime PM（当前 `on/active`）和 SATA 链路省电策略（`max_performance`）。
[内核 runtime PM 说明](https://docs.kernel.org/power/runtime_pm.html#device-runtime-pm-callbacks)
明确 suspended 不必然代表进入低功耗状态，不能据此证明物理供电中断；
[hdparm 的待机/休眠](https://man7.org/linux/man-pages/man8/hdparm.8.html)同样不作为本专项的物理掉电证据。
**当前未找到已验证、可由软件独立切断该盘供电的手段**。操作系统无法确认机箱电源线分支、未接入的外部
继电器/电源控制器或现场人员；仍需现场核实独立供电装置及恢复流程，不能推断为硬件绝对不支持。

模拟故障和自己创建子进程的 SIGKILL 在既有授权内可实施；授权盘上的独立数据验证具备初步条件，
必须先通过 M07 等保护用例。挂载只读制造 EROFS 可验证实际文件系统错误，但不能称作介质 EIO。
受控硬件 EIO、整盘容量耗尽和物理掉电当前仍无专项证据。

## 证据、状态与验收

每个结果按“数据所在环境”和“故障来源”两列记录，真实盘加软件注入仍属于软件注入。
故障矩阵、精确内容核对、判定与清理规则见[方案](../design/storage-failure-validation.md)。

| 证据类别 | 本专项状态 |
| :--- | :--- |
| 只读环境检查、源码覆盖核对 | 已完成，原始结构化环境证据如上 |
| 新增确定性模拟故障、精确时点 SIGKILL | 方案完成，测试未实现/未执行 |
| 真实 zonefs 容量或只读错误 | 方案完成，未执行 |
| 镜像文件系统 ENOSPC、受控硬件 I/O 故障 | 分别待隔离方案、硬件条件落实，未执行 |
| 单盘/整机物理掉电 | 条件未证实、未执行，不能由其它类别替代 |
| 用户验收、合并、Issue 关闭 | 均未发生 |

本轮未启动服务或创建测试数据；仅对授权盘执行身份、占用、容量及健康只读查询。
未写盘、Reset、格式化、改挂载、断电，未读取生产配置/正式数据库，未停止或改动用户活动实例。

[工程目录](README.md) · [缓存所有权](upload-cache-ownership.md) · [SQLite 约束](sqlite.md)
