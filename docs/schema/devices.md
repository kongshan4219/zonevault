# 3.4 `devices`

存储设备身份及登记状态记录。运行时按身份重新探测设备，不把挂载状态写入此表，见切片 [06](../slices/06-device-discovery.md)。

由 SQLite 基线 [`0004_devices.up.sql`](../../internal/migrate/sqlite/sql/0004_devices.up.sql) 创建。
后续迁移 [`0018_devices_registration.up.sql`](../../internal/migrate/sqlite/sql/0018_devices_registration.up.sql) 为既有行设置 `registered=1`，保留 UUID 与内容关联。
通用类型与约束见[通用约定](conventions.md)，切换边界见[切片 54](../slices/54-sqlite-metadata.md)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BLOB NOT NULL CHECK (length(id) = 16)` | 主键(UUIDv7) |
| `device_id` | `TEXT COLLATE BINARY NOT NULL CHECK (length(device_id) <= 255)` | 稳定身份锚点:优先取 sysfs `wwid` 原始值(SCSI/ATA 在 `device/wwid`,NVMe 在顶层 `wwid`,格式因总线而异,不做归一化),取不到时回退设备序列号;登记后不再变化 |
| `device_path` | `TEXT COLLATE BINARY NOT NULL CHECK (length(device_path) <= 255)` | 登记时刻探测到的路径(如 `/dev/sda`)。这一列只是登记时的初始值:Web 端展示时,设备还能定位到就展示实时探测出的当前路径(可能因插拔顺序变化而和这一列不同),只有设备彻底找不到时才回退展示这一列 |
| `serial` | `TEXT COLLATE BINARY NULL CHECK (length(serial) <= 255)` | 序列号,探测不到时为 `NULL` |
| `model` | `TEXT COLLATE BINARY NULL CHECK (length(model) <= 255)` | 型号,探测不到时为 `NULL` |
| `vendor` | `TEXT COLLATE BINARY NULL CHECK (length(vendor) <= 255)` | 厂商,探测不到时为 `NULL` |
| `capacity_bytes` | `INTEGER NOT NULL CHECK (capacity_bytes >= 0)` | 容量(字节),来自 `size` × 512 |
| `zone_size_bytes` | `INTEGER NOT NULL CHECK (zone_size_bytes >= 0)` | Zone 大小(字节),来自 `chunk_sectors` × 512 |
| `nr_zones` | `INTEGER NOT NULL CHECK (nr_zones >= 0)` | Zone 数量,探测自 sysfs 的设备原始总数(conventional + sequential);比 `<mountPoint>/seq/` 实际暴露的文件数通常多 1——`mkzonefs` 默认排除设备容量不是 zone 大小整数倍时末尾那个不完整的 runt zone,不生成对应文件(切片 [14-zone-usage](../slices/14-zone-usage.md) §3.2 真机验收确认) |
| `max_open_zones` | `INTEGER NOT NULL CHECK (max_open_zones >= 0)` | 最大同时打开 Zone 数 |
| `logical_block_size` | `INTEGER NOT NULL CHECK (logical_block_size >= 0)` | 逻辑块大小(字节) |
| `registered` | `INTEGER NOT NULL DEFAULT 1 CHECK (registered IN (0, 1))` | 是否登记；取消登记改为 0，保留身份行，同一硬件再次登记复用 UUID |
| `registered_at` | `INTEGER NOT NULL` | 登记时间(UTC) |

主键 `(id)`,唯一键 `uq_devices_device_id (device_id)`(判重按 `device_id`,不按路径——
同一块盘换了盘符不应该能重复登记)。

**这张表只记录设备身份,不记录挂载状态。** 挂载点、是否 zonefs、zonefs 布局是否正常、
服务运行身份能否写入,全部由 `zonevaultd` 在每次请求时对 `/sys/class/block`、
`/proc/mounts` 和已挂载的 zonefs 目录实时探测得出,不落库,这张表也没有 `updated_at`——
取消登记将 `registered` 置为 0，列表、扫描判重、详情、可写设备与内容定位只考虑已登记行。
重新登记按稳定 `device_id` 原子复用原 UUID，并刷新探测参数与登记时间；仍处于登记状态时保持重复登记错误。
这样既有文件和回收站引用不会断链，取消登记期间已开始的写入也保留设备身份。
升级无法重建设备行已经被旧版本物理删除后的历史关联。浅 GC、深 GC 及深 GC 候选检查会在任何清账、迁移、Reset 前校验全库存活引用（含回收站、跨用户引用）的账本与设备身份；缺少账本或设备身份时返回 `GC_UNSAFE_CONTENT_IDENTITY`，查询失败返回 `GC_INTEGRITY_CHECK_FAILED`，均停止操作。已取消登记但仍保留的身份行有效；无存活引用且身份完整时仍可回收真正孤儿区。

历史断链库必须由管理员依据可信备份、硬件标识和账本人工核对映射，核对完成前保持 GC 停止。程序不会按当前 WWID 猜测旧 UUID、改写历史映射或自动修复数据库；升级与拒绝 GC 不代表已经恢复读取能力。
设备的挂载与卸载由运维在操作系统层面完成,`zonevaultd` 不执行 `mount`/`umount`,
见 [DEPLOYMENT.md](../DEPLOYMENT.md)。格式化是例外:切片
[07-device-format](../slices/07-device-format.md)起,唯一超级管理员可以在 Web 端对一台
已登记、当前 `unmounted` 的设备触发 `zonevaultd` 执行 `mkzonefs`,但格式化本身不写这张
表的任何一行(不产生新事实,只是让设备的实时探测结果发生变化)。

[返回数据库目录](../SCHEMA.md)
