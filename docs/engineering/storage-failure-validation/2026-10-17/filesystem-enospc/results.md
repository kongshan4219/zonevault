# Issue #35：实际文件系统 ENOSPC 验证结果

状态：2026-10-17 完成用户委托的 AI 验收；六个场景重新执行，**pass 6 / fail 0 / blocked 0 / not-run 0**。
用户于 2026-10-16 明确批准[执行方案](../../filesystem-enospc.md)中的新建限容镜像、loop 和私有挂载操作；
2026-10-17 明确委托 AI 验收，并批准通过后合并 `main`、推送远程、关闭 #35 和清理测试分支。
实现提交为 `87c4e69`，开发分支为 `test/filesystem-enospc`；本结果不声称用户亲自进行了黑盒测试。
本次未发现需要改变产品行为的新缺陷；代码变更仅提供隔离验证路径和实际错误观测。

## 环境、来源与完整性

每例独立 64 MiB ext4 镜像，顺序执行，私有 mount namespace 与宿主分离，挂载无 shared 传播。
服务和 SQLite 探针以普通用户运行；缓存与元数据库压力分开，另一端和普通文件合成 zone 保持可用。
实际路径、loop backing file、内核、namespace、PID/启动标识及容量见[总清单](summary.json)和各例记录。
观测到的宿主最小可用空间为 **16,798,449,664 字节**，高于 8 GiB 下限。

填充分配由内核返回 `ENOSPC (28)`，镜像对测试用户的可用块降至零。缓存例释放 64 KiB 后触发实际
流式写错误；SQLite 例保持零可用块，记录驱动原生 `SQLITE_FULL (13)`。没有设置 `max_page_count`，
没有软件 errno 注入。SQLite 例以同文件系统原生分配错误、零可用块和原生 SQLite 错误共同定位原因，
不声称取得 SQLite 的逐个系统调用 trace。`nodelalloc` 将分配错误留在实际写调用内，不覆盖默认延迟回写或掉电。

代码基线为 `4500d7f31a212a0bf04e8364596a8a604aff4919`；其上的专项改动以总清单中的
`sourceSHA256` 标识，已逐项核对与交付源文件一致。被测专项服务 SHA-256 为
`8d4e32ed83c6d6768223ec12864f6cde0ba412ca7b6f7c6ccefe9a3eba294a4b`，SQLite 工具为
`43ba4e002bc86d1e8d58fcb8b7c31d2eca8ac86ad94b13d15f443955189b6969`。

## 逐例结论

| 场景与原始证据 | 实际故障与恢复结论 |
| :--- | :--- |
| [缓存流式写](cache-stream.json) · [事件](cache-stream-events.jsonl) | 262,144 字节上传成功写入 **65,536 字节**后返回真实 ENOSPC，HTTP 500；失败暂存已删除，无新队列或文件发布。其它三个任务、同用户共享及跨用户两份缓存共 **16,386 字节**不变，剩余预算 **4,177,918 / 4,194,304**；重启按同一占用对账并正常消费 |
| [WAL spill 写入](wal-write.json) · [事件](wal-write-events.jsonl) | 独立事务先更新控制行，再写 2 MiB BLOB 促使 spill；实际 WAL 写返回 SQLITE_FULL。恢复前副本与恢复后原库均保留 `committed-control`，事务内更新及新增行均不可见 |
| [WAL COMMIT](wal-commit.json) · [事件](wal-commit-events.jsonl) | 暂停 spill，将控制行更新及 1 MiB 新行留到 COMMIT；真实提交失败。主库保留控制值，新行不可见，没有部分提交 |
| [主库扩展 / checkpoint](checkpoint-main.json) · [事件](checkpoint-main-events.jsonl) | 正式运行模式固定为 WAL，主库扩展通过 checkpoint 单独定位。2 MiB 内容先提交到 WAL，再耗尽镜像；`wal_checkpoint(TRUNCATE)` 返回 SQLITE_FULL，主库仍为 **258,048 字节**，保留 **2,117,712 字节 WAL**。成套副本与恢复后均保留已提交内容，完整 SHA-256 为 `5647f05ec18958947d32874eeb788fa396a05d0bab7c1b71f112ceb7e9b31eee` |
| [应用队列提交](queue-commit.json) · [事件](queue-commit-events.jsonl) | 数据库镜像耗尽时，新内容入队与已有缓存共享引用的入队均实际返回 SQLITE_FULL / HTTP 500。旧三个任务、两份缓存及预算不变；新上传无发布，新残留清掉，共享缓存没有被误删 |
| [内容状态提交](content-commit.json) · [事件](content-commit-events.jsonl) | pending 内容和段已提交，合成 zone 追加成功后，内容状态提交实际返回 SQLITE_FULL。旧文件不变，新文件不可见；原任务和 **8,193 字节**缓存保留。启动对账回滚 pending 后重试发布成功，缓存/队列归零 |

每例均在释放填充前停止自己的子进程并保存 DB/WAL/SHM 成套取证，记录大小与 SHA-256；分析使用另外的副本。
原始库含随机测试账号，只留在忽略的 `build/validation/issue35-final/<case>/before-recovery-bundle/`，不提交 Git。
用于取证的 SIGKILL 发生在原生错误已经记录之后，不冒充故障来源或物理掉电。

## 内容、账本及清理

所有阶段的 `integrity_check=ok`。活动、回收站、跨用户去重、空文件、4,097 字节非对齐内容及
65,537 字节跨 zone 内容均通过独立字节数/SHA-256 检查；还原回收站后另经 HTTP 下载复核。
恢复后执行带存活数据的手动 GC，完整性仍通过；每例实际回收一个 65,536 字节满 zone。

内容提交失败例在非零偏移留下 **12,288 字节**无账本空间；重试继续追加后，该空间位于未写满 zone 内。
它不再是超过账本高水位的尾部，按现行 GC 候选规则暂时保留，不能为清零而 Reset 仍有存活引用的区。
本例最终删除全部引用后，清理 GC 将其一并回收。这个允许的孤儿占用在各阶段单独记录，没有掩盖为即时归零。

压力期间无 Reset；全部后续 Reset 都有无存活引用的前置证据。最终六例的队列、缓存和合成 zone 占用均为零，
预算完整恢复。已在宿主重新核对所有自有 PID 均退出、fixture 消失、挂载和 loop 映射解除，
见[清理证明](postflight.json)。仅清理本轮两个命令行测试的已退出 fixture，其它既有残留保持原状。
没有操作真实 HM-SMR/ZBD 设备、生产配置、业务数据库或用户活动服务。

## 门禁与证明范围

[相关包及故障构建测试](fault-tests.log)、[完整 make test](make-test.log)、[make build](make-build.log) 均通过；
原有无镜像的 staged 后 SIGKILL [兼容性回归](synthetic-regression.json)通过。
Python 语法、禁止 `-O` 绕过安全断言、文档链接、源文件校验和及 `git diff --check` 已核对。
HTTP 契约、生产 schema、前端行为及持久化协议未改变，无新依赖或 UI 原型要求。

验收在实现提交 `87c4e6917a755323dc5227366a9176ae8e816641` 上重跑全部六例，并独立复核原生错误、
故障前后内容 SHA-256、事务可见性、缓存归属/预算、Reset 引用保护与资源退出，见[验收记录](acceptance.json)。
8 个相关源文件、2 个被测二进制、19 份既有证据及 18 个既有原始数据库文件均与归档哈希一致；
Go 实现未变，沿用上述已通过的完整门禁。验收新增的原始记录与数据库成套取证留在忽略的
`build/validation/issue35-acceptance/`，验收记录保留其校验和与关键判定；21 个自有进程均退出，
六例 fixture、镜像、挂载和 loop 均清理，宿主挂载保持不变。后续改动仅同步验收文档和校验和。

本项补齐的是 **有界 ext4 文件系统 ENOSPC**，不证明共享缓存 SSD/整盘耗尽、物理介质 EIO、断电耐久性，
也不补齐 COMMIT 已成功但回执丢失等 #38 场景；#36–#38 的独立缺口继续保留。
本目录证据完整性见 [SHA256SUMS](SHA256SUMS)。

[专项入口](../../../storage-failure-validation.md) · [执行方案](../../filesystem-enospc.md) · [Issue #35](https://github.com/kongshan4219/zonevault/issues/35)
