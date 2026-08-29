# ZoneVault 部署与运维

本文件记录**当前事实**:已验收切片实际要求运维完成的部署动作。随切片增长逐步补充,不预先
写全安装、TLS、升级/回滚等尚未涉及的主题——这些等真正有切片需要它们时再补。

## 1. Host-Managed SMR/ZBD 设备准备

切片 [06-device-discovery](slices/06-device-discovery.md)。ZoneVault 只**发现和登记**
设备,不执行挂载、卸载或格式化——这些是运维在操作系统层面的职责([06-device-discovery.md
§1 决策 1/2](slices/06-device-discovery.md))。运维需要在 `zonevaultd` 能识别一块盘之前,
先把它格式化并挂载好。

### 1.1 运行身份

`zonevaultd` 用运行它的系统账号读写已挂载的 zonefs 目录,不需要 root、不需要 sudo、不需要
任何额外的 capability——它能不能读写完全取决于这个账号是否在设备文件的属组里。

- 选定一个运行 `zonevaultd` 的系统账号(下称"服务账号"),把它加入设备所在的组(下文 1.2
  节的 `<group>`)。
- **不要把服务账号加入更宽泛的组**(例如很多发行版默认存在的 `disk` 组)——`disk` 组对
  *所有* 块设备可读写,包括系统盘,权限范围远超这块 HM-SMR 盘本身需要的部分。

### 1.2 格式化:`mkzonefs`

```sh
mkzonefs -L <卷标> -o uid=<服务账号 UID>,gid=<服务账号所在组 GID>,perm=660 /dev/<设备名>
```

`uid`/`gid`/`perm` 决定格式化出的每个 zone 文件的属主和权限,必须和 1.1 节选定的服务账号
匹配,否则 `zonevaultd` 探测到的设备会停在"布局正常但不可写"(`not-writable` 状态,见
[06-device-discovery.md §3.3](slices/06-device-discovery.md))。

**`mkzonefs` 会清空设备上原有的一切,且已挂载的设备会因为 `O_EXCL` 打开失败而拒绝格式化**
——执行前确认这块盘上没有需要保留的数据,且当前处于未挂载状态。ZoneVault 目前没有格式化
功能(留给后续切片),这一步完全靠运维手动执行。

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

设备挂载好、服务账号确认可写之后,用管理员账号登录 ZoneVault Web UI,进入"设备与
Zone",点击"扫描设备"找到这块盘并登记。登记只把设备身份信息写入数据库,不做任何格式化或
挂载动作,详见 [06-device-discovery.md](slices/06-device-discovery.md)。
