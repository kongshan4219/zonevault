# 有界文件系统耗尽验证（Issue #35）

状态：2026-10-16 用户明确批准本页的限容镜像、loop 和私有挂载操作；2026-10-17 六个场景重跑并通过
用户委托的 AI 验收，见[实际执行结果](2026-10-17/filesystem-enospc/results.md)。通过后的合并、推送、关闭 #35
及测试分支清理已获用户明确批准。
本页只覆盖 M01/M11；不以有界 ext4 耗尽证明共享物理盘耗尽、真实 HM-SMR 故障或掉电恢复。
方案与共用判定器见[故障验证方案](../../design/storage-failure-validation.md)。

## 资源与执行边界

- 入口为 `scripts/storage-enospc-validation.py`，SQLite 定位工具为 `scripts/storage-enospc-sqlite.go`。
  只用已有 Python 标准库、Go 依赖和系统工具，不接受设备路径、生产配置或既有数据库参数。
- 每例新建带 marker 和独占 `fixture.lock` 的
  `/srv/cache/zonevault-sqlite-tests/zvtest-fault-<随机值>/`，取得共享性能验证锁；同一时刻只存在一个
  预分配 **64 MiB** 的 `bounded.ext4`。每次填充前、释放后及收尾检查宿主空闲不低于 **8 GiB**；
  六例工作文件和成套取证预算为 **512 MiB**。不向 `/dev/sdb*` 或其它实际块设备发命令。
- `sudo -n unshare --mount --propagation private --fork` 创建私有 mount namespace；随后降为调用用户
  运行控制器及被测服务，检查 mount namespace 与宿主不同、无 shared 传播、服务用户无有效 capabilities。
- `mkfs.ext4 -q -F -m 0 -E nodiscard,lazy_itable_init=0,lazy_journal_init=0` 的唯一目标是刚创建的普通镜像文件。
  `sudo -n mount -t ext4 -o loop,nosuid,nodev,noexec,nodelalloc` 将它挂到本例 `cachefs/` 或 `sqlite/`；
  核对独立设备号、ext4、容量和 loop backing file 后，仅把此挂载根目录 chown 为调用用户。
  loop 由 mount 分配并启用 autoclear，实际编号、镜像和挂载路径逐例写入证据。
- 缓存例只压 `cachefs/`，SQLite/zone/日志留在普通工作目录；数据库例只压 `sqlite/`，缓存与合成 zone
  保持可用。填充文件为对应挂载内的 `enospc-fill`，不放入由缓存对账管理的目录。
- `posix_fallocate` 逐步分配直到实际 ENOSPC；核对可用块为零。缓存例再释放 64 KiB，使上传先成功写入
  一部分后由真实写系统调用返回 ENOSPC。挂载使用 nodelalloc，避免将延迟分配成功误记为持久写入成功。

## 场景与判定

| 场景 | 实际操作与关键判定 |
| :--- | :--- |
| cache-stream | 保留三个已入队任务、同用户共享一份/跨用户两份缓存。流式上传真实写入部分字节后失败，记录原始 errno 与成功字节；新上传无发布、无队列行、无失主残留，其它缓存与预算不变 |
| wal-write | 使用正式连接层与真实迁移库，降低本例页缓存促使未提交事务 spill；真实 WAL 写失败，先前已提交控制值保留，事务内两项修改均不可见 |
| wal-commit | 本例关闭 spill，让修改留在内存至 COMMIT；提交真实 WAL 写失败，不能部分提交控制值或新增行 |
| checkpoint-main | 提交 2 MiB 内容到 WAL 后填满镜像；checkpoint 扩展主库失败。保留主库/WAL/SHM 成套证据，已提交 WAL 数据恢复后仍完整 |
| queue-commit | 旧队列挂起时填满独立数据库文件系统；新内容入队与已有缓存再引用分别失败，既有三个任务和两份缓存不变，失败请求无错误发布或误删 |
| content-commit | pending 内容/段已提交后填满数据库文件系统；合成 zone 实际追加成功、内容状态提交失败。核对部分提交账本、旧内容和队列；释放填充后走真实启动对账并重新消费 |

数据库定位工具沿用 `database.OpenExisting` 的 WAL/FULL/单写连接，记录 SQLite 原生错误码和主库/WAL 大小。
页缓存与自动 checkpoint 设置仅用于区分错误发生在 spill、COMMIT 还是主库 checkpoint，不设置 max_page_count。
独立填充分配的 ENOSPC、ext4 零可用块与 SQLite 原生错误一起构成文件系统原因证据，不声称有 SQLite 系统调用跟踪。
应用场景保持正常连接设置。普通构建不读取故障环境；专项构建中的屏障只协调时点，验证器拒绝任何软件 errno 注入记录。

每例复用已有数据集：活动、回收站、跨用户去重、空文件、非对齐及跨 zone 内容。以独立 HTTP 下载和位置账本
核对精确字节数及完整 SHA-256，检查段区间、物理占用、孤儿、缓存所有权和预算。Reset 必须有前置无存活引用证据。

## 命令与恢复

准备（Go 缓存与临时目录仍使用 Makefile 的 `/srv/cache` 路径）：

```sh
env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp TMPDIR=/srv/cache/zonevault-go-tmp go build -tags zvfault -buildvcs=false -o build/zonevaultd-enospc ./cmd/zonevaultd
env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp TMPDIR=/srv/cache/zonevault-go-tmp go build -buildvcs=false -o build/storage-enospc-sqlite scripts/storage-enospc-sqlite.go
python3 scripts/storage-enospc-validation.py --plan
```

授权后执行 `python3 scripts/storage-enospc-validation.py --run`；证据输出到新的
`build/validation/filesystem-enospc/`。已有输出目录会拒绝覆盖；可指定该 `build/validation/` 下的新目录。
`--case` 仅选择上表的一例，不允许改变镜像容量或目标设备。

1. 错误确认后只 SIGKILL 本例子进程，禁止正常关闭先行 checkpoint 掩盖失败状态。
2. 释放填充前复制主库/WAL/SHM 至本例证据目录并记录大小/SHA-256；分析另用副本，不先打开原始取证文件。
   这些含随机测试账号的库只留在忽略的本地证据目录，不提交 Git。
3. 删除本例 `enospc-fill`；同一独立配置重启，检查 integrity、引用/字节、队列消费及预算恢复；
   再显式执行一次带存活数据的 GC 并逐文件读回。未写满且仍有存活引用的 zone 可保留孤儿尾部，不能强制 Reset。
4. 正常接口还原回收站后下载复核，再删除本例数据、显式 GC 合成 zone，检查缓存/队列/物理占用归零。
5. 停止自己的服务，核对 loop 仍对应本例镜像后 `sudo -n umount <本例挂载>`；核对 autoclear 已解除映射。
   若仍有映射，仅可对重新核对 backing file 的本例 loop 执行 `sudo -n losetup -d <本例 loop>`。
6. 成功时删除镜像和 fixture，保留锁 inode 与证据；失败也停止子进程、卸载、解除本例 loop，保留镜像和
   fixture 供调查。不自动扩展清理范围，不执行全局 loop detach，不停止用户活动实例。

中断后先查本例记录的 PID/启动标识、namespace、loop backing file 和 fixture 锁；未确认归属或仍被占用时
停止清理。若无法正常卸载，不用 lazy/force 卸载掩盖资源残留，应保留确切路径与原因。

[返回专项说明](../storage-failure-validation.md)
