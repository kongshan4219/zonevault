# 1. Host-Managed SMR/ZBD 设备准备

切片 [06-device-discovery](../slices/06-device-discovery.md)/[07-device-format](../slices/07-device-format.md)。
ZoneVault **发现、登记设备,并能在唯一超级管理员操作下对已登记的空白设备执行格式化
(1.2 节路径一)**,但不执行挂载或卸载——这些始终是运维在操作系统层面的职责
([06-device-discovery.md §1 决策 1/2](../slices/06-device-discovery.md)、
[07-device-format.md §1 决策 6](../slices/07-device-format.md))。已经有数据/已格式化过
的设备,运维仍需按 1.2 节路径二手动处理。

### 1.1 运行身份

`zonevaultd` 用运行它的系统账号读写已挂载的 zonefs 目录,不需要 root、不需要 sudo、不需要
任何额外的 capability——它能不能读写完全取决于这个账号是否在设备文件的属组里。

- 选定一个运行 `zonevaultd` 的系统账号(下称"服务账号"),把它加入设备所在的组(下文 1.2
  节的 `<group>`)。
- **不要把服务账号加入更宽泛的组**(例如很多发行版默认存在的 `disk` 组)——`disk` 组对
  *所有* 块设备可读写,包括系统盘,权限范围远超这块 HM-SMR 盘本身需要的部分。

### 1.2 格式化:`mkzonefs`

**两条路径并存,按场景选择:**

**路径一:Web UI 格式化**(切片 [07-device-format](../slices/07-device-format.md),推荐用于
"这台盘只给 `zonevaultd` 自己用"的场景)。设备先登记(1.4 节),在详情页对处于
`unmounted` 状态的设备点击"格式化",由唯一超级管理员(`admin`)执行。`uid`/`gid` 由
`zonevaultd` 自己的运行身份固定给出(`GET .../devices/{id}` 响应的 `serviceUid`/
`serviceGid` 字段,和格式化弹窗里的命令预览是同一个真实值,可以放心整行复制到终端
核对或重放),`perm` 固定 `640`,不传 `-f`——**只能格式化一块从未有过文件系统的空白
设备**,检测到设备上已有文件系统(包括之前格式化过的 zonefs)会直接拒绝,需要先用路径
二的 `wipefs -a` 或手动 `mkzonefs -f` 清空。

**路径二:运维手动执行**(覆盖已有文件系统,或服务账号不是 `zonevaultd` 自身运行身份
时的唯一选择):

```sh
mkzonefs -L <卷标> -o uid=<服务账号 UID>,gid=<服务账号所在组 GID>,perm=660 /dev/<设备名>
```

`uid`/`gid`/`perm` 决定格式化出的每个 zone 文件的属主和权限,必须和 1.1 节选定的服务账号
匹配,否则 `zonevaultd` 探测到的设备会停在"布局正常但不可写"(`not-writable` 状态,见
[06-device-discovery.md §3.3](../slices/06-device-discovery.md))。**不要把从别处(例如
Web UI 命令预览)看到的数字直接抄到别的设备上**——真实 `uid`/`gid` 必须是当前实际运行
`zonevaultd` 的那个系统账号的值,和显示这个数字的具体设备无关。

**`mkzonefs` 会清空设备上原有的一切,且已挂载的设备会因为 `O_EXCL` 打开失败而拒绝格式化**
——执行前确认这块盘上没有需要保留的数据,且当前处于未挂载状态。已有文件系统(包括
zonefs)会被 `mkzonefs` 自身拒绝覆盖,需要显式加 `-f` 才会强制格式化。

### 1.3 挂载:`/etc/fstab`

用稳定设备标识,不要用 `/dev/sdX` 这种会因插拔顺序变化的路径:

```
/dev/disk/by-id/wwn-0x<设备 WWN> /mnt/<挂载点名> zonefs defaults,noatime 0 0
```

挂载后确认服务账号真的能写:

```sh
sudo -u <服务账号> test -w /mnt/<挂载点名>/seq/0 && echo 可写 || echo 不可写
```

`test -w` 只查权限位,不代表真的能写成功——见 1.3.1。

#### 1.3.1 写入方式:`O_DIRECT`,不是缓冲写

`zonevaultd` 往 `seq/` 下顺序 zone 文件追加字节时用 `O_DIRECT`(切片
[10-zone-write](../slices/10-zone-write.md)§6 真机验收现场排查确认)。这不是性能选型,是
**必须**:2026-08-30 真机验收在一块 HSH721414ALN6M0(4Kn HM-SMR)盘、`errors=remount-ro`
挂载的 zonefs 上发现,不带 `O_DIRECT` 的普通缓冲写会在文件系统层被直接拒绝,返回
`input/output error`,且**内核日志完全没有痕迹**(不是介质故障、不是权限、不是挂载
残留状态,`blkzone report`/`smartctl`/`journalctl` 全部显示设备和 zone 本身健康;换成
`O_DIRECT` 后写入正常)。运维不需要为此做任何额外配置——这是代码内部实现细节,列在这里
是为了:如果以后升级内核/换驱动/换盘型号后又出现写入返回 `input/output error` 且日志
一片空白的情况,第一时间知道去比对是不是同一类"这台内核+这块盘的组合下缓冲写不可用"的
环境问题,而不是当成新 bug 从头排查。

### 1.4 登记

用管理员账号登录 ZoneVault Web UI,进入"设备与 Zone",点击"扫描设备"找到这块盘并登记。
登记只要求设备本身是 Host-Managed(`queue/zoned = host-managed`)且能取到稳定身份
(`wwid`/序列号),**不要求设备已经挂载或已经格式化过**——登记只把设备身份信息写入数据库,
不做任何格式化或挂载动作,详见 [06-device-discovery.md](../slices/06-device-discovery.md)。

两条格式化路径(1.2 节)因此有不同的先后顺序:

- **走 Web UI 格式化**:先登记(此时设备状态会显示 `unmounted`)→ 在详情页点击"格式化"
  → 格式化完成后按 1.3 节挂载 → 挂载后状态应变为 `ok`。
- **走运维手动格式化**:1.1 身份 → 1.2 路径二手动 `mkzonefs` → 1.3 挂载 → 挂载后再登记
  (此时设备状态直接就是 `ok`)。

[返回部署目录](../DEPLOYMENT.md)
