# ZoneVault 数据库表结构

本文件记录**当前事实**:已验收切片实际建出来的 MySQL 表。随切片增长,不预先写全,也不收录尚未
确认的功能。超出已验收范围的表和字段不属于本文件。

运行时元数据库固定为 MySQL 8.4。

## 1. 通用约定

- 引擎 `InnoDB`,字符集 `utf8mb4`,排序规则 `utf8mb4_bin`(表和连接都是)。
- 不使用 `BINARY` / `VARBINARY`,二进制值用十六进制或 Base64 字符串列存放——**主键/外键 id 列例外**:
  全部使用 `BINARY(16)` 存 UUIDv7(`github.com/google/uuid` 的 `uuid.NewV7()`),Go 侧写入用
  `id[:]`(16 字节切片)作为驱动参数,读取直接 `Scan` 进 `uuid.UUID`/`uuid.NullUUID`,不手工转换;
  对外 HTTP API 序列化成标准 UUID 字符串(如 `"018f4c2e-..."`,见 [HTTP_API.md](HTTP_API.md)
  开头的通用约定)。选择 UUIDv7 是因为它的高位是时间戳,插入顺序和 `BIGINT AUTO_INCREMENT` 一样
  基本单调递增,不会像纯随机 UUIDv4 那样打乱 InnoDB 聚簇索引的顺序写入模式(2026-09-06 用户确认,
  见迁移 `0022`~`0033`;之前所有表的 id 曾是 `BIGINT UNSIGNED AUTO_INCREMENT`)。
- 时间列用 `DATETIME(3)`,存 UTC。连接以 `loc=UTC` + `parseTime=true` 打开。

## 2. 变更方式

数据库当作源码维护:一步步建,需要改就直接改,没有版本化迁移/回滚框架。

- 每个建表、改表、删表动作都是一个独立文件 `internal/migrate/sql/NNNN_<name>.up.sql`,由
  `go:embed` 编译进二进制。**`.sql` 文件就是被执行的原文**,代码里不写内联 DDL。
- 文件名必须匹配 `^[0-9]{4}_[a-z0-9_]+\.up\.sql$`。编号从 `0000` 起连续,不允许缺号或重号。
  一个版本一张表,不把多张表塞进一个文件。目录里出现任何不匹配的文件都是错误,不会被静默跳过。
- **已经执行过的 `.sql` 文件从此不可改动。** 需要改表就加下一个编号的文件写 `ALTER TABLE`。
  启动时的校验和比对就是这条约定的强制机制(见第 4 节)。
- 没有 `.down.sql`,不做回滚。MySQL 的 DDL 隐式提交、无法回滚,失败只能人工修复。
- "数据库到了哪个版本"就等于"跑到了哪个 `.sql` 文件":`schema_migrations` 里
  `MAX(version) WHERE state='SUCCEEDED'`,没有另一张版本表。

新增或修改表的完整动作是:写下一个编号的 `.sql` 文件 → 跑门禁 → 更新本文件。

## 3. 表

### 3.1 `schema_migrations`

记录本数据库跑过哪些迁移文件。由 `0000_schema_migrations.up.sql` 创建(切片 00)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `version` | `INT UNSIGNED NOT NULL` | 主键。迁移文件的 `NNNN` 前缀 |
| `name` | `VARCHAR(128) NOT NULL` | 迁移文件名的 `<name>` 部分 |
| `checksum` | `CHAR(64) NOT NULL` | 执行当时该文件的小写十六进制 SHA-256 |
| `state` | `ENUM('RUNNING','SUCCEEDED','FAILED') NOT NULL` | 行的生命周期 |
| `error_text` | `TEXT NULL` | `state='FAILED'` 时的 MySQL 报错,截断到 2000 字节 |
| `started_at` | `DATETIME(3) NOT NULL` | 开始执行时刻 |
| `finished_at` | `DATETIME(3) NULL` | 结束时刻,`RUNNING` 期间为 `NULL` |

主键 `(version)`,无其它索引。

**版本 0000 是自举文件**:它创建 `schema_migrations` 自己,所以每次启动无条件执行
(`CREATE TABLE IF NOT EXISTS` 保证幂等),执行后用 `INSERT IGNORE` 补上自己的行。这样版本 0
也在校验和链条里,不是盲区。

### 3.2 `users`

系统用户账号。由 `0001_users.up.sql` 创建、`0002_users_seed_admin.up.sql` 播种(切片
[01-login](slices/01-login.md)),`0004_users_add_is_admin.up.sql` 追加 `is_admin` 列
(切片 [02-home-shell](slices/02-home-shell.md)),`0022_users_ids_to_uuid.up.sql` 把
`id` 从自增整数换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7)。登录成功后所有关联/更新都以此为键 |
| `username` | `VARCHAR(64) NOT NULL` | 登录用户名,允许任意 Unicode(含中文);唯一键,按原样字节精确匹配,不做大小写折叠或规范化 |
| `password_hash` | `VARCHAR(255) NOT NULL` | bcrypt 哈希,不落明文密码 |
| `state` | `VARCHAR(16) NOT NULL DEFAULT 'ACTIVE'` | 账号状态,`ACTIVE` 或 `DISABLED`(`CHECK` 约束) |
| `must_change_password` | `BOOLEAN NOT NULL DEFAULT FALSE` | 为 `TRUE` 时登录返回 `403 PASSWORD_RESET_REQUIRED` |
| `is_admin` | `BOOLEAN NOT NULL DEFAULT FALSE` | 是否管理员,决定 Web 端是否展示"后台管理"入口(登录响应 `isAdmin` 字段,见 [02-home-shell.md](slices/02-home-shell.md)) |
| `failed_login_count` | `INT UNSIGNED NOT NULL DEFAULT 0` | 连续登录失败次数,登录成功或锁定过期后清零 |
| `locked_until` | `DATETIME(3) NULL` | 锁定截止时间(UTC),`NULL` 表示未锁定 |
| `last_login_at` | `DATETIME(3) NULL` | 最近一次登录成功时间(UTC) |
| `created_at` | `DATETIME(3) NOT NULL` | 行创建时间(UTC) |
| `updated_at` | `DATETIME(3) NOT NULL` | 行最近更新时间(UTC) |

主键 `(id)`,唯一键 `uq_users_username (username)`。

**种子数据**:`0002_users_seed_admin.up.sql` 插入唯一一行 `admin`,`password_hash` 是
`admininit` 的 bcrypt 哈希,`must_change_password=FALSE`——允许直接用 `admin`/`admininit`
登录 Web(用户明确要求,2026-08-28,见 [01-login.md §3 决策 9](slices/01-login.md))。
`zonevaultd set-admin-password` CLI 仍然可用,用于随时把密码改成别的值;暂不提供 Web 改密接口
(留给后续切片)。`0004_users_add_is_admin.up.sql` 把这一行的 `is_admin` 回填为 `TRUE`。

### 3.3 `sessions`

登录会话:token 哈希到用户的映射。由 `0003_sessions.up.sql` 创建(切片
[01-login](slices/01-login.md)),`0023_sessions_user_id_to_uuid.up.sql` 把
`user_id` 换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `token_hash` | `CHAR(64) NOT NULL` | 会话 token 的小写十六进制 SHA-256,原始 token 只出现在 `zv_session` Cookie 里 |
| `user_id` | `BINARY(16) NOT NULL` | 所属用户 `id`(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `expires_at` | `DATETIME(3) NOT NULL` | 会话过期时间(UTC),登录后固定 12 小时,不支持刷新 |
| `created_at` | `DATETIME(3) NOT NULL` | 会话创建时间(UTC) |

主键 `(token_hash)`,索引 `idx_sessions_user_id (user_id)`、`idx_sessions_expires_at
(expires_at)`。登出删除对应行;改密删除同一用户的其它行(切片
[19-web-change-password](slices/19-web-change-password.md));已过期的行由后台协程每小时
按 `idx_sessions_expires_at` 分批删除(切片
[49-session-expiry-sweep](slices/49-session-expiry-sweep.md),不涉及表结构变更)。

### 3.4 `devices`

已登记的存储设备身份记录。由 `0005_devices.up.sql` 创建(切片
[06-device-discovery](slices/06-device-discovery.md)),
`0024_devices_ids_to_uuid.up.sql` 把 `id` 换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7) |
| `device_id` | `VARCHAR(255) NOT NULL` | 稳定身份锚点:优先取 sysfs `wwid` 原始值(SCSI/ATA 在 `device/wwid`,NVMe 在顶层 `wwid`,格式因总线而异,不做归一化),取不到时回退设备序列号;登记后不再变化 |
| `device_path` | `VARCHAR(255) NOT NULL` | 登记时刻探测到的路径(如 `/dev/sda`)。这一列只是登记时的初始值:Web 端展示时,设备还能定位到就展示实时探测出的当前路径(可能因插拔顺序变化而和这一列不同),只有设备彻底找不到时才回退展示这一列 |
| `serial` | `VARCHAR(255) NULL` | 序列号,探测不到时为 `NULL` |
| `model` | `VARCHAR(255) NULL` | 型号,探测不到时为 `NULL` |
| `vendor` | `VARCHAR(255) NULL` | 厂商,探测不到时为 `NULL` |
| `capacity_bytes` | `BIGINT UNSIGNED NOT NULL` | 容量(字节),来自 `size` × 512 |
| `zone_size_bytes` | `BIGINT UNSIGNED NOT NULL` | Zone 大小(字节),来自 `chunk_sectors` × 512 |
| `nr_zones` | `INT UNSIGNED NOT NULL` | Zone 数量,探测自 sysfs 的设备原始总数(conventional + sequential);比 `<mountPoint>/seq/` 实际暴露的文件数通常多 1——`mkzonefs` 默认排除设备容量不是 zone 大小整数倍时末尾那个不完整的 runt zone,不生成对应文件(切片 [14-zone-usage](slices/14-zone-usage.md) §3.2 真机验收确认) |
| `max_open_zones` | `INT UNSIGNED NOT NULL` | 最大同时打开 Zone 数 |
| `logical_block_size` | `INT UNSIGNED NOT NULL` | 逻辑块大小(字节) |
| `registered_at` | `DATETIME(3) NOT NULL` | 登记时间(UTC) |

主键 `(id)`,唯一键 `uq_devices_device_id (device_id)`(判重按 `device_id`,不按路径——
同一块盘换了盘符不应该能重复登记)。

**这张表只记录设备身份,不记录挂载状态。** 挂载点、是否 zonefs、zonefs 布局是否正常、
服务运行身份能否写入,全部由 `zonevaultd` 在每次请求时对 `/sys/class/block`、
`/proc/mounts` 和已挂载的 zonefs 目录实时探测得出,不落库,这张表也没有 `updated_at`——
这些字段登记后永远不会被 `UPDATE`,要变更只能取消登记(物理删除该行,不做软删除)后重新
登记。设备的挂载与卸载由运维在操作系统层面完成,`zonevaultd` 不执行 `mount`/`umount`,
见 [DEPLOYMENT.md](DEPLOYMENT.md)。格式化是例外:切片
[07-device-format](slices/07-device-format.md)起,唯一超级管理员可以在 Web 端对一台
已登记、当前 `unmounted` 的设备触发 `zonevaultd` 执行 `mkzonefs`,但格式化本身不写这张
表的任何一行(不产生新事实,只是让设备的实时探测结果发生变化)。

### 3.5 `upload_tasks`

已经落进本地上传缓存目录、等待写入真实 zone 存储的任务队列。由 `0006_upload_tasks.up.sql`
创建(切片 [09-upload-cache](slices/09-upload-cache.md));`0010_upload_tasks_add_target_file_id.up.sql`
曾追加过 `target_file_id` 列(切片 [10-zone-write](slices/10-zone-write.md)),
`0012_upload_tasks_drop_target_file_id.up.sql` 又把它删掉了(切片
[16-defer-file-commit](slices/16-defer-file-commit.md)——见 §3.6 的架构调整)。
`0019_upload_tasks_add_overwrite.up.sql` 加了 `overwrite` 列(切片
[26-s3-object-read-write](slices/26-s3-object-read-write.md)):S3 `PutObject`
按 S3 协议语义是覆盖写,Web 端上传撞同名要报错,两条入口共用这张队列表、只是落地时调用
`files.Service` 的方法不同。`0028_upload_tasks_ids_to_uuid.up.sql` 把 `id`/`user_id`
换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7),纯内部用,不对外暴露 |
| `user_id` | `BINARY(16) NOT NULL` | 上传者(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `sha256` | `CHAR(64) NOT NULL` | 内容哈希,小写十六进制,服务端计算并校验通过后的值 |
| `path` | `VARCHAR(1024) NOT NULL` | 目标虚拟路径,如 `/文档/收据/9月.pdf`;由上传时的目标文件夹链拼接文件名得出。消费时的权威字段:worker 按 `/` 切分这个字符串、沿用户的节点树逐级找父目录,落地时才创建 `files` 行 |
| `overwrite` | `BOOLEAN NOT NULL DEFAULT FALSE` | `TRUE` 时落地调用 `files.Service.PutFile`(覆盖写,中间目录不存在则隐式创建),`FALSE` 时调用 `files.Service.CreateFile`(撞同名报错)。只有 S3 `PutObject` 写 `TRUE`,Web 端上传恒为 `FALSE` |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL` | 内容真实字节数 |
| `created_at` | `DATETIME(3) NOT NULL` | 落地时间(UTC) |

主键 `(id)`,索引 `idx_upload_tasks_user_id (user_id)`。

**这张表真正被消费**:`internal/zonewrite.Service` 有一个独立 goroutine 持续轮询这张表
(按 `id` 从小到大,一次处理一行,全局锁串行化,`Run(ctx, idleDelay)`),按
`sha256`+`size_bytes` 到 `zone_contents` 查跨用户去重,命中就跳过真实写入,未命中才真的把
字节写进 zonefs 顺序 zone;拿到内容账本 `id` 后按 `path` 解析出父目录和文件名,按
`overwrite` 调用 `internal/files.Service` 的 `CreateFile` 或 `PutFile` 创建/覆盖一行已经带
`content_id` 的 `files` 节点(不存在中间态,见 §3.6)——目标目录已失效(非 `overwrite`)或
撞了同名节点(排队期间的竞态,`overwrite=false` 时)按既定"静默丢弃"路径处理。不管走哪条
路径,处理完都会删掉物理缓存文件(引用计数式释放,同一份缓存文件被多行任务共享时只在真正
删除物理文件那次核销容量配额)、删除这一行。写入失败(真实设备 I/O 错误等)同样静默丢弃、
不重试(见 [10-zone-write.md §1](slices/10-zone-write.md))。`zonevaultd` 启动时的
`Reconcile` 只回滚残留的 `pending` 内容行(§3.7),不再需要清理这张表本身的孤儿行——`path`
恢复权威字段之后,这张表不再依赖 `files` 表的存在。

### 3.6 `files`

按用户隔离的文件/文件夹节点树,`internal/files.Service` 内存树的耐久影子,**只装存活
节点**。由 `0009_files.up.sql` 创建(切片 [10-zone-write](slices/10-zone-write.md)),
`0011_files_drop_status.up.sql` 删掉 `status` 列(切片
[16-defer-file-commit](slices/16-defer-file-commit.md))——**文件节点不再有"写入中"的
中间态**:上传只往 `upload_tasks` 插一行,`files` 行只在字节真正写完 zone(或命中跨用户
去重)之后才由后台 worker 创建,创建时 `content_id` 就已知,不需要再有一个字段区分"还没
写完"和"写完了"。`0013_files_add_deleted_at.up.sql` 曾加过 `deleted_at`/`active_name`
实现软删除(切片 [23-recycle-bin](slices/23-recycle-bin.md) 第一版设计),
`0015_files_drop_soft_delete.up.sql` 又把这两列删掉、唯一键换回直接约束
`name`——回收站改成第二版设计(独立的 `trashed_files` 表,见 §3.9),`files` 表重新
回到"只装存活节点"的单一形态,删除即把节点物理移出这张表。
`0021_files_add_is_public.up.sql` 曾加过 `is_public` 列(切片
[29-public-file-links](slices/29-public-file-links.md),单文件公开链接的第一版
设计)。`0027_files_ids_to_uuid.up.sql` 把 `id`/`owner_id`/`parent_id`/`content_id`
换成 UUID(§1 通用约定),根目录哨兵值同时从整数 `0` 换成全零 UUID。
`0035_files_share_links.up.sql`(切片
[33-file-share-links](slices/33-file-share-links.md))把公开链接改造成分享
链接:存量 `is_public=1` 的行自动迁移成 `file_shares`(§3.13)记录,`is_public`
列随之删除——文件是否有活跃分享现在完全由 `file_shares` 判断,`files` 表不再
携带这个状态。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 节点主键(UUIDv7),跨重启稳定,即 `internal/files.Node.ID`,对外 API 直接暴露 |
| `owner_id` | `BINARY(16) NOT NULL` | 所属用户(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `parent_id` | `BINARY(16) NOT NULL` | 所属目录的 `files.id`;全零 UUID(`00000000-0000-0000-0000-000000000000`,Go 侧 `uuid.Nil`)是根目录哨兵值。不用 `NULL` 是因为 MySQL 唯一索引里 `NULL` 互不相等,`NULL` 拦不住根目录下的重名 |
| `name` | `VARCHAR(255) NOT NULL` | 文件/文件夹名,同目录下唯一 |
| `type` | `VARCHAR(16) NOT NULL` | `folder` 或 `file`(`CHECK` 约束) |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL DEFAULT 0` | 文件夹恒为 `0`;文件是创建时已知的真实字节数 |
| `content_id` | `BINARY(16) NULL` | 仅 `type=file` 有值,对应 `zone_contents.id`(UUID),应用层维护,无外键约束;文件行创建时必然已知(不落 DB 层 `NOT NULL`/`CHECK` 约束,由应用层保证) |
| `created_at` | `DATETIME(3) NOT NULL` | 创建时间(UTC) |
| `modified_at` | `DATETIME(3) NOT NULL` | 最近一次改名或移动的时间(UTC) |

主键 `(id)`,唯一键 `uq_files_owner_parent_name (owner_id, parent_id, name)`。

`zonevaultd` 启动时用 `LoadAll` 把这张表、`trashed_files` 表(§3.9)、`file_shares`
表(§3.13)一起整体读进内存重建 `internal/files.Service` 的镜像,此后读写都走内存、
同步写穿透回对应的表——和 `devices` 表"实时探测不落库"的路数不同,这几张表是浏览
树/回收站/分享状态的唯一真相来源。
`DELETE /api/v1/files/{id}` 及其批量版本(§7.7/§7.9,切片 23)把节点连同其子树物理从这张
表移出,子树里的文件各自写一行到 `trashed_files`(目录本身不留任何行),同一个事务里
还会把这些节点在 `file_shares`(§3.13)里对应的行一并删除(切片 33 §5.3);彻底删除
(`trash/purge`/`trash/empty`,§7.12/§7.13)只操作 `trashed_files`,不涉及这张表。物理
移出 `files` 表不联动 `zone_contents`/缓存文件(见 [09-upload-cache.md §1 决策
10](slices/09-upload-cache.md)和 §3.5)——真正的 GC 由管理员手动触发的浅 GC(切片
[13-shallow-gc](slices/13-shallow-gc.md))负责,清理已经没有任何存活引用(`files` 或
`trashed_files`)的 `zone_contents`/`zone_content_segments` 账本,并在一个 zone 彻底没有
存活内容时物理回收该 zone。

### 3.7 `zone_contents`

跨用户共享的内容账本:一份内容(按 `sha256`+`size_bytes` 去重)对应一行,写在哪些
zone/偏移见 §3.8。由 `0007_zone_contents.up.sql` 创建(切片
[10-zone-write](slices/10-zone-write.md))。`0020_zone_contents_add_md5.up.sql`
加了 `md5` 列(切片 [26-s3-object-read-write](slices/26-s3-object-read-write.md)):
`internal/zonewrite` 真实写入时和 `sha256` 一起流式累积算出,给 S3 协议和 Web 下载/分享
链接(切片 [52-web-download-etag](slices/52-web-download-etag.md))共同用作 `ETag`,
不参与 `uq_zone_contents_sha_size` 的去重判断。`0025_zone_contents_ids_to_uuid.up.sql`
把 `id`/`device_id` 换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 内容账本主键(UUIDv7),`files.content_id` 引用它 |
| `sha256` | `CHAR(64) NOT NULL` | 内容哈希,小写十六进制 |
| `md5` | `CHAR(32) NULL` | 内容的 MD5,小写十六进制,供 S3 与 Web 下载/分享链接的 `ETag` 使用;升级前已存在的行是 `NULL`,此时 `ListObjectsV2` 输出空字符串、`GetObject` 与 Web 下载不带 `ETag` 响应头,不是遗漏 |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL` | 内容真实字节数 |
| `device_id` | `BINARY(16) NOT NULL` | 写在哪块已登记设备上(UUID),对应 `devices.id`,应用层维护,无外键约束 |
| `status` | `VARCHAR(16) NOT NULL DEFAULT 'pending'` | `pending`(写入前占位,可能是崩溃/失败残留)或 `committed`(已确认写入成功)(`CHECK` 约束) |
| `created_at` | `DATETIME(3) NOT NULL` | 行创建(即开始写入)时间(UTC) |

主键 `(id)`,唯一键 `uq_zone_contents_sha_size (sha256, size_bytes)`。

`pending` 行是写入中途或崩溃/失败残留:`zonevaultd` 启动时的 `Reconcile` 按 §3.8 记录的
`offset` 把对应 zone 文件 `truncate` 回滚,再删掉这一行(含它的段)。删除文件不会同步
级联删除已 `committed` 的行(见 §3.6);已经没有任何存活 `files` 引用的 `committed` 行,
由浅 GC(切片 [13-shallow-gc](slices/13-shallow-gc.md),`POST
/api/v1/admin/gc/run`)整份删除——不管其分段落在哪个 zone,删除后若某个 zone 已经没有
任何剩余分段,该 zone 才会被物理 Reset;只要 zone 里还有一份存活内容,浅 GC 不会回收这个
zone,这是已知的浅 GC 局限。深度回收(跨 zone 搬迁存活数据)由深 GC(切片
[17-deep-gc](slices/17-deep-gc.md),`POST /api/v1/admin/gc/deep/run`,详见
[HTTP_API.md](HTTP_API.md) §11)补上。

### 3.8 `zone_content_segments`

`zone_contents` 一行可能跨多个 zone 的分段记录,一份内容对应若干行,按 `segment_order`
拼接。由 `0008_zone_content_segments.up.sql` 创建(切片
[10-zone-write](slices/10-zone-write.md)),
`0026_zone_content_segments_ids_to_uuid.up.sql` 把 `id`/`content_id` 换成 UUID
(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 段主键(UUIDv7) |
| `content_id` | `BINARY(16) NOT NULL` | 对应 `zone_contents.id`(UUID),应用层维护,无外键约束 |
| `segment_order` | `INT UNSIGNED NOT NULL` | 从 0 开始,重建字节流时的拼接顺序 |
| `zone` | `BIGINT UNSIGNED NOT NULL` | 目标设备 `seq/` 下的 zone 编号 |
| `offset` | `BIGINT UNSIGNED NOT NULL` | 这个 zone 文件内的起始字节偏移;写入前是计划起始位置,也是失败/崩溃回滚 `truncate` 的目标值 |
| `length` | `BIGINT UNSIGNED NOT NULL` | 这一段的逻辑字节长度(不含对齐补零) |

主键 `(id)`,索引 `idx_zone_content_segments_content (content_id, segment_order)`。

### 3.9 `trashed_files`

回收站(切片 [23-recycle-bin](slices/23-recycle-bin.md) §4/§5 第二版设计):和 `files`
表完全解耦的扁平记录,不维护父子结构,只有文件会产生行——删除一个目录时,目录本身不留
任何痕迹,只有它子树里的文件各自写一行。由 `0014_trashed_files.up.sql` 创建。
`0029_trashed_files_ids_to_uuid.up.sql` 把 `id`/`owner_id`/`batch_id`/`content_id`
换成 UUID(§1 通用约定)——`batch_id` 从来不是真正的外键,历史整数值按"同一个旧值内
的所有行映射到同一个新 UUID"原样搬迁,分组语义不变。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 回收站行主键(UUIDv7),和 `files.id` 是两套独立的 id 空间 |
| `owner_id` | `BINARY(16) NOT NULL` | 所属用户(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `batch_id` | `BINARY(16) NOT NULL` | 这次删除操作的标识(UUID):删除单个文件时是该文件原来在 `files.id` 里的值;删除目录时是该目录原来的 `files.id`。同一次目录删除产生的所有行共享这个值,`GET /api/v1/files/trash` 按它分组合并显示,还原/彻底删除也按它寻址 |
| `content_id` | `BINARY(16) NOT NULL` | 对应 `zone_contents.id`(UUID),应用层维护,无外键约束 |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL` | 删除时的文件字节数快照 |
| `modified_at` | `DATETIME(3) NOT NULL` | 文件删除前最后一次改名/移动的时间快照 |
| `full_path` | `TEXT NOT NULL` | 删除那一刻这个文件的完整原始路径(含文件名),还原时按这个路径在 `files` 表里重建目录结构 |
| `origin_parent_path` | `VARCHAR(2048) NOT NULL` | 这个回收站条目在界面上显示的"原来所在目录":batch 内每一行都是同一个值——`entry_type=file` 时是这个文件自己的父目录;`entry_type=folder` 时是被删除目录本身的父目录(不是目录内某个文件的父目录) |
| `entry_type` | `VARCHAR(16) NOT NULL` | `file`:单独删除的文件;`folder`:删除目录时批量产生的文件行,前台按 `batch_id` 合并只显示一个目录条目(`CHECK` 约束) |
| `display_name` | `VARCHAR(255) NOT NULL` | `entry_type=file` 时是文件自己的名字;`entry_type=folder` 时是被删除目录的名字,batch 内每一行都是同一个值 |
| `deleted_at` | `DATETIME(3) NOT NULL` | 删除时间(UTC),同一个 `batch_id` 内每一行相同 |

主键 `(id)`,索引 `idx_trashed_files_owner_deleted_at (owner_id, deleted_at)`、
`idx_trashed_files_owner_batch (owner_id, batch_id)`。

`zonevaultd` 启动时 `LoadAll` 把这张表和 `files` 表一起整体读进内存(§3.6),`Service`
内存里对应一张独立的 `trash` map(以这张表自己的行 id 为键)。还原(`trash/restore`)
按 `full_path` 逐级在 `files` 表里重建目录结构后,把消费掉的行从这张表物理删除;彻底
删除(`trash/purge`/`trash/empty`)直接物理删除这张表的行,不联动 `files`/`zone_contents`。
一个递归删除下来完全没有文件的文件夹不产生任何行——这个文件夹删除后既不在回收站列表
出现,也无法还原,是这版设计接受的代价。

### 3.10 `failure_messages`

失败消息通知(切片 [24-write-failure-notifications](slices/24-write-failure-notifications.md)/
[37-s3-scheduled-sync](slices/37-s3-scheduled-sync.md)):`internal/zonewrite` 静默丢弃
写入/落地失败、或后台定时同步失败时各插入一行,给触发失败的用户一个前台可见入口。只
覆盖谁的/什么类型/哪个路径或目标/什么时候/读没读,不存原始错误文本。由
`0016_failure_messages.up.sql` 创建。`0030_failure_messages_ids_to_uuid.up.sql` 把
`id`/`user_id` 换成 UUID(§1 通用约定)。`0040_failure_messages_add_kind.up.sql`(切片
37,真出现新的静默失败点复用这张表,按既定的 schema 演进方式直接 `ALTER` 加字段)加了
`kind`/`detail` 两列,并把 `path` 从 `NOT NULL` 改成 `NULL`。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7) |
| `user_id` | `BINARY(16) NOT NULL` | 触发失败的用户(UUID),对应 `users.id`,应用层维护,无外键约束 |
| `kind` | `VARCHAR(32) NOT NULL DEFAULT 'write_failure'` | 消息类型:`write_failure`=既有的上传/落地静默失败,`sync_failure`=定时同步失败(切片 37) |
| `path` | `VARCHAR(1024) NULL` | `kind=write_failure` 时失败任务的目标路径(`zonewrite.Task.Path`),前端拼进"文件 `<path>` 上传失败，请重新上传";`kind=sync_failure` 时为 `NULL` |
| `detail` | `VARCHAR(255) NULL` | `kind=sync_failure` 时的目标描述("本地桶名 ↔ 外部桶名"),前端拼进"同步目标 `<detail>` 自动同步失败";`kind=write_failure` 时为 `NULL` |
| `created_at` | `DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3)` | 失败发生时间 |
| `read_at` | `DATETIME(3) NULL` | `NULL` 表示未读;展开消息面板时批量置为当前时间,消息本身不删除 |

主键 `(id)`,索引 `idx_failure_messages_user_created_at (user_id, created_at)`。应用层
保证 `path`/`detail` 按 `kind` 互斥(一个非空,另一个为 `NULL`),没有 DB 层 CHECK 约束。

不参与 `zonevaultd` 启动时的 `LoadAll` 内存树——`internal/messages.Service` 直接查库,不
维护内存缓存(消息量小、访问频率低,没有必要)。

### 3.11 `s3_credentials`

S3 协议访问密钥(切片 [25-s3-endpoint-and-buckets](slices/25-s3-endpoint-and-buckets.md)
§1.4/§5.1):供独立 S3 监听器上的 SigV4 鉴权反查 `user_id`+密钥。`secret_access_key`
**明文存储**——用户已确认的决策(加密存储曾是推荐方案,被否),访问入口只在 Web UI 的
密钥管理页,secret 仅在创建那一次的响应里出现一次。由 `0017_s3_credentials.up.sql` 创建。
`0031_s3_credentials_ids_to_uuid.up.sql` 把 `id`/`user_id` 换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7) |
| `user_id` | `BINARY(16) NOT NULL` | 对应 `users.id`,应用层维护,无外键约束 |
| `access_key_id` | `VARCHAR(32) NOT NULL` | 全局唯一,`AKZV` 前缀 + 16 位十六进制随机数,SigV4 鉴权靠这个反查 `user_id`+secret |
| `secret_access_key` | `VARCHAR(64) NOT NULL` | 明文存储,64 位十六进制随机数 |
| `note` | `VARCHAR(64) NULL` | 可选备注 |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |
| `last_used_at` | `DATETIME(3) NULL` | 每次 SigV4 验签成功后按最佳努力更新,失败不阻断请求 |

主键 `(id)`,唯一索引 `uq_s3_credentials_access_key_id (access_key_id)`,索引
`idx_s3_credentials_user_id (user_id)`。不参与 `zonevaultd` 启动时的 `LoadAll` 内存
树——`internal/s3.Service` 直接查库。

### 3.12 `buckets`

S3 桶绑定关系(切片 [25-s3-endpoint-and-buckets](slices/25-s3-endpoint-and-buckets.md)
§1.3/§5.2):一个桶绑定一个**已存在**的 `files` 目录节点,桶内对象就是该目录下的 `files`
树节点本身,不是独立的对象存储——同一份数据,S3 客户端和 Web UI 看到的是同一棵树。由
`0018_buckets.up.sql` 创建。`0032_buckets_ids_to_uuid.up.sql` 把 `id`/`owner_id`/
`root_file_id` 换成 UUID(§1 通用约定)。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7) |
| `owner_id` | `BINARY(16) NOT NULL` | 对应 `users.id`,应用层维护,无外键约束 |
| `name` | `VARCHAR(63) NOT NULL` | 全局唯一(原生协议是路径风格寻址,没有用户前缀),规则见 HTTP_API.md §14.5 |
| `root_file_id` | `BINARY(16) NOT NULL` | 对应 `files.id` 且该节点 `type='folder'`,应用层维护,无外键约束 |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |
| `public_read` | `TINYINT(1) NOT NULL DEFAULT 0` | 桶级匿名对象读取开关，0 关闭、1 开启；不影响单文件分享 |

`public_read` 由 `0034_buckets_add_public_read.up.sql` 添加，对应
[切片 31](slices/31-s3-bucket-public-read.md)。既有桶和新建桶均默认关闭；
不新增索引或 CHECK，应用层只写 0/1。设置开关按桶 ID 和所有者在事务内锁定行并写入明确值，
重复设置成功；解绑删除行，重新建桶不继承公开状态。桶查询直接读库，不缓存公开权限。

主键 `(id)`,唯一索引 `uq_buckets_name (name)`、`uq_buckets_root_file_id (root_file_id)`
(DB 层面保证"一个目录只能绑一个桶")。**嵌套包含关系**(桶根不能在另一个桶子树内/包含
另一个桶)无法用普通索引表达,由 `internal/s3.Service.CreateBucket` 在应用层校验,只在
同一个 `owner_id` 内比较。

`internal/files.Service` 持有一个只读钩子字段 `BucketRootFileIDs
func(ctx) (map[uuid.UUID]struct{}, error)`,由 `cmd/zonevaultd/main.go` 组装时接上
`s3.Service.BucketRootFileIDs`(避免 `files`/`s3` 两个包互相引用成环)。`Move`/
`BatchMoveFiles`/`Delete`/`BatchDeleteFiles` 在改变节点存在性或位置前调用它,命中
`buckets.root_file_id` 的节点一律拒绝(`FOLDER_BOUND_AS_BUCKET`,见 HTTP_API.md
§14.7)——删除会检查整个待删除子树(防止删除祖先目录连带摧毁子树里的桶根),移动只检查
被移动节点自身。不参与 `zonevaultd` 启动时的 `LoadAll` 内存树——`internal/s3.Service`
直接查库。

### 3.13 `file_shares`

单个文件或文件夹的分享链接(切片 [33-file-share-links](slices/33-file-share-links.md)
§5,替代 `files.is_public`;切片 [34-folder-share-links](slices/34-folder-share-links.md)
§5 把适用范围从"仅文件"放开到"文件或文件夹",表结构本身未变):一个
`file_id` 至多一条**活跃**记录,`POST /api/v1/files/{id}/share`(HTTP_API.md
§7.14)按 `file_id` upsert(`INSERT ... ON DUPLICATE KEY UPDATE`),不管调用前
是否已有记录都会换发新 `token`。由 `0035_files_share_links.up.sql` 创建,
同一份迁移把存量 `files.is_public=1` 的行迁移成本表记录(`token` 用 MySQL
自带的 `RANDOM_BYTES(32)` 逐行生成)、随后删掉 `is_public` 列。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `file_id` | `BINARY(16) NOT NULL` | 主键,直接是 `files.id`,应用层维护,无外键约束;是主键这一点本身就保证了"一个文件至多一条活跃分享" |
| `token` | `CHAR(64) NOT NULL` | 64 位十六进制,`GET /public/s/{token}`(HTTP_API.md §16)的路径参数。**明文存储,不哈希**——和 `sessions.token_hash` 不同,分享链接要能在"已分享"弹窗里随时原样再展示给用户,产品要求本身就要求可逆 |
| `expires_at` | `DATETIME NULL` | `NULL` 表示永久有效 |
| `created_at` | `DATETIME NOT NULL` | 生成/最近一次"重新生成"的时间(UTC) |

主键 `(file_id)`,唯一键 `uq_file_shares_token (token)`(`GET /public/s/{token}`
的查询入口)。过期是**读的时候才判定**,不做定时清理:`expires_at` 已经过了
的行还留在表里,`internal/files.Service` 在响应列表接口、处理
`GET /public/s/{token}` 时按当前时间现算,超时一律当"未分享"/`404` 处理
(`Node.ActiveShare`)。文件被删除(`DELETE /api/v1/files/{id}` 及批量版本,
§3.6)时,这张表里对应的行在同一个事务里被物理删除,分享访问随之自然失效。
`zonevaultd` 启动时的 `LoadAll` 把这张表一起读进 `internal/files.Service`
的内存镜像(§3.6),不是独立生命周期。

### 3.14 `s3_sync_targets`

S3 桶双向同步目标配置(切片 [36-s3-bucket-sync](slices/36-s3-bucket-sync.md) §5.1/
[37-s3-scheduled-sync](slices/37-s3-scheduled-sync.md) §5.1):一个本地已绑定桶
(`buckets`,§3.12)最多配一个同步目标,对应外部一个 S3 兼容桶(AWS S3/MinIO/Ceph RGW
等)。由 `0036_s3_sync_targets.up.sql` 创建;`region` 是实现阶段发现的缺口(SigV4 签名
需要,MinIO/Ceph RGW 等自建服务通常忽略这个值,真实 AWS S3 非 `us-east-1` 的桶需按实际
区域填写),已征得用户确认,由 `0038_s3_sync_targets_add_region.up.sql` 用
`ALTER TABLE` 追加;`schedule_enabled`/`schedule_interval_minutes`(切片 37)由
`0039_s3_sync_targets_add_schedule.up.sql` 追加,均不是随 `0036` 一起建表。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7) |
| `owner_id` | `BINARY(16) NOT NULL` | 对应 `users.id`,应用层维护,无外键约束 |
| `bucket_id` | `BINARY(16) NOT NULL` | 对应 `buckets.id`,应用层维护,无外键约束;删除桶(Web 解绑或原生 S3 `DeleteBucket`)时在同一个事务里连带删除这一行及其基线,`zonevaultd` 启动时清理 `bucket_id` 已不存在的行(切片 [50-bucket-unbind-sync-cascade](slices/50-bucket-unbind-sync-cascade.md)) |
| `endpoint` | `VARCHAR(255) NOT NULL` | 外部 S3 端点,含协议前缀 |
| `remote_bucket` | `VARCHAR(63) NOT NULL` | 外部桶名称 |
| `region` | `VARCHAR(64) NOT NULL DEFAULT 'us-east-1'` | SigV4 签名区域,留空按 `us-east-1` 处理 |
| `schedule_enabled` | `TINYINT(1) NOT NULL DEFAULT 0` | 是否开启定时同步,默认关闭(切片 37) |
| `schedule_interval_minutes` | `INT UNSIGNED NOT NULL DEFAULT 120` | 定时间隔(分钟),30~10080 由应用层校验;`schedule_enabled=0` 时不参与任何判断 |
| `access_key_id` | `VARCHAR(128) NOT NULL` | 外部访问密钥 ID(外部服务格式不定,放宽到 128) |
| `secret_access_key` | `VARCHAR(256) NOT NULL` | 外部密钥,**明文存储**——对齐 `s3_credentials`(§3.11)已确认的先例;差异在于这张表泄露会连带暴露用户的外部云账号访问权限,风险量级更高于 `s3_credentials`(泄露只能打到 ZoneVault 自己),用户在两者间仍选择明文(HTTP_API.md §17 记录的取舍),数据库自身的访问权限保护因此比以前更重要 |
| `last_sync_at` | `DATETIME(3) NULL` | 上次执行时间——成功由 `commitRun` 写入,失败(含连接/认证/桶已解绑等前置失败)由 `markRunFailed` 写入(切片 [37 §7 修复记录](slices/37-s3-scheduled-sync.md));`NULL` = 从未执行过,同时是"点立即同步走首次同步(零删除并集)路径"的判断依据,也是定时同步到期判断的依据(§17.10) |
| `last_sync_failed` | `TINYINT(1) NOT NULL DEFAULT 0` | 上次执行是否存在失败项 |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |

主键 `(id)`,唯一索引 `uq_s3_sync_targets_bucket_id (bucket_id)`(一个桶只能配一个同步
目标),索引 `idx_s3_sync_targets_owner_id (owner_id)`。不参与 `zonevaultd` 启动时的
`LoadAll` 内存树,直接查库(和 `s3_credentials`/`buckets` 同一个模式)。"同步中"不是
持久状态:同步是阻塞单请求执行(HTTP_API.md §17.8),"正在跑"只在请求处理期间存在,用
进程内存里的 `map[targetID]struct{}` + 互斥锁表示,`zonevaultd` 重启会清空,不需要
持久化或启动时清理;定时同步的后台扫描协程(HTTP_API.md §17.10)复用同一把锁。

### 3.15 `s3_sync_baseline_entries`

双向镜像删除用的基线快照(切片 [36-s3-bucket-sync](slices/36-s3-bucket-sync.md)
§1.4.1/§5.2):一行对应一个同步目标下的一个 S3 key,记录上次成功同步时两侧各自的内容
哈希/ETag,下次同步靠它分清"这边新增的"和"那边被删的"。由
`0037_s3_sync_baseline_entries.up.sql` 创建。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7) |
| `target_id` | `BINARY(16) NOT NULL` | 对应 `s3_sync_targets.id`,应用层维护 |
| `object_key` | `VARCHAR(1024) NOT NULL` | 桶内 S3 key,完整原始值 |
| `object_key_hash` | `CHAR(64) GENERATED ALWAYS AS (SHA2(object_key, 256)) STORED` | 仅用于承载下面的唯一索引:`object_key` 最长 1024 字节,utf8mb4 编码下 `(target_id, object_key)` 组合索引会达到 4112 字节,超过 InnoDB 单个索引 3072 字节上限(实现阶段实测触发 MySQL Error 1071),改成对 `object_key` 做 SHA-256 定长摘要再建唯一索引;`object_key` 列本身仍然存取完整原始 key,纯内部去重机制,不是业务字段 |
| `local_md5` | `CHAR(32) NULL` | 上次同步时本地内容 MD5;`NULL` = 当时本地没有这个 key。用 MD5 而不是内容 sha256 是因为真实 S3 单对象 ETag 就是内容 MD5,能直接和远端 ETag 比较判定真冲突,不用整份下载内容重算 |
| `remote_etag` | `VARCHAR(64) NULL` | 上次同步时远端 ETag(含引号原样存,分段上传的 ETag 形如 `"xxx-N"`);`NULL` = 当时远端没有这个 key |
| `updated_at` | `DATETIME(3) NOT NULL` | 该行最后一次刷新时间 |

主键 `(id)`,唯一索引 `uq_s3_sync_baseline_target_key (target_id, object_key_hash)`,
索引 `idx_s3_sync_baseline_target_id (target_id)`(删除同步目标时按这个索引批量清理
基线行,`DELETE /api/v1/s3-sync/targets/{id}` 在同一个事务里一次性删掉目标行和全部
基线行;删除桶时连带删除同步目标也是同一个做法)。`zonevaultd` 启动时还会删除 `target_id`
已经没有对应同步目标的悬空行(切片 [50-bucket-unbind-sync-cascade](slices/50-bucket-unbind-sync-cascade.md)
§5)。不新增冲突历史表:冲突副本本身是写进 `files` 树的真实文件(按
`<name>.conflict-remote-<时间戳>.<ext>` 命名),在"全部文件"或 S3 客户端里直接可见,
不需要专门的表去追踪历史冲突记录。

### 3.16 `s3_multipart_uploads`

S3 分段上传会话(切片 [39-s3-multipart-upload](slices/39-s3-multipart-upload.md)
§5.1):一行代表一次进行中的分段上传,`id` 就是 S3 协议里的 `UploadId`。由
`0041_s3_multipart_uploads.up.sql` 创建。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) NOT NULL` | 主键(UUIDv7),即 S3 协议里的 `UploadId` |
| `user_id` | `BINARY(16) NOT NULL` | 发起这次会话的用户,对应 `users.id`,应用层维护 |
| `bucket_id` | `BINARY(16) NOT NULL` | 对应 `buckets.id`(§3.12),应用层维护 |
| `object_key` | `VARCHAR(1024) NOT NULL` | 目标 key,规则同 `PutObject` |
| `created_at` | `DATETIME(3) NOT NULL` | UTC |

主键 `(id)`。不加 `user_id`/`bucket_id` 索引——查询入口永远是客户端给出的
`uploadId`(主键查询),没有"列出某个用户/某个桶下所有进行中会话"这个需求
(`ListMultipartUploads` 未实现,见 HTTP_API.md §15)。`zonevaultd` 启动时清空全部
行,分段上传会话不跨重启存活。

### 3.17 `s3_multipart_parts`

分段上传里已上传的分段(切片 [39-s3-multipart-upload](slices/39-s3-multipart-upload.md)
§5.2)。由 `0041_s3_multipart_uploads.up.sql` 同一个迁移文件创建。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `upload_id` | `BINARY(16) NOT NULL` | 对应 `s3_multipart_uploads.id`(§3.16),应用层维护 |
| `part_number` | `INT UNSIGNED NOT NULL` | 1-10000,应用层校验范围 |
| `md5` | `CHAR(32) NOT NULL` | 该分段内容的 MD5 十六进制,小写 |
| `size_bytes` | `BIGINT UNSIGNED NOT NULL` | 该分段的字节数 |
| `created_at` | `DATETIME(3) NOT NULL` | UTC,覆盖上传时更新为最新一次的时间 |

主键 `(upload_id, part_number)`——覆盖上传同一个分段号直接 `REPLACE`,不产生历史行。
不设外键约束(和仓库里其它跨表引用一致,应用层维护)。分段的物理暂存文件独立于这张
表(`upload_cache.dir` 下专属子目录,按 `uploadId`/`partNumber` 命名),不复用现有按
`sha256+userID` 内容寻址的去重缓存,避免和 `upload_tasks` 消费完即删缓存文件的既有
逻辑(§3.5)耦合。

## 4. 启动时的校验

`zonevaultd` 在做任何别的事之前,先把 `schema_migrations` 的记录和二进制里实际存在的 `.sql`
文件集比对。以下任一条不满足即拒绝启动,错误消息点名具体文件或版本:

| 情况 | 含义 |
| :--- | :--- |
| 存在 `state != 'SUCCEEDED'` 的行 | 上次迁移中断或失败。DDL 无法回滚,必须人工修复 schema 并删掉该行 |
| 已应用版本序列有缺口 | 记账表被手工改过 |
| 记录的版本在代码里不存在 | 库比代码新,通常是回滚了代码没回滚库 |
| 文件 SHA-256 与记录的 `checksum` 不等 | 该 `.sql` 在执行之后被改动过 |

校验通过后,版本号大于已应用最大值的文件按序执行:先插 `RUNNING` 行 → 执行 → 更新为
`SUCCEEDED`;失败则更新为 `FAILED` 并写入 `error_text`,中止启动。整个过程持有 MySQL 咨询锁
`GET_LOCK('zonevault:schema', 30)`,串行化并发启动的多个实例。

`zonevaultd -check` 是只读模式:只校验并列出待执行项,不写库(库未初始化时连
`schema_migrations` 都不会创建),发现待执行项或校验失败时退出 1。
