# ZoneVault M2 MySQL 8.4 Schema 设计

版本：0.3

状态：草案，待批准后实现

基线：[`PRD.md`](PRD.md) 1.1、[`REQUIREMENTS.md`](REQUIREMENTS.md) 1.4、
[`LIFECYCLE_DESIGN.md`](LIFECYCLE_DESIGN.md) 1.0

## 1. 文档目的与边界

本文把 M1 已批准的状态机、事务边界和恢复责任转换为 MySQL 8.4 的逻辑 DDL 契约。它固定表的
职责、关键字段、约束、索引、初始化和 Migration 行为，为后续 SQL、Go Repository 和隔离 MySQL
测试提供共同输入。

本版仍是设计证据，不是可运行 Schema，不使任何需求成为 `IMPLEMENTED` 或 `VERIFIED`。批准后才会
建立 Migration、生成 DDL，并在隔离临时 MySQL 8.4 中验证。

本设计不定义 HTTP 字段、React 类型或 Go 包结构，不增加 CLI 命令，也不授权连接开发或生产数据库、
操作真实 HM-SMR/ZBD 设备或活动服务。

### 1.1 需求映射

| 设计范围 | 主要需求 ID |
| :--- | :--- |
| Schema 生命周期与启动门禁 | `ZV-FR-CONFIG-002`、`ZV-FR-OPS-001`、`002`、`ZV-FR-SCHEMA-001` 至 `004` |
| 身份、角色、凭据与会话 | `ZV-FR-ID-004`、`005`、`009`、`010`、`ZV-FR-ADMIN-006` |
| 文件树、内容、上传和配额 | `ZV-FR-ENTRY-001`、`002`、`004` 至 `006`、`008`、`011`、`012`；`ZV-FR-CONTENT-001`、`002`；`ZV-FR-UPLOAD-002`、`004`、`006`；`ZV-FR-QUOTA-001` 至 `003` |
| Target、Placement、Extent 与 Zone | `ZV-FR-TARGET-001`、`003`、`007`；`ZV-FR-PLACE-001` 至 `003`；`ZV-FR-HMSMR-001` 至 `003` |
| 删除、恢复、Job、Lease 与 Fence | `ZV-FR-DELETE-001` 至 `003`、`ZV-FR-GC-001`、`004`、`005`、`ZV-FR-REC-001`、`003`、`ZV-FR-JOB-001`、`002`、`ZV-FR-LEASE-001`、`002` |
| 审计与备份恢复 | `ZV-FR-AUDIT-001`、`002`、`ZV-FR-BACKUP-001` 至 `003` |
| 横向门禁 | `ZV-NFR-DATA-001`、`ZV-NFR-CRASH-001`、`ZV-NFR-DB-001`、`ZV-NFR-TEST-001` |

### 1.2 收敛依据

本版参考相邻 `smr-manager` 新设计中“Schema history 单表、Session 自含 token、Job 自含尝试状态、
Target 自含后端详情”的做法，但只吸收符合 ZoneVault 已批准产品边界的部分。ZoneVault 没有 Namespace、
S3 Access Key 或多后端需求，因此不引入对应表；已批准的持久 Zone observation 则继续保留。

| 0.2 设计 | 0.3 处理 | 原因 |
| :--- | :--- | :--- |
| `schema_metadata`、`schema_history`、`schema_migration_attempts` | 合并为 `schema_migrations` | 一张尝试/成功记录表即可表达 marker、版本、manifest、journal 和失败状态。 |
| `system_state` | 删除 | 首次引导由固定 Admin 的 `must_change_password` 表达；全局串行化改用命名 Lease。 |
| `admin_permissions` | 删除 | 权限目录是随二进制发布的固定 manifest；数据库只保存角色到 permission code 的绑定。 |
| `admin_session_tokens` | 合入 `admin_sessions` | 每个 Session 只保留当前 access/refresh 哈希和 refresh generation。 |
| `storage_target_observations` | 合入 `storage_targets` | P0 只有 HM-SMR/zonefs 后端，只需保存最新非权威观察，不保留独立 Target 观察历史。 |
| `job_attempts`、`recursive_delete_jobs` | 合入 `jobs` | P0 只需当前尝试、租约、进度与类型化递归删除游标；尝试结果另有统一审计。 |
| `authentication_throttles` | 删除 | 账号锁定字段留在两类主体表；来源限速是单实例内有界短期运行状态，不成为业务元数据。 |
| 表总数 | **27 → 18** | 不削弱 Entry/Content/Placement、持久写入意图、Zone 安全账本或审计边界。 |

## 2. Schema 总体规则

### 2.1 数据库与类型约定

| 项目 | 约定 |
| :--- | :--- |
| 数据库 | MySQL 8.4，所有表使用 InnoDB。 |
| 字符集 | 默认 `utf8mb4`；人类文本使用 `utf8mb4_0900_as_cs`，业务唯一性使用显式规范列。 |
| 标识 | 业务主键使用服务端 UUIDv7，数据库表示为 `BINARY(16)`。 |
| 时间 | UTC `DATETIME(6)`；连接固定 `time_zone='+00:00'`。 |
| 计数 | 长度、offset、Fence、版本和计数使用 `BIGINT UNSIGNED`，应用层先检查溢出。 |
| 状态 | ASCII `VARCHAR` 加 MySQL 8.4 强制执行的 `CHECK`，不使用 MySQL `ENUM`。 |
| 布尔值 | `BOOLEAN`/`TINYINT(1)` 加 `CHECK (value IN (0,1))`。 |
| 摘要 | SHA-256、token 摘要和幂等键摘要使用 `BINARY(32)`；不保存完整 token。 |
| 密码 | 保存含算法、参数、随机盐和摘要的 PHC 编码串，不保存明文或可逆密钥。 |
| JSON | 仅用于有版本、大小上限且非关系权威的进度或脱敏详情。 |
| 删除 | 业务实体显式改变状态；所有业务外键使用默认 `NO ACTION/RESTRICT`，禁止业务级 `CASCADE DELETE`。 |

普通业务表包含 `created_at`、`updated_at` 和单调 `version`；只追加历史表可省略后两者。DDL 必须显式
写出字符集、排序规则、引擎、主键、外键、`CHECK` 和索引。Repository 禁止 `INSERT IGNORE`、
`UPDATE IGNORE`、`REPLACE` 和关闭 `foreign_key_checks`。

### 2.2 约束责任分层

| 层次 | 必须保证的内容 |
| :--- | :--- |
| DDL | 单行状态形状、非负数、对齐、稳定唯一键、外键、P0 `replica_no=0`、同 Zone 单一未解决 Quarantine。 |
| Repository 短事务 | 父目录当时为 ACTIVE 目录、根保护、无环、版本 CAS、Content 当前指针、用量守恒、Extent 连续且不重叠。 |
| 启动/Reconcile | 每 User 恰有一个根、引用和用量汇总、当前 Placement、设备观察漂移、权限 manifest 完整。 |

数据库触发器不承载业务状态机。不能由单行 DDL 表达的约束由明确锁顺序的 Repository 事务实现，
并有并发、回滚与故障注入测试。

### 2.3 权威边界

| 数据 | 权威位置 |
| :--- | :--- |
| 逻辑路径 | `entries.parent_id + normalized_name`；不保存权威完整路径。 |
| 当前副本 | `content_objects.active_placement_id`；不增加 `is_current`。 |
| 物理分配 | `hm_smr_extents` 与未解决 `zone_quarantine_incidents`。 |
| Zone 设备视图 | `zone_observations`，仅作带时间缓存，不授权分配或 Reset。 |
| 当前设备路径/健康 | `storage_targets` 的 `observed_*` 字段，仅作最新观察；动作前必须实时核验。 |
| 运行配置 | 配置文件；数据库不保存 MySQL 密码、监听地址、Prometheus token 或 Spool 根路径。 |

## 3. 全部数据库表目录

| 序号 | 表名 | 领域 | 权威级别 | 备份策略 | 主要职责 |
| :---: | :--- | :--- | :--- | :--- | :--- |
| 1 | `schema_migrations` | Schema | Marker、journal 与成功历史 | Header only | 数据库身份、Migration 尝试、版本和 manifest。 |
| 2 | `admin_principals` | Admin 身份 | 权威 | 导出 | Admin 凭据、锁定和首次引导状态。 |
| 3 | `admin_roles` | Admin 授权 | 权威/固定目录 | 内置 Header；自定义导出 | Admin 角色。 |
| 4 | `admin_role_permissions` | Admin 授权 | 权威/固定绑定 | 内置 Header；自定义导出 | 角色到固定 permission code 的绑定。 |
| 5 | `admin_role_bindings` | Admin 授权 | 权威 | 导出 | Admin 与角色多对多绑定。 |
| 6 | `admin_sessions` | Admin 会话 | 敏感运行状态 | 排除 | Session、当前 token 哈希和 refresh 轮换。 |
| 7 | `file_users` | 文件用户 | 权威 | 导出 | 凭据、权限、账号锁定、逻辑配额与预占。 |
| 8 | `entries` | 文件树 | 权威 | 导出 | 私有树节点、名称和 Content 引用。 |
| 9 | `content_objects` | 内容 | 权威 | 导出 | 不可变内容身份、状态和当前 Placement 指针。 |
| 10 | `upload_sessions` | 上传 | 持久协调状态 | 导出 | 上传、Spool、配额预占和提交责任。 |
| 11 | `storage_targets` | 存储 | 稳定身份权威 + 最新观察 | 导出权威列 | HM-SMR Target 生命周期、几何和最新核验。 |
| 12 | `content_placements` | 放置 | 权威 | 导出 | Content generation、Target 和写入状态。 |
| 13 | `hm_smr_extents` | HM-SMR | 权威分配账本 | 导出 | Placement 的有序 Zone 物理范围。 |
| 14 | `zone_observations` | HM-SMR 观察 | 非权威缓存 | 排除 | 每个几何 generation/Zone 的最近设备观察。 |
| 15 | `zone_quarantine_incidents` | HM-SMR 安全 | 权威隔离账本 | 导出 | Zone 隔离、Reset 和事故历史。 |
| 16 | `runtime_leases` | 运行时所有权 | 权威运行状态 | 排除 | Lease owner、expiry 和 Fence。 |
| 17 | `jobs` | 后台作业 | 权威协调状态 | 导出 | Job、当前尝试、进度和类型化递归删除游标。 |
| 18 | `audit_events` | 审计 | 只追加权威历史 | 导出 | Admin、文件用户和系统审计。 |

| 关系规则 | 约束 |
| :--- | :--- |
| 删除方向 | 关系不表示删除方向；业务外键全部默认 `NO ACTION`，不级联删除历史。 |
| Content/Placement 循环 | 基础表创建后再增加 `content_objects(id,active_placement_id)` 到 `content_placements(content_id,id)` 的复合外键。 |
| READY 门禁 | 18 张表、全部键/约束/索引、权限 manifest 和固定初始数据验证完成前不得开放 readiness。 |

## 4. Schema 与初始化元数据

### 4.1 `schema_migrations`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 每次 Migration 尝试 ID。 |
| `product_marker` | `VARBINARY(32)` | `NOT NULL` | `CHECK (= BINARY 'zonevault')` | ZoneVault 数据库标记。 |
| `database_uuid` | `BINARY(16)` | `NOT NULL` | INDEX | 数据库实例身份；所有行必须相同。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 目标 Schema 版本。 |
| `successful_version` | `BIGINT UNSIGNED` GENERATED | `NULL` | UNIQUE | `state=SUCCEEDED` 时等于 `version`，否则 NULL。 |
| `name` | `VARCHAR(191)` | `NOT NULL` | — | 稳定 Migration 名称。 |
| `direction` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (INITIALIZE,UP,ROLLBACK)` | 执行方向。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (RUNNING,SUCCEEDED,FAILED,ROLLED_BACK)` | 尝试状态。 |
| `plan_sha256` | `BINARY(32)` | `NOT NULL` | — | 不可变迁移计划摘要。 |
| `from_manifest_sha256` | `BINARY(32)` | `NOT NULL` | — | 执行前对象清单。 |
| `to_manifest_sha256` | `BINARY(32)` | `NOT NULL` | — | 目标对象清单。 |
| `release_version` | `VARCHAR(64)` ASCII | `NOT NULL` | — | 发布二进制版本。 |
| `executor_instance_id` | `BINARY(16)` | `NOT NULL` | — | 执行实例。 |
| `fence` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | Schema-maintenance Fence。 |
| `step_no` | `INT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 最近已确认步骤。 |
| `progress_cursor` | `VARBINARY(1024)` | `NULL` | — | 有界 backfill/补偿游标。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `started_at` | `DATETIME(6)` | `NOT NULL` | INDEX | 开始时间。 |
| `completed_at` | `DATETIME(6)` | `NULL` | `CHECK (NULL OR >= started_at)` | 终止时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | journal 更新时间。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 当前版本 | `successful_version` 最大且连续的一行是最近成功版本；真实对象必须匹配其 `to_manifest_sha256`。 |
| 失败恢复 | RUNNING/FAILED 行保存逐步 journal；只补偿本 attempt 创建且摘要精确匹配的对象。 |
| 数据库身份 | 第一行生成 `database_uuid`；后续事务验证新行与第一行一致。 |
| READY | 不持久化可漂移的 READY 标志；每次启动以成功版本、manifest、初始数据和运行 Lease 共同裁决。 |
| 禁止内容 | 不记录 SQL 正文、DSN、数据库密码或堆栈。 |

## 5. 身份、授权与会话

### 5.1 Admin 身份域

#### 5.1.1 `admin_principals`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Admin 稳定 ID。 |
| `username` | `VARCHAR(64)` | `NOT NULL` | — | 原始用户名。 |
| `normalized_username` | `VARCHAR(64)` ASCII | `NOT NULL` | UNIQUE | 规范用户名。 |
| `password_hash` | `VARBINARY(255)` | `NOT NULL` | — | PHC 编码哈希。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ACTIVE,DISABLED)` | Admin 状态。 |
| `auth_version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | 会话失效版本。 |
| `must_change_password` | `BOOLEAN` | `NOT NULL DEFAULT FALSE` | `CHECK IN (0,1)` | 固定 Admin 首次引导权威。 |
| `password_changed_at` | `DATETIME(6)` | `NULL` | — | 最近改密时间。 |
| `failed_login_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 账号级失败计数。 |
| `locked_until` | `DATETIME(6)` | `NULL` | INDEX | 账号锁定截止。 |
| `last_login_at` | `DATETIME(6)` | `NULL` | — | 最近成功登录。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 首次引导 | 固定 `admin` 的 `must_change_password=true` 时只允许本机改密；readiness 失败。改密事务清除此字段并递增 `auth_version`。 |
| 最后 Super Admin | 锁定 Admin、角色和绑定后由 Repository 保证不可停用或解绑最后一个可用 Super Admin。 |

#### 5.1.2 `admin_roles`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 角色 ID。 |
| `code` | `VARCHAR(64)` ASCII | `NOT NULL` | UNIQUE | 稳定角色 code。 |
| `display_name` | `VARCHAR(128)` | `NOT NULL` | — | 展示名称。 |
| `description` | `VARCHAR(512)` | `NOT NULL` | — | 角色说明。 |
| `is_builtin` | `BOOLEAN` | `NOT NULL DEFAULT FALSE` | `CHECK IN (0,1)` | 是否由 Migration 管理。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ACTIVE,DISABLED)` | 角色状态。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

#### 5.1.3 `admin_role_permissions`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `role_id` | `BINARY(16)` | `NOT NULL` | PK(1)；FK → `admin_roles.id` | 角色。 |
| `permission_code` | `VARCHAR(96)` ASCII | `NOT NULL` | PK(2) | 随二进制发布的稳定权限 code。 |
| `permission_category` | `VARCHAR(32)` ASCII | `NOT NULL` | `CHECK IN (system,device,content,zone,user,job,index,audit,identity,database)` | 权限类别。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 绑定时间。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 权限目录 | 代码内固定 manifest 是目录权威；Migration/启动拒绝未知 code 或 category 不匹配。 |
| 内置角色 | `SUPER_ADMIN` 的绑定由 Migration manifest 固定；自定义角色只可绑定已知 code。 |

#### 5.1.4 `admin_role_bindings`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `admin_id` | `BINARY(16)` | `NOT NULL` | PK(1)；FK → `admin_principals.id` | Admin。 |
| `role_id` | `BINARY(16)` | `NOT NULL` | PK(2)；FK → `admin_roles.id` | 角色。 |
| `created_by_admin_id` | `BINARY(16)` | `NULL` | FK → `admin_principals.id` | 创建者；初始化时为空。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 绑定时间。 |

#### 5.1.5 `admin_sessions`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Session ID。 |
| `admin_id` | `BINARY(16)` | `NOT NULL` | FK → `admin_principals.id`；INDEX | 所属 Admin。 |
| `auth_version` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 创建时安全版本。 |
| `access_token_hash` | `BINARY(32)` | `NOT NULL` | UNIQUE | 当前 access token 摘要。 |
| `refresh_token_hash` | `BINARY(32)` | `NOT NULL` | UNIQUE | 当前 refresh token 摘要。 |
| `refresh_generation` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | 一次性轮换代次。 |
| `access_expires_at` | `DATETIME(6)` | `NOT NULL` | INDEX | access 到期。 |
| `refresh_expires_at` | `DATETIME(6)` | `NOT NULL` | INDEX；`CHECK (> access_expires_at)` | refresh 绝对到期。 |
| `last_activity_at` | `DATETIME(6)` | `NOT NULL` | — | 最近活动时间。 |
| `revoked_at` | `DATETIME(6)` | `NULL` | — | 撤销时间。 |
| `revoke_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏撤销原因。 |
| `source_hash` | `BINARY(32)` | `NULL` | — | 来源摘要。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 会话事务 | 定义 |
| :--- | :--- |
| Refresh 轮换 | 锁定 Session，验证当前 hash/未撤销/未过期/auth_version，一次更新两种 hash、到期时间和 generation；旧 refresh 随即失效。 |
| 撤销 | 单会话设置 `revoked_at`；全会话或改密递增 Admin `auth_version`。 |
| 明文边界 | token 明文不进入数据库、日志、审计或备份。 |

### 5.2 文件用户身份域与配额

#### 5.2.1 `file_users`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 文件用户 ID。 |
| `username` | `VARCHAR(64)` | `NOT NULL` | — | 原始用户名。 |
| `normalized_username` | `VARCHAR(64)` ASCII | `NOT NULL` | UNIQUE | 规范用户名。 |
| `password_hash` | `VARBINARY(255)` | `NOT NULL` | — | PHC 编码哈希。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ACTIVE,DISABLED)` | 用户状态。 |
| `can_read` | `BOOLEAN` | `NOT NULL DEFAULT TRUE` | `CHECK IN (0,1)` | 读取权限。 |
| `can_write` | `BOOLEAN` | `NOT NULL DEFAULT FALSE` | `CHECK IN (0,1)` | 写入权限。 |
| `can_delete` | `BOOLEAN` | `NOT NULL DEFAULT FALSE` | `CHECK IN (0,1)` | 删除权限。 |
| `auth_version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | Basic 认证安全版本。 |
| `quota_bytes` | `BIGINT UNSIGNED` | `NOT NULL` | — | 逻辑字节配额。 |
| `logical_used_bytes` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | `CHECK (<= quota_bytes)` | ACTIVE 文件用量。 |
| `reserved_bytes` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | 条件更新保证不超配额 | 上传字节预占。 |
| `active_file_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | ACTIVE 文件计数。 |
| `reserved_entry_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | Entry 预占计数。 |
| `failed_login_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 账号级失败计数。 |
| `locked_until` | `DATETIME(6)` | `NULL` | INDEX | 账号锁定截止。 |
| `password_changed_at` | `DATETIME(6)` | `NULL` | — | 最近改密时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 配额预占 | 条件更新验证 `requested <= quota - logical_used - reserved`，避免超卖和无符号溢出。 |
| 根创建 | 同一事务插入 User 和持久根 Entry，事务外不能观察到缺根 User。 |
| 来源限速 | Admin/File 账号锁定持久化在主体行；来源 key 使用进程内有界 TTL limiter。不存在账号走相同路径和通用响应。 |

## 6. 文件树、内容、上传与配额

### 6.1 `entries`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK；UNIQUE(`id`,`user_id`) | Entry ID。 |
| `user_id` | `BINARY(16)` | `NOT NULL` | FK → `file_users.id`；INDEX | 文件树所有者。 |
| `parent_id` | `BINARY(16)` | `NULL` | 复合 FK (`parent_id`,`user_id`) → `entries(id,user_id)` | NULL 只允许根。 |
| `name` | `VARCHAR(255)` | `NOT NULL` | — | 原始段名；根为空。 |
| `normalized_name` | `VARBINARY(1020)` | `NOT NULL` | — | 规范化 UTF-8 字节；根为空。 |
| `kind` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (DIRECTORY,FILE)` | Entry 类型。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ACTIVE,DELETED)` | Entry 状态。 |
| `content_id` | `BINARY(16)` | `NULL` | FK → `content_objects.id`；INDEX | 文件 Content；删除后保留。 |
| `etag_version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | 强 ETag 版本输入。 |
| `deleted_at` | `DATETIME(6)` | `NULL` | 与 state 成对检查 | 逻辑删除时间。 |
| `active_normalized_name` | `VARBINARY(1020)` GENERATED | `NULL` | UNIQUE(`user_id`,`parent_id`,`active_normalized_name`) | ACTIVE 非根规范名，否则 NULL。 |
| `root_user_id` | `BINARY(16)` GENERATED | `NULL` | UNIQUE | 根时为 User ID，否则 NULL。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 跨用户隔离 | 复合父外键阻止跨 User 父子关系。 |
| 类型形状 | FILE 的 `content_id` 非空，DIRECTORY 为空；根必须是 ACTIVE 目录。 |
| 唯一性 | 生成列唯一索引保证 ACTIVE 兄弟规范名唯一、每 User 最多一个根。 |
| 查询索引 | `(user_id,parent_id,state,normalized_name,id)` 支持目录 keyset；`(user_id,state,content_id,id)` 支持引用与用量检查。 |
| Repository 责任 | 父为 ACTIVE 目录、至少一个根、根保护、无环和 DELETED 祖先不可见。 |

不建立闭包表。路径解析逐段查询；ID 查询、搜索和统计以有界祖先检查排除 DELETED 祖先，目录移动只
更新必要节点。

### 6.2 `content_objects`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Content ID。 |
| `sha256` | `BINARY(32)` | `NOT NULL` | UNIQUE(`sha256`,`size_bytes`) | 逻辑字节摘要。 |
| `size_bytes` | `BIGINT UNSIGNED` | `NOT NULL` | 联合 UNIQUE | 逻辑长度，允许空文件。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (WRITING,AVAILABLE,FAILED,DELETED,RECLAIMED)` | Content 状态。 |
| `active_placement_id` | `BINARY(16)` | `NULL` | 后加复合 FK | 当前权威 Placement。 |
| `writer_owner_id` | `BINARY(16)` | `NULL` | 组合检查 | 当前 writer owner。 |
| `writer_fence` | `BIGINT UNSIGNED` | `NULL` | 组合检查；`CHECK (>0 OR NULL)` | writer Fence。 |
| `writer_lease_expires_at` | `DATETIME(6)` | `NULL` | INDEX(`state`,`writer_lease_expires_at`,`id`) | writer 到期。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `strong_verified_at` | `DATETIME(6)` | `NULL` | — | 最近强校验时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | INDEX(`state`,`updated_at`,`id`) | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 不可变身份 | `(sha256,size_bytes)` 唯一且创建后不可更新。 |
| 当前指针 | AVAILABLE 当且仅当 pointer 非空；后加 FK 保证 pointer 属于同一 Content。 |
| 发布守卫 | pointer 必须指向 `replica_no=0` 的 LIVE Placement，由锁定双方的事务保证。 |
| writer | owner/Fence/expiry 整组存在或整组为空；超时行可恢复扫描。 |

### 6.3 `upload_sessions`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | UploadSession ID。 |
| `user_id` | `BINARY(16)` | `NOT NULL` | FK → `file_users.id`；UNIQUE(`user_id`,`idempotency_key_hash`) | 上传用户。 |
| `idempotency_key_hash` | `BINARY(32)` | `NOT NULL` | 联合 UNIQUE | 幂等键摘要。 |
| `request_id` | `VARBINARY(128)` | `NOT NULL` | INDEX | 请求 ID。 |
| `state` | `VARCHAR(24)` ASCII | `NOT NULL` | `CHECK IN (ACCEPTING,SPOOLED,RESOLVING,WAITING_CONTENT,WRITING,COMMITTING,SUCCEEDED,FAILED)` | 上传状态。 |
| `parent_entry_id` | `BINARY(16)` | `NOT NULL` | 复合 FK (`parent_entry_id`,`user_id`) → `entries(id,user_id)` | 目标父目录。 |
| `target_name` | `VARCHAR(255)` | `NOT NULL` | — | 原始目标名。 |
| `target_normalized_name` | `VARBINARY(1020)` | `NOT NULL` | — | 规范目标名。 |
| `target_entry_id` | `BINARY(16)` | `NULL` | FK → `entries.id` | 覆盖目标或成功 Entry。 |
| `expected_etag_version` | `BIGINT UNSIGNED` | `NULL` | `CHECK (>0 OR NULL)` | 覆盖前置条件。 |
| `declared_size_bytes` | `BIGINT UNSIGNED` | `NULL` | — | 客户端声明长度。 |
| `declared_sha256` | `BINARY(32)` | `NULL` | — | 客户端声明摘要。 |
| `actual_size_bytes` | `BIGINT UNSIGNED` | `NULL` | 状态形状检查 | Spool 实际长度。 |
| `actual_sha256` | `BINARY(32)` | `NULL` | 状态形状检查 | 独立计算摘要。 |
| `spool_id` | `BINARY(16)` | `NULL` | UNIQUE | 不含路径的 Spool 标识。 |
| `spool_cleanup_state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (NONE,OWNED,CLEANED,FAILED)` | Spool 清理责任。 |
| `content_id` | `BINARY(16)` | `NULL` | FK → `content_objects.id`；INDEX | 收敛后的 Content。 |
| `reserved_bytes` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 字节预占。 |
| `reserved_entry_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | `CHECK (<=1)` | Entry 预占。 |
| `reservation_state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (HELD,SETTLED,RELEASED)` | 配额责任。 |
| `owner_id` | `BINARY(16)` | `NULL` | 组合检查 | 恢复 owner。 |
| `owner_fence` | `BIGINT UNSIGNED` | `NULL` | 组合检查；`CHECK (>0 OR NULL)` | owner Fence。 |
| `owner_expires_at` | `DATETIME(6)` | `NULL` | INDEX(`state`,`owner_expires_at`,`expires_at`,`id`) | owner 到期。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `expires_at` | `DATETIME(6)` | `NOT NULL` | INDEX | Session 过期。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 创建 | Session 和 User 配额预占同事务完成，并发生在读取请求体之前。 |
| 提交 | Entry 切换、用量差额、预占结算、Session SUCCEEDED 和旧 Content 引用释放同事务。 |
| 恢复 | FAILED 不等于清理完成；Spool 与 reservation 分别记录责任。 |
| 路径安全 | `spool_id` 只能由应用解析到配置的 Spool 根，数据库不保存绝对宿主机路径。 |

## 7. 存储目标、Placement 与 HM-SMR 私有表

### 7.1 `storage_targets`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 稳定 target UUID。 |
| `backend_kind` | `VARCHAR(32)` ASCII | `NOT NULL` | `CHECK (= HM_SMR_ZONEFS)` | P0 后端类型。 |
| `identity_kind` | `VARCHAR(32)` ASCII | `NOT NULL` | UNIQUE(`identity_kind`,`normalized_identity`) | WWN 或批准组合类型。 |
| `normalized_identity` | `VARBINARY(512)` | `NOT NULL` | 联合 UNIQUE | 永久设备身份。 |
| `label` | `VARCHAR(128)` | `NOT NULL` | — | 管理展示标签。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL DEFAULT DISABLED` | `CHECK IN (DISABLED,ACTIVE,DRAINING,REMOVED)` | Target 状态。 |
| `geometry_sha256` | `BINARY(32)` | `NOT NULL` | — | 注册几何摘要。 |
| `geometry_generation` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | 当前几何代次。 |
| `zone_size_bytes` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 注册 Zone 大小。 |
| `zone_count` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 注册 Zone 数。 |
| `observed_device_node` | `VARBINARY(4096)` | `NULL` | — | 最近设备节点，非权威。 |
| `observed_mount_path` | `VARBINARY(4096)` | `NULL` | — | 最近 zonefs 挂载点，非权威。 |
| `observed_capacity_bytes` | `BIGINT UNSIGNED` | `NULL` | — | 最近容量。 |
| `observed_writable_bytes` | `BIGINT UNSIGNED` | `NULL` | `CHECK (NULL OR <= observed_capacity_bytes)` | 最近保守可写容量。 |
| `observed_health` | `VARCHAR(16)` ASCII | `NULL` | `CHECK IN (PASSED,DEGRADED,FAILED) OR NULL` | 最近核验结果。 |
| `observed_checks` | `JSON` | `NULL` | 有界脱敏 schema | HM 类型、身份、挂载来源、zonefs、服务写检查和 SMART 摘要。 |
| `observed_at` | `DATETIME(6)` | `NULL` | INDEX | 最近观察时间。 |
| `observation_expires_at` | `DATETIME(6)` | `NULL` | INDEX | 缓存过期时间。 |
| `removed_at` | `DATETIME(6)` | `NULL` | 与 REMOVED 成对检查 | 逻辑移除时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 注册时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 永久身份 | `(identity_kind,normalized_identity)` 唯一且 REMOVED 后继续占用；设备路径绝不是身份。 |
| 观察边界 | `observed_*` 是可覆盖的最新缓存，不参与外键或分配授权；任何介质动作前实时核验。 |
| 激活串行化 | 激活事务取得 `target-activation` Lease/Fence，再验证当前 P0 目标数量和实时设备状态。 |
| 移除 | REMOVED 为终态；有受保护 Placement、Job 或历史引用时拒绝。 |

### 7.2 `content_placements`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK；UNIQUE(`content_id`,`id`)；UNIQUE(`id`,`target_id`) | Placement ID。 |
| `content_id` | `BINARY(16)` | `NOT NULL` | FK → `content_objects.id`；UNIQUE(`content_id`,`replica_no`,`generation`) | Content。 |
| `target_id` | `BINARY(16)` | `NOT NULL` | FK → `storage_targets.id`；INDEX(`target_id`,`state`,`id`) | Target。 |
| `replica_no` | `TINYINT UNSIGNED` | `NOT NULL DEFAULT 0` | `CHECK (=0)` | P0 副本号。 |
| `generation` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)`；联合 UNIQUE | Content generation。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (PLANNED,WRITING,LIVE,FAILED,GARBAGE,RECLAIMED)` | Placement 状态。 |
| `physical_bytes` | `BIGINT UNSIGNED` | `NOT NULL` | — | 计划物理占用。 |
| `writer_owner_id` | `BINARY(16)` | `NULL` | 组合检查 | writer owner。 |
| `writer_fence` | `BIGINT UNSIGNED` | `NULL` | 组合检查；`CHECK (>0 OR NULL)` | writer Fence。 |
| `writer_lease_expires_at` | `DATETIME(6)` | `NULL` | INDEX(`state`,`writer_lease_expires_at`,`id`) | writer 到期。 |
| `planned_at` | `DATETIME(6)` | `NOT NULL` | — | Extent 计划提交时间。 |
| `write_started_at` | `DATETIME(6)` | `NULL` | — | 写入开始。 |
| `write_completed_at` | `DATETIME(6)` | `NULL` | — | 写入完成。 |
| `strong_verified_at` | `DATETIME(6)` | `NULL` | LIVE 形状检查 | 强回读校验时间。 |
| `verified_sha256` | `BINARY(32)` | `NULL` | LIVE 形状检查 | 强校验摘要。 |
| `media_touch_state` | `VARCHAR(16)` ASCII | `NOT NULL DEFAULT UNKNOWN` | `CHECK IN (NO,YES,UNKNOWN)` | 是否可能触及介质。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| P0 副本 | `replica_no=0`；同 Content/generation 唯一。 |
| LIVE | 必须有强校验时间和摘要；发布事务比较摘要与 Content。 |
| 所有权 | owner/Fence/expiry 整组一致；旧 owner 的更新必须匹配当前 Fence 和未过期租约。 |
| 不可变计划 | 已提交计划的 Content、Target、generation 和 physical bytes 不可就地修改。 |

### 7.3 `hm_smr_extents`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Extent ID。 |
| `placement_id` | `BINARY(16)` | `NOT NULL` | 复合 FK (`placement_id`,`target_id`) → `content_placements(id,target_id)`；UNIQUE(`placement_id`,`ordinal`) | Placement。 |
| `target_id` | `BINARY(16)` | `NOT NULL` | FK → `storage_targets.id`；INDEX(`target_id`,`geometry_generation`,`zone_no`,`physical_offset`) | Target。 |
| `ordinal` | `BIGINT UNSIGNED` | `NOT NULL` | 联合 UNIQUE | 从 0 开始的顺序号。 |
| `geometry_generation` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 计划几何代次。 |
| `zone_no` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 非零 Zone。 |
| `zone_type` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK (=SEQUENTIAL)` | Zone 类型。 |
| `physical_offset` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (MOD(...,4096)=0)` | 物理 offset。 |
| `physical_length` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0 AND MOD(...,4096)=0)` | 对齐物理长度。 |
| `logical_length` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0 AND <= physical_length)` | 有效逻辑长度。 |
| `planned_write_pointer` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (MOD(...,4096)=0)` | 计划时写指针。 |
| `media_touch_state` | `VARCHAR(16)` ASCII | `NOT NULL DEFAULT UNKNOWN` | `CHECK IN (NO,YES,UNKNOWN)` | 触及介质证据。 |
| `last_verified_at` | `DATETIME(6)` | `NULL` | — | 最近范围核验。 |
| `last_verify_result` | `VARCHAR(16)` ASCII | `NULL` | `CHECK IN (PASSED,FAILED) OR NULL` | 核验结果。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 计划创建时间。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 范围 | 非零 Sequential Zone；offset/物理长度 4096 对齐；逻辑长度不超过物理长度。 |
| 不可变性 | 顺序、范围、Target 和 geometry generation 创建后不可更新。 |
| Repository 责任 | ordinal 连续、逻辑长度和等于 Content、物理范围合法且不重叠、写前再次核验实时写指针。 |

### 7.4 `zone_observations`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `target_id` | `BINARY(16)` | `NOT NULL` | PK(1)；FK → `storage_targets.id` | Target。 |
| `geometry_generation` | `BIGINT UNSIGNED` | `NOT NULL` | PK(2)；`CHECK (>0)` | 几何代次。 |
| `zone_no` | `BIGINT UNSIGNED` | `NOT NULL` | PK(3) | Zone 编号。 |
| `zone_type` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (CONVENTIONAL,SEQUENTIAL)` | Zone 类型。 |
| `condition` | `VARCHAR(24)` ASCII | `NOT NULL` | — | 设备报告 condition。 |
| `start_offset` | `BIGINT UNSIGNED` | `NOT NULL` | — | Zone 起始。 |
| `capacity_bytes` | `BIGINT UNSIGNED` | `NOT NULL` | — | Zone 容量。 |
| `write_pointer` | `BIGINT UNSIGNED` | `NOT NULL` | — | 观察写指针。 |
| `scan_id` | `BINARY(16)` | `NOT NULL` | INDEX(`target_id`,`scan_id`,`zone_no`) | 扫描批次。 |
| `error_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏异常类别。 |
| `observed_at` | `DATETIME(6)` | `NOT NULL` | INDEX(`target_id`,`observed_at`) | 观察时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 缓存更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 更新 | 只有更新的 `observed_at` 可以覆盖现行值。 |
| 非权威性 | Extent 不引用此表；缓存缺失或过期不能授权分配、写入或 Reset。 |
| 验证 | M2 用代表性 Zone 数量测试扫描时延、upsert 写放大和陈旧观察行为。 |

### 7.5 `zone_quarantine_incidents`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 事故轮次 ID。 |
| `target_id` | `BINARY(16)` | `NOT NULL` | FK → `storage_targets.id` | Target。 |
| `geometry_generation` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 几何代次。 |
| `zone_no` | `BIGINT UNSIGNED` | `NOT NULL` | — | Zone 编号。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (QUARANTINED,RESETTING,RESOLVED)` | 事故状态。 |
| `open_incident` | `TINYINT UNSIGNED` GENERATED | `NULL` | UNIQUE(`target_id`,`geometry_generation`,`zone_no`,`open_incident`) | 未解决时 1，否则 NULL。 |
| `reason_category` | `VARCHAR(64)` ASCII | `NOT NULL` | — | 脱敏隔离原因。 |
| `source_placement_id` | `BINARY(16)` | `NULL` | FK → `content_placements.id` | 来源 Placement。 |
| `source_job_id` | `BINARY(16)` | `NULL` | FK → `jobs.id` | 来源 Job。 |
| `reset_owner_id` | `BINARY(16)` | `NULL` | RESETTING 形状检查 | Reset owner。 |
| `reset_fence` | `BIGINT UNSIGNED` | `NULL` | RESETTING 形状检查；`CHECK (>0 OR NULL)` | Reset Fence。 |
| `first_observed_at` | `DATETIME(6)` | `NOT NULL` | — | 首次观察。 |
| `last_observed_at` | `DATETIME(6)` | `NOT NULL` | `CHECK (>= first_observed_at)` | 最近观察。 |
| `resolved_at` | `DATETIME(6)` | `NULL` | RESOLVED 形状检查 | 解决时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

生成列令未解决状态为 1、已解决状态为 NULL，因此同一 Zone 同时最多一个未解决轮次，又能保留多次事故
历史。RESETTING 必须有 owner/Fence；RESOLVED 必须有解决时间。

## 8. Job、Lease 与恢复所有权

### 8.1 `runtime_leases`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `lease_key` | `VARCHAR(191)` ASCII | `NOT NULL` | PK | 稳定职责键。 |
| `owner_id` | `BINARY(16)` | `NULL` | 组合检查 | 当前 owner。 |
| `fence` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 单调 Fence；0 为未取得。 |
| `expires_at` | `DATETIME(6)` | `NULL` | INDEX | 到期时间。 |
| `acquired_at` | `DATETIME(6)` | `NULL` | — | 最近取得时间。 |
| `renewed_at` | `DATETIME(6)` | `NULL` | — | 最近续租时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 初始 `lease_key` | 作用 |
| :--- | :--- |
| `instance` | 数据库实例服务所有权。 |
| `write-scheduler` | 写入调度。 |
| `gc` | GC。 |
| `device-maintenance` | 设备维护。 |
| `target-activation` | Target 激活串行化。 |
| `schema-maintenance` | Schema 维护。 |
| `job-scheduler` | Job 调度。 |

取得过期 Lease 的条件更新同时写新 owner、`fence=fence+1` 和 expiry；续租与释放包含旧 owner/Fence。
Fence 达上限时失败关闭，不回绕；事务用数据库时间裁决。

### 8.2 `jobs`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Job ID。 |
| `type` | `VARCHAR(32)` ASCII | `NOT NULL` | INDEX(`type`,`state`,`created_at`,`id`) | Job 类型。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL DEFAULT PENDING` | `CHECK IN (PENDING,RUNNING,SUCCEEDED,FAILED,CANCELLED)` | Job 状态。 |
| `priority` | `INT UNSIGNED` | `NOT NULL DEFAULT 100` | INDEX(`state`,`lease_expires_at`,`priority`,`created_at`,`id`) | 领取优先级。 |
| `target_type` | `VARCHAR(32)` ASCII | `NOT NULL` | INDEX | 稳定目标类型。 |
| `target_id` | `BINARY(16)` | `NOT NULL` | INDEX | 稳定目标 ID。 |
| `requested_by_type` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ADMIN,SYSTEM)` | 请求主体类型。 |
| `requested_by_id` | `BINARY(16)` | `NULL` | — | Admin ID；系统为空。 |
| `request_id` | `VARBINARY(128)` | `NOT NULL` | INDEX | 请求 ID。 |
| `idempotency_key_hash` | `BINARY(32)` | `NOT NULL` | UNIQUE(`type`,`target_type`,`target_id`,`idempotency_key_hash`) | 幂等摘要。 |
| `attempt_no` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 当前/最近尝试编号。 |
| `max_attempts` | `INT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 最大尝试数。 |
| `owner_id` | `BINARY(16)` | `NULL` | RUNNING 形状检查 | 当前 owner。 |
| `fence` | `BIGINT UNSIGNED` | `NULL` | RUNNING 形状检查；`CHECK (>0 OR NULL)` | 当前 Fence。 |
| `lease_expires_at` | `DATETIME(6)` | `NULL` | RUNNING 形状检查；INDEX | 当前执行租约。 |
| `progress_current` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 当前进度。 |
| `progress_total` | `BIGINT UNSIGNED` | `NULL` | `CHECK (NULL OR >= progress_current)` | 可空总量。 |
| `progress_unit` | `VARCHAR(32)` ASCII | `NULL` | — | 进度单位。 |
| `progress_cursor` | `VARBINARY(1024)` | `NULL` | — | 有界稳定游标。 |
| `progress_details` | `JSON` | `NULL` | 有界版本化 schema | 非关系权威的脱敏进度。 |
| `recursive_user_id` | `BINARY(16)` | `NULL` | FK → `file_users.id` | 递归删除 User；其他类型为空。 |
| `recursive_root_entry_id` | `BINARY(16)` | `NULL` | 复合 FK → `entries(id,user_id)` | 已隐藏目录根。 |
| `recursive_root_version` | `BIGINT UNSIGNED` | `NULL` | `CHECK (>0 OR NULL)` | 确认时根版本。 |
| `released_logical_bytes` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 递归删除已释放字节。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `cancel_requested_at` | `DATETIME(6)` | `NULL` | — | 取消请求。 |
| `available_at` | `DATETIME(6)` | `NOT NULL` | INDEX | 可领取时间。 |
| `started_at` | `DATETIME(6)` | `NULL` | — | 最近尝试开始。 |
| `completed_at` | `DATETIME(6)` | `NULL` | 终态形状检查 | 完成时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 领取 | 只有 PENDING 且 `available_at` 已到的 Job 可进入 RUNNING；同时递增 attempt、写 owner/Fence/expiry。 |
| 旧 owner | 任一进度或终态更新都匹配 ID、RUNNING、owner、Fence 和未过期租约。 |
| 尝试历史 | 本表只保存当前/最近尝试；每次开始与结果写 `audit_events`，不为重复字段另建表。 |
| 递归删除 | `type=RECURSIVE_DELETE` 时三个 `recursive_*` 字段整组存在；其他类型整组为空。游标只沿稳定 Entry ID 子树。 |

## 9. 审计与认证节流

### 9.1 `audit_events`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 审计事件 ID。 |
| `occurred_at` | `DATETIME(6)` | `NOT NULL` | INDEX(`domain`,`occurred_at` DESC,`id` DESC) | 事件时间。 |
| `domain` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ADMIN,FILE,SYSTEM)` | 审计域。 |
| `actor_type` | `VARCHAR(16)` ASCII | `NOT NULL` | INDEX | 服务端推导主体类型。 |
| `actor_id` | `BINARY(16)` | `NULL` | INDEX；无 FK | 主体 ID 快照。 |
| `actor_display` | `VARCHAR(128)` | `NULL` | — | 脱敏主体名。 |
| `action` | `VARCHAR(96)` ASCII | `NOT NULL` | INDEX | 稳定动作 code。 |
| `target_type` | `VARCHAR(32)` ASCII | `NOT NULL` | INDEX | 目标类型。 |
| `target_id` | `BINARY(16)` | `NULL` | INDEX；无 FK | 目标 ID 快照。 |
| `target_display` | `VARCHAR(512)` | `NULL` | — | 脱敏目标显示值。 |
| `result` | `VARCHAR(16)` ASCII | `NOT NULL` | INDEX | 稳定结果类别。 |
| `reason` | `VARCHAR(512)` | `NULL` | Admin 管理写操作 1–512 字符 | 用户提供原因。 |
| `request_id` | `VARBINARY(128)` | `NOT NULL` | INDEX | 请求 ID。 |
| `source_address_hash` | `BINARY(32)` | `NULL` | — | 来源地址摘要。 |
| `source_logical_path` | `VARCHAR(2048)` | `NULL` | — | 移动源逻辑路径。 |
| `target_logical_path` | `VARCHAR(2048)` | `NULL` | — | 文件目标逻辑路径。 |
| `bytes_transferred` | `BIGINT UNSIGNED` | `NULL` | — | 文件操作字节数。 |
| `error_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏错误类别。 |
| `detail_version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | details schema 版本。 |
| `details` | `JSON` | `NULL` | 有界脱敏 schema | 非关系权威详情。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 保留 | actor/target 是事件快照，不设阻碍主体软删除的外键。 |
| 分页 | Admin/File 通过 `domain` 分开查询；主体、动作、目标、结果、request ID 和时间均有受控索引。 |
| 禁止内容 | 密码、密码哈希、token/hash、SQL、文件内容、DSN、Spool/设备绝对路径和堆栈。 |
| Job 尝试 | Job 开始、接管、成功、失败和取消均记录事件，替代独立 attempt 历史表。 |

## 10. 初始数据与空库初始化

### 10.1 固定初始数据

| 初始化对象 | 固定内容 |
| :--- | :--- |
| Schema | 首条 `schema_migrations` INITIALIZE/RUNNING 行生成 product marker 与 database UUID。 |
| 权限 | 二进制携带稳定 permission manifest；不创建权限目录表。 |
| 角色 | 创建不可改 code 的内置 `SUPER_ADMIN` 及全部权限绑定。 |
| Admin | 创建固定 `admin`、随机盐 PHC(`admininit`)、`must_change_password=true`，并绑定 `SUPER_ADMIN`。 |
| Lease | 创建第 8.1 节固定 key 的空槽，不预置 owner 或有效 expiry。 |

`admininit` 明文只来自已批准的编译时常量，不进入 SQL、Migration history、日志、审计或备份。首次改密
事务写新随机盐哈希、清除 `must_change_password`、递增 `auth_version` 并撤销全部引导 Session；完成前
readiness 失败。

### 10.2 初始化判定

启动先验证配置和 MySQL 8.4，再以固定名称取得 MySQL advisory lock，避免两个空库初始化者竞争。

| 数据库状态 | 行为 |
| :--- | :--- |
| 真空数据库 | 先建 `schema_migrations` 并写 RUNNING marker，执行 V1，校验 manifest/初始数据后标记 SUCCEEDED。 |
| 完整支持版本 | 验证成功版本、manifest、固定权限/角色/Admin，再取得实例 Lease；不重写 Schema。 |
| ZoneVault 旧版本 | 取得 schema-maintenance Lease/Fence，追加 UP/RUNNING 尝试并执行有序 Migration；成功前不开放 API。 |
| 非空但无 marker | 视为外部或错误数据库，拒绝初始化和 readiness，不删除对象。 |
| RUNNING/FAILED 或对象不完整 | 只按 journal 证明安全的同版本恢复或补偿；不能证明时失败关闭。 |
| 数据库版本更新或 history/manifest 漂移 | 拒绝启动和 readiness，不猜测兼容。 |

advisory lock 只覆盖第一张表尚不存在的窗口，不代替持久 Lease/Fence。锁名由数据库名固定哈希生成，
不含 DSN 或密码。

## 11. Migration、失败回滚与发布

| 规则 | 要求 |
| :--- | :--- |
| 发布资源 | 每个 Migration 包含版本、名称、前置版本/manifest、步骤、后置验证、补偿、计划 SHA-256 和应用版本范围；已发布版本不可改写。 |
| DDL 现实 | MySQL 单条 DDL 原子但多条 DDL 不构成事务；每步前后更新 `schema_migrations` journal。 |
| 演进顺序 | 优先 expand → backfill → validate → contract；backfill 用有界 keyset 和稳定游标。 |
| 失败补偿 | 只处理本 attempt 创建且 manifest 精确匹配的对象；补偿后重验旧 manifest。 |
| 不可逆步骤 | 发布前建立并验证恢复副本，不在普通启动中自动 contract。 |
| 成功提交 | 全部后置检查通过后把本 attempt 标记 SUCCEEDED；唯一生成列阻止重复成功版本。 |
| 服务门禁 | 成功版本、manifest、固定数据和实例 Lease 全部通过前不注册业务路由。 |

## 12. 备份与受控恢复格式

| 项目 | 规则 |
| :--- | :--- |
| Header | 魔数 `ZONEVAULT-METADATA-BACKUP`、格式/Schema 版本、database UUID、创建时间、固定表 manifest、行数和整体 SHA-256。 |
| 负载 | 导出器生成的受限 SQL 数据表示；导入器有界解析固定 INSERT 子集，绝不直接执行上传文本。 |
| 拒绝输入 | DDL、注释指令、变量、函数、表达式、未知表/列、重复表段、额外语句和尾随内容。 |
| 写入 | 只通过内置映射和参数化语句，在单一事务内按父子拓扑写入；任一错误全部回滚。 |
| 目标 | 当前版本结构完整且除固定种子外无业务行；不覆盖、不合并活动数据。 |
| 循环引用 | 先插入无 pointer 的非可读 Content，再插入 Placement/Extent、恢复 pointer，最后插入 Entry。 |
| 敏感性 | 备份含密码哈希、用户名、文件名和审计，按高敏感数据处理；响应禁止缓存。 |

### 12.1 固定表集

| 分类 | 表 | 规则 |
| :--- | :--- | :--- |
| 固定清单 | permission manifest、内置 `admin_roles` 和对应 `admin_role_permissions` | 只写 Header；目标 Migration 生成并验证。 |
| 权威元数据 | `admin_principals`、自定义 `admin_roles`/`admin_role_permissions`、`admin_role_bindings`、`file_users`、`entries`、`content_objects`、`storage_targets`、`content_placements`、`hm_smr_extents`、`zone_quarantine_incidents` | 导出；`storage_targets.observed_*` 导入时清空。 |
| 持久工作 | `upload_sessions`、`jobs` | 导出；导入时清除 owner/expiry，使恢复器按状态接管。 |
| 历史 | `audit_events` | 导出并保留事件 ID/时间。 |
| Schema | marker、database UUID、版本、history | 只进入签名 Header；目标 Schema 由当前二进制先安装验证。 |
| 排除 | `admin_sessions`、`runtime_leases`、`zone_observations` | 不导出；凭据或可重建运行状态。 |

恢复提交后，Lease 和 Admin Session 为空，Job/Placement/Content writer 所有权过期，Target 最新观察与
Zone observation 为空；服务重新核验 Schema、引用/用量和真实 Target 后才开放 readiness。恢复不写介质，
也不声称恢复文件字节。

## 13. 必需查询与索引门禁

| 查询族 | 主要索引起点 |
| :--- | :--- |
| 目录列表/逐段路径 | Entry `(user,parent,state,normalized_name,id)` |
| Entry 祖先可见性 | Entry `(user,id,parent,state)` |
| Content 身份收敛 | Content `(sha256,size)` unique |
| Content ACTIVE 引用 | Entry `(user,state,content,id)` |
| 过期上传/writer | Session/Content/Placement `(state,expiry,id)` |
| 当前 Placement | Content 主键读 pointer，再按 Placement 主键；禁止 `MAX(generation)` |
| Zone 占用/GC | Extent `(target,geometry,zone,offset)`，Placement `(target,state,id)` |
| 未解决 Quarantine | unique `(target,geometry,zone,open_incident)` |
| Job 领取/管理 | `(state,lease_expiry,priority,created,id)`、`(type,state,created,id)` |
| Audit | `(domain,time,id)` 加主体/动作/目标/结果/request ID 的受控组合 |
| Reconcile | 各状态表 `(state,updated_at,id)` 和外键反向索引 |

实现 DDL 前必须记录代表性数据量的 `EXPLAIN`，证明上述在线查询无无界全表扫描。

## 14. 一致性与故障验证矩阵

### 14.1 DDL/Repository 约束测试

| 测试族 | 必须覆盖 |
| :--- | :--- |
| 唯一性 | Content 身份、ACTIVE 同名 Entry、User 根、Placement generation、成功 Schema 版本和未解决 Quarantine 的并发冲突。 |
| 引用与形状 | 跨 User 父引用、文件/目录 Content、P0 replica、Extent 对齐/长度、Content active pointer 同 Content。 |
| 事务守卫 | 父状态、目录环、Extent 连续/覆盖、配额更新、最后引用删除、最后 Super Admin。 |
| 递归删除 | 根隐藏与 Job 同时提交或同时不存在；类型化字段和游标可幂等续跑。 |
| Lease/Fence | Lease 重取递增 Fence；旧 owner 不能提交 Job、Placement、Quarantine、Migration 或进度。 |
| 历史保留 | 所有业务外键无 CASCADE DELETE；软删除后审计和物理历史仍可查。 |
| 认证 | refresh 并发轮换只有一个成功；旧 token、撤销 Session、旧 auth_version 和账号锁定全部拒绝。 |

### 14.2 初始化与 Migration

| 场景 | 期望 |
| :--- | :--- |
| 真空初始化 | 一次创建 18 表、全部键/索引/`CHECK`、固定角色/Admin/Lease，并验证 manifest。 |
| 双初始化者 | 只有一个执行，另一方只观察最终一致结果。 |
| 故障注入 | 每步前后退出后，结果是真空或存在可证明恢复/补偿且 readiness 关闭的 marker。 |
| 漂移拒绝 | 非空无 marker、缺对象、错误约束、成功版本缺口、checksum 漂移和新版本数据库均拒绝。 |
| 升级补偿 | 每步失败后恢复旧 manifest，旧版本仍可读；旧 Fence 不能提交。 |
| 幂等种子 | 重试不重复权限、角色、Admin 或覆盖用户修改。 |

### 14.3 备份恢复

| 测试族 | 必须覆盖 |
| :--- | :--- |
| 往返 | 固定表集、最大允许输入、Content/Placement 循环引用、密码哈希和审计保留。 |
| 拒绝 | 截断/篡改 checksum、未知表/列/SQL、重复主键、错误外键、错误 Schema 版本。 |
| 原子性 | 任一解析、约束或提交失败时无部分数据，临时文件始终清理。 |
| 排除 | Session/token、Lease、Target `observed_*` 和 Zone observation 不进入备份。 |
| 恢复门禁 | 引用、用量、active pointer、Job owner 和实时 Target 核验通过前 readiness 关闭。 |

测试只使用临时 MySQL、临时目录和合成设备标识。自动化结果不能替代 M7 真实硬件验收。

## 15. M2 分阶段退出条件

| 阶段 | 状态 | 退出证据 |
| :--- | :--- | :--- |
| M2-D1 逻辑 Schema 设计 | `IN_PROGRESS` | 本文获批准，所有 M1 不变量有 DDL/Repository/启动责任。 |
| M2-D2 Migration 与初始化实现 | `NOT_STARTED` | SQL/Go、固定 manifest、空库及失败注入测试。 |
| M2-D3 备份恢复实现 | `NOT_STARTED` | 固定格式、有界解析、事务回滚和敏感字段排除测试。 |
| M2-D4 性能与完整门禁 | `NOT_STARTED` | 代表性 EXPLAIN/Zone observation 测试及全量隔离 MySQL 门禁。 |

M2 只有 D1 至 D4 全部完成、相关需求达到 `VERIFIED` 且用户批准后才能退出。本文获批本身只完成设计，
不能替代 DDL、Migration、备份恢复或测试。

## 16. 待评审结论

| 编号 | 待确认内部表示 |
| :---: | :--- |
| 1 | Schema marker、尝试 journal 与成功 history 合并为 `schema_migrations`。 |
| 2 | 首次引导只由固定 Admin `must_change_password` 表达，不保留 `system_state`。 |
| 3 | 权限目录由二进制 manifest 固定，数据库只保存 `permission_code` 绑定。 |
| 4 | 每个 Admin Session 一行保存当前 access/refresh hash，不保留独立 token 历史表。 |
| 5 | Target 最新观察合入 `storage_targets`；Zone observation 仍为独立持久缓存。 |
| 6 | Job 当前尝试和递归删除游标合入 `jobs`，尝试历史由统一审计表达。 |
| 7 | 账号锁定持久化，来源限速使用单实例内有界 TTL limiter，不建认证节流表。 |
| 8 | 主键继续使用服务端 UUIDv7 `BINARY(16)`；状态继续使用 `VARCHAR + CHECK`。 |
| 9 | 文件树不建闭包表；Content 当前副本继续使用 `active_placement_id`。 |
| 10 | 备份导入只解析固定受限数据子集并参数化写入，不执行上传 SQL。 |

任一结论改变时，先更新本文及受影响约束/测试矩阵，再进入实现。
