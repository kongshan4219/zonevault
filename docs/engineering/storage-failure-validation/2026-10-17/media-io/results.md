# Issue #36：设备固件 UNC 读取验证结果

状态：2026-10-17 完成用户委托的 AI 验收，两项重新执行，**pass 2 / fail 0 / blocked 0 / not-run 0**。
用户确认没有外部故障装置；物理链路或自然介质读取、上传写入、GC 目标写入、Reset 故障四类
保持 **blocked 4**，不计入已通过用例。用户已明确批准验收通过后合并 `main`、推送远程、
关闭 #36 并清理测试分支；关单按本次已完成范围执行，不代表四类缺口已经通过。
本结果不声称用户亲自进行了黑盒测试。
本次无界面、API、schema 或持久化协议变更；新增脚本和仅在故障构建启用的实际读取错误观测。

## 故障来源与环境

仅使用 AGENTS.md §6 已授权的 HM-SMR 盘：`HSH721414ALN6M0`、序列号 `VFG45YYC`、
WWN `0x5000cca274c1e7e1`，4Kn、256 MiB/zone、挂载 `/mnt/smr/sda`。
执行前全部顺序区为空；持有性能锁和设备锁，独立配置、SQLite、缓存及测试账号，不读取生产配置或正式库。
所有操作限于前八个顺序区，应用场景最多占用约 1 GiB，缓存预算 512 MiB，宿主保留至少 8 GiB 空闲。
授权盘与缓存 SSD 共用 AHCI 控制器，本次未解绑、复位或重配控制器，也未操作其它盘或用户活动实例。

故障由盘支持的 `WRITE_UNCORRECTABLE_EXT` 固件标记产生：`hdparm --make-bad-sector f<LBA>`
明确选择 flagged 模式，没有 WRITE_LONG、软件 errno 注入、只读挂载注入或外部物理断链。
实际读取时，内核同时记录 ATA `UNC`、SCSI `Medium Error`、`lba marked bad by application client`
及目标物理扇区。**这是设备返回的读取错误，不能证明自然介质损坏、链路故障、写入或 Reset 错误路径。**
方法、命令及恢复边界见[执行说明](../../media-io.md)。

代码基线为 `6bf7980324ccbab8f0cfdf6a1c64a956a1867c26`，实现提交 `b762dcc`，开发分支 `test/media-io-validation`。
[总清单](summary.json)及两份构建清单记录其上七个相关源文件的 SHA-256，已与交付内容逐一核对；
应用使用 `zvfault,zvreal` 专项构建，二进制 SHA-256 也已匹配。普通构建不启用新增错误观测。

## 两项实际结果

| 用例与证据 | 观测与判定 |
| :--- | :--- |
| [单块读取](smoke.json) · [源文件清单](smoke-manifest.json) | `seq/7` 写入并读回 4,096 字节，再标记 ATA LBA `34799616`（512 字节扇区 `278396928`）。实际 O_DIRECT readv 返回 **ENODATA (61)、0 字节**。该区无任何元数据引用，Reset 后重写/读回同样内容，字节数与 SHA-256 一致，再次 Reset 清空 |
| [GC 源读取与下载](gc-source-download.json) · [构建清单](app-manifest.json) · [关键事件](gc-source-events.jsonl) | 仅将 `media-target.bin` 的 `seq/3` 起点标记（ATA LBA `34537472`，512 字节扇区 `276299776`）。GC 实际源读取返回 **EIO (5)、0/4,096 字节**；失败响应 `failed=true`，回收量为零，故障阶段无位置切换、无 Reset。重启前后下载均返回 200 响应头但正文 0/4,096 字节，独立客户端抛出 `IncompleteRead`，不能按状态码认定下载成功 |

直读与应用读取的 errno 不同，保留实际原码；Linux 的块层介质错误映射可返回 ENODATA，见
[内核映射](https://kernel.googlesource.com/pub/scm/linux/kernel/git/stable/linux.git/+/0506158ac7363a70f0deb49f71d26ccb57e55990/block/blk-core.c)。
记录只证明本机本次路径，未将所有真实 I/O 故障强行归为 EIO。

## 内容、重启与清理

受损测试文件在清理前持续不可读，其余已提交活动文件、回收站引用、跨用户去重、空文件、4,097 字节尾部、
256 MiB + 4,097 字节跨区内容均按精确长度和 SHA-256 核对。独立库 `integrity_check=ok`，队列与缓存为空。
正常停止自己的服务后，保存当时存在的 DB/WAL/SHM 成套副本及其大小、SHA-256，再启动同一独立配置核对。
这不是崩溃或掉电实验。原始库只留在 Git 忽略的 `build/validation/issue36-final-v2-app/before-cleanup-bundle/`，
不提交账号或数据库；归档记录保留内容与引用的检查结果。

只在取证完成后经正常接口删除本例 `media-target.bin` 并清空其回收站引用，再显式 GC。
`seq/3` 的 Reset 发生在零引用之后；同轮 GC 将其它存活段迁回该区，最终留下 8,192 字节并完整读回，
证明该区可以重新使用。**这是删除受损测试文件后的清理，不是恢复其原始内容。**
其它文件再次 HTTP 下载校验，回收站还原后亦完成下载，最后删除全部自有数据并手动 GC 清空。

最终队列、缓存、zone 占用归零，缓存预算恢复 **536,870,912 字节**，六次清理 Reset 均有引用保护。
独立[结束检查](postflight.json)确认 51,632 个顺序区全部为空、自有 fixture 已删除、进程已退出，
挂载恢复 `rw,noatime,errors=remount-ro`；SMART 总体通过，5/197/198/199 四项原始计数前后均为零。
仅另清理本轮门禁产生的一个已退出、标记和独占锁核对通过的 fixture，既有残留未动。

## 门禁、证据和剩余范围

[相关包故障构建测试](related-tests.log)、[make test](make-test.log)、[make build](make-build.log) 均通过。
门禁后只补充 Python 中的重启后下载断言并重跑两项真盘验证，Go 源文件与门禁时一致。
Python 语法、无参数只打印范围、拒绝 `-O` 绕过安全断言、文档链接、证据哈希和 `git diff --check` 已核对。

关键事件保留全部读取、失败、位置切换、Reset 与启动记录；只省略成功且完整的逐块 `cache.write`，
未省略错误或短写。总清单保留原始事件文件位置、大小、SHA-256、各事件数量及筛选规则；原件留在忽略的
`build/validation/issue36-final-v2-app/`。归档文件完整性见 [SHA256SUMS](SHA256SUMS)。

委托验收在实现提交 `b762dccc0d2565dedf8f0196545cc0f91bf165bb` 上重跑两项，
见[验收记录](acceptance.json)。七个相关源文件、被测二进制及 60 份既有证据哈希已核对；
Go 与测试实现均未变，沿用上述完整门禁。额外在独立 DB/WAL/SHM 副本检查 `integrity_check=ok`，
确认七个文件引用、六个存活内容及六段位置在失败 GC 后保持正确，队列为空。
验收再次验证控制内容完整、重启前后下载截断、零引用 Reset 和完整缓存预算；三个自有进程退出，
全部顺序区为空，测试 fixture 已删除，原挂载及 SMART 关键计数不变。
验收原始结果、事件和数据库成套证据留在忽略的 `build/validation/issue36-acceptance/`，
其大小、哈希和关键判定保存在验收记录；之后仅同步文档与校验和。

物理链路/自然介质读取、上传写入、GC 目标写入及 Reset 故障仍需可独立作用于授权盘的受控装置与恢复条件；
不能通过共享控制器复位扩大影响范围，也不能用本次固件标记读取结果关闭这些缺口。
#37 的物理掉电和 #38 的剩余崩溃边界未在本次执行。

[专项入口](../../../storage-failure-validation.md) · [执行说明](../../media-io.md) · [Issue #36](https://github.com/kongshan4219/zonevault/issues/36)
