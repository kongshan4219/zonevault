# ZoneVault 部署与运维

本文件记录**当前事实**:已验收切片实际要求运维完成的部署动作。随切片增长逐步补充,不预先
写全安装、TLS、升级/回滚等尚未涉及的主题——这些等真正有切片需要它们时再补。

## 1. Host-Managed SMR/ZBD 设备准备

切片 [06-device-discovery](slices/06-device-discovery.md)/[07-device-format](slices/07-device-format.md)。
ZoneVault **发现、登记设备,并能在唯一超级管理员操作下对已登记的空白设备执行格式化
(1.2 节路径一)**,但不执行挂载或卸载——这些始终是运维在操作系统层面的职责
([06-device-discovery.md §1 决策 1/2](slices/06-device-discovery.md)、
[07-device-format.md §1 决策 6](slices/07-device-format.md))。已经有数据/已格式化过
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

**路径一:Web UI 格式化**(切片 [07-device-format](slices/07-device-format.md),推荐用于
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
[06-device-discovery.md §3.3](slices/06-device-discovery.md))。**不要把从别处(例如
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

### 1.4 登记

用管理员账号登录 ZoneVault Web UI,进入"设备与 Zone",点击"扫描设备"找到这块盘并登记。
登记只要求设备本身是 Host-Managed(`queue/zoned = host-managed`)且能取到稳定身份
(`wwid`/序列号),**不要求设备已经挂载或已经格式化过**——登记只把设备身份信息写入数据库,
不做任何格式化或挂载动作,详见 [06-device-discovery.md](slices/06-device-discovery.md)。

两条格式化路径(1.2 节)因此有不同的先后顺序:

- **走 Web UI 格式化**:先登记(此时设备状态会显示 `unmounted`)→ 在详情页点击"格式化"
  → 格式化完成后按 1.3 节挂载 → 挂载后状态应变为 `ok`。
- **走运维手动格式化**:1.1 身份 → 1.2 路径二手动 `mkzonefs` → 1.3 挂载 → 挂载后再登记
  (此时设备状态直接就是 `ok`)。

## 2. 文件管理占位存储:重启即清空

切片 [08-file-browser](slices/08-file-browser.md)。「我的文件」页面(`/api/v1/files/*`)
目前是占位后端:每个用户的目录树保存在 `zonevaultd` 进程内存里,**不写入 MySQL、不写入
磁盘**。这意味着:

- **重启或升级 `zonevaultd` 会清空所有用户当前看到的文件/文件夹列表**,重启后每个用户
  从空的根目录重新开始。这不是 bug,是这一步的刻意设计(见
  [08-file-browser.md §3.2](slices/08-file-browser.md)),真实的 zone 存储引擎接入后
  会替换掉这层内存实现。
- 上传的文件内容从未被保留过——下载接口返回的是一段固定说明文字,不是原始文件。
- 因为不落库,`docs/SCHEMA.md` 没有对应这个功能的表,升级/回滚时不需要对这部分数据做
  任何迁移或备份规划。

运维在做重启、升级或回滚操作前,如果有用户正在用这个占位功能试用文件管理交互,建议提前
告知——他们能看到的文件列表会在服务重启后消失。
