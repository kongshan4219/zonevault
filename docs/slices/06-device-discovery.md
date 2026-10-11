# 切片 06：设备发现与登记

状态：原切片验收通过，已合并 `main`；本轮安全修复完成云端模拟回归，待用户黑盒验收。

只读发现、探测并登记 HM-SMR/ZBD 设备，运行状态根据设备和挂载实时判断。

## 1. 设计依据

| 原决策号 | 当前约束与理由 |
| :--- | :--- |
| 1 | 采用 zonefs；挂载/卸载由运维负责，避免引入裸块设备管理与第二套权限入口 |
| 2 | 扫描只读 `/sys/class/block` 与 `/proc/mounts`，不为扫描增加 sudo/挂载权限 |
| 3 | 格式化独立按[切片 07](07-device-format.md)的二次确认与超级管理员限制执行 |
| 4 | 列出全部非分区整盘并标类型；非 HM-SMR 仍可见但不能登记，便于诊断设备识别问题 |

登记只保存稳定身份，状态实时探测；设备准备见[部署说明](../deployment/devices.md)。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/admin/devices.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

### 3.1 稳定身份

`deviceId` 优先取 sysfs 原始 WWID：SCSI/ATA 读 `device/wwid`，NVMe 读顶层 `wwid`；
缺失时回退序列号及既有 VPD 解析。两者都没有则拒绝登记。不重做 udev 的展示转换。

### 3.2 登记字段

保存稳定 ID、登记时路径和硬件参数，见[`devices`](../schema/devices.md)。数据库中的路径不是身份锚点；
接口优先展示当前重新定位的路径，仅在设备缺失时退回登记时路径。
取消登记保留身份行、停止新内容定位；重新登记同一硬件复用 UUID 并刷新参数，避免既有文件与回收站内容断链。

### 3.3 实时状态

按设备身份重定位 → 检查挂载 → 文件系统类型 → `seq`/`cnv` 布局 → 服务身份可写性。
状态依次为 `missing`、`unmounted`、`not-zonefs`、`bad-layout`、`not-writable` 或 `ok`，
不将这些派生状态写进设备表，也不排除 zone 0。

### 3.4 扫描结果

展示整盘类型和可登记性，字段以[设备接口](../http-api/06-devices.md)为准。

### 3.5 操作边界

只读发现、探测与登记不格式化或挂载设备；真正写入前重新检查唯一可写设备条件。

## 4. 接口

当前接口契约：[6. 设备发现与登记接口(`/api/v1/admin/devices/*`)](../http-api/06-devices.md)。

## 5. 数据

当前表结构：[`devices`](../schema/devices.md)。迁移约定见[结构变更](../schema/changes.md)。

## 6. 维护约束与验证边界

身份保留及升级约束见[`devices`](../schema/devices.md)。独立 SQLite、合成 zone 回归覆盖活动文件/回收站的重新登记读回与 GC、并发登记及旧 schema 升级；未重新进行真实硬件验证。

设备标识在 `internal/storage` 解析。只读扫描不会自动登记或挂载；登记不等于当前可写。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
