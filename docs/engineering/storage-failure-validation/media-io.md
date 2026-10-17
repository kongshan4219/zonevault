# 设备介质与链路故障验证（Issue #36）

状态：2026-10-17 用户确认没有外部故障装置。已授权盘的只读 IDENTIFY 报告支持
`WRITE_UNCORRECTABLE_EXT`，单块固件 UNC、应用下载及 GC 源读取已重跑并通过用户委托的 AI 验收，
见[结果与原始证据](2026-10-17/media-io/results.md)。不将该方法称为自然介质损坏、
物理链路断开、写入或 Reset 故障；用户已批准通过后合并、推送、按已完成范围关闭 #36 及清理分支。

## 方法及边界

目标仅为 [已授权 HM-SMR 盘](../../development.md#本机真实设备)，核对型号
`HSH721414ALN6M0`、序列号 `VFG45YYC` 和 WWN `0x5000cca274c1e7e1`。
主板 AHCI 控制器同时连接缓存 SSD，因此不解绑、复位或重配控制器。
没有外部装置时，真实链路及无法受控触发的写入/Reset 故障保持未测。

[HC620 厂商手册](https://documents.westerndigital.com/content/dam/doc-library/en_us/assets/public/western-digital/product/data-center-drives/ultrastar-dc-hc600-series/product-manual-ultrastar-dc-hc620-sata-spec.pdf)
§12.64 将命令 `0x45` 的 `0xAA` 参数定义为固件错误标记；顺序区目标 LBA 必须低于写指针。
[hdparm 手册](https://man7.org/linux/man-pages/man8/hdparm.8.html)说明 `f` 前缀选择此模式，
避免真正改写 ECC 的旧 WRITE_LONG 路径。成功下发命令只是准备条件，必须另取实际读取 errno、
内核 ATA/SCSI 错误和 zone 状态，才能证明设备错误传播。该错误不是自然硬件故障的证据。

## 最小可恢复性验证

入口为 `scripts/storage-media-io-validation.py`，无参数只打印范围；
`--run-smoke` 才执行。只使用已有 Python 标准库、hdparm、smartctl、blkzone 和 journalctl。
执行范围属于 AGENTS.md §6 的设备专项授权，无需新增设备授权；不读生产配置或业务库。

1. 取得性能验证锁和授权设备锁，核对独占、稳定身份、原挂载选项、SMART、4Kn 扇区大小，
   要求全部顺序区为空。在 `/srv/cache/zonevault-sqlite-tests/zvtest-real-fault-*` 保存独立 marker 和锁。
2. 只在 `seq/7` 通过 O_DIRECT 写入并读回 4,096 字节本例内容。该区物理起始为
   512 字节扇区 `278396928`，换算 ATA 4Kn LBA 为 `34799616`；逐次与内核 zone report 及 inode 核对。
3. 在无其它句柄时执行
   `sudo -n hdparm --yes-i-know-what-i-am-doing --make-bad-sector f34799616 /dev/sda`，
   设备路径必须先由稳定 by-id 重新解析。只允许 `WRITE_UNC_EXT as flagged`，不退回其它命令。
4. 再以 O_DIRECT readv 读取本例单块，记录成功字节数、真实 errno、内核日志及设备/zone 健康。
   本机内核将介质错误返回为 `ENODATA (61)`，不预设一定为 `EIO (5)`；必须同时取得 ATA UNC、
   SCSI Medium Error、客户端标记坏块说明及确切 LBA 的内核证据。
5. 重新检查独占与身份；若 zonefs 因本次错误转只读，仅恢复本次原挂载选项。
   确认本例区没有任何元数据引用后，仅对 `seq/7` truncate 到零；重新写入、读取单块验证标记解除，
   再 Reset 清空。此操作会丢弃本例内容，不表示软件恢复了受损文件。
6. 检查全部顺序区为空、原挂载恢复、SMART 与进程占用，删除本例 fixture，保留证据。
   恢复失败时保留确切 fixture 和日志，不自动格式化、全盘 Reset、复位控制器或扩大写入范围。

## 应用读取与 GC 源读取

使用 `zvfault,zvreal` 标签构建 `build/zonevaultd-media-fault`，执行入口为同一脚本的
`--run-app`。SQLite、缓存、配置与账号均使用独立 fixture；普通构建不启用错误观测或屏障。
先复用已验证的活动、回收站、跨用户去重、空文件、非对齐和跨 zone 控制内容，再创建一个独占
`seq/3` 起点的 4 KiB `media-target.bin`；其余本例填充随后经正常接口删除。只使用前八区，
实际新增数据约 1 GiB，缓存预算 512 MiB，宿主保留至少 8 GiB 空闲。

GC 打开目标区前的现有屏障暂停工作；核对仅有本例服务的源只读句柄，标记 `seq/3` 已写起点
（512 字节扇区 `276299776`，ATA 4Kn LBA `34537472`）。只驱逐该源文件的干净页缓存，放行
GC 后记录真实源读取错误及成功字节数；要求失败不切换引用、不 Reset、不虚增回收量。
下载受损测试文件必须报错或因 Content-Length 不足而中断，不能把截短数据记作成功。

受损文件持续不可读是预期的故障效果，不能宣称软件恢复了其内容。其它所有控制内容仍须保留完整字节。
保存元数据与内核/SMART 证据后，只停止本例服务，重核身份和设备状态，恢复本次挂载变化并启动对账。
再次记录故障状态，再经正常删除/清空回收站移除本例受损文件，允许 GC 在零引用后 Reset 该区。
同一轮 GC 可以把其它存活段迁入刚清空的区，因此以 Reset 事件及完整内容读回证明可重新使用，
不要求该区在搬移后仍为空。最后验证其它控制内容、回收站还原下载、缓存预算和清理状态；
失败保留独立 fixture 供调查。`--cleanup-result` 仅接续本脚本失败记录所指的自有 fixture：
重新核对 marker、锁、已退出的原进程与设备身份，保留控制内容，显式删除受损测试文件并正常 GC。

保留完整的未测范围，不以固件读取错误补齐所有 M19 场景；按用户批准的完成范围关单，
不将 Issue 关闭等同于全部硬件故障验证通过。

[专项入口](../storage-failure-validation.md) · [验证方案](../../design/storage-failure-validation.md)
