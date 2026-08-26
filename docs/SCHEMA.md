# ZoneVault M2 MySQL 8.4 Schema 设计

版本：0.2

状态：草案，待批准后实现

基线：[`PRD.md`](PRD.md) 1.1、[`REQUIREMENTS.md`](REQUIREMENTS.md) 1.1、
[`LIFECYCLE_DESIGN.md`](LIFECYCLE_DESIGN.md) 1.0

## 1. 文档目的与边界

本文把 M1 已批准的状态机、事务边界和恢复责任转换为 MySQL 8.4 的逻辑 DDL 契约。它固定表的
职责、关键字段、约束、索引、初始化和 Migration 行为，为后续 SQL、Go Repository 和隔离 MySQL
测试提供共同输入。

本版仍是设计证据，不是可运行 Schema，不使任何需求成为 `IMPLEMENTED` 或 `VERIFIED`。批准后才会：

1. 建立 Go 项目和 Migration 实现；
2. 生成逐版本的 MySQL 8.4 DDL；
3. 在隔离临时 MySQL 中验证空库初始化、版本门禁、回滚和备份恢复；
4. 把准确的实现位置、测试命令和结果写回需求追踪。

本设计不定义 HTTP 字段、React 类型、Go 包结构，不增加 CLI 命令，也不授权连接开发或生产数据库、
操作真实 HM-SMR/ZBD 设备或活动服务。

### 1.1 需求映射

| 设计范围 | 主要需求 ID |
| :--- | :--- |
| Schema 生命周期与启动门禁 | `ZV-FR-CONFIG-002`、`ZV-FR-OPS-001`、`ZV-FR-OPS-002`、`ZV-FR-SCHEMA-001` 至 `004` |
| 身份、角色、凭据与会话 | `ZV-FR-ID-004`、`005`、`010`、`ZV-FR-ADMIN-006` |
| 文件树、内容、上传和配额 | `ZV-FR-ENTRY-001`、`002`、`004`、`005`、`006`、`008`、`011`、`012`；`ZV-FR-CONTENT-001`、`002`；`ZV-FR-UPLOAD-002`、`004`、`006`；`ZV-FR-QUOTA-001` 至 `003` |
| Target、Placement、Extent 与 Zone | `ZV-FR-TARGET-001`、`003`、`007`；`ZV-FR-PLACE-001` 至 `003`；`ZV-FR-HMSMR-001` 至 `003` |
| 删除、恢复、Job、Lease 与 Fence | `ZV-FR-DELETE-001` 至 `003`、`ZV-FR-GC-001`、`004`、`005`、`ZV-FR-REC-001`、`003`、`ZV-FR-JOB-001`、`002`、`ZV-FR-LEASE-001`、`002` |
| 审计与备份恢复 | `ZV-FR-AUDIT-001`、`002`、`ZV-FR-BACKUP-001` 至 `003` |
| 横向门禁 | `ZV-NFR-DATA-001`、`ZV-NFR-CRASH-001`、`ZV-NFR-DB-001`、`ZV-NFR-TEST-001` |

## 2. Schema 总体规则

### 2.1 数据库与类型约定

| 项目 | 约定 |
| :--- | :--- |
| 数据库 | MySQL 8.4，所有业务表使用 InnoDB。 |
| 字符集 | 数据库默认 `utf8mb4`；面向人的原始文本使用 `utf8mb4_0900_as_cs`，不得依赖默认不区分大小写排序规则表达业务唯一性。 |
| 标识 | 业务主键使用服务端生成的 UUIDv7，数据库表示为 `BINARY(16)`；不得用设备路径、用户名或散列充当主键。 |
| 时间 | 使用 UTC `DATETIME(6)`；数据库连接固定为 `time_zone='+00:00'`。租约判断使用一次数据库时间作为事务裁决点。 |
| 字节和计数 | 文件长度、offset、Fence、版本和计数使用 `BIGINT UNSIGNED`；应用层在运算前检查溢出。 |
| 状态 | 使用 ASCII `VARCHAR` 加 MySQL 8.4 强制执行的 `CHECK`，不使用难以演进的 MySQL `ENUM`。 |
| 布尔值 | 使用 `BOOLEAN`/`TINYINT(1)` 并以 `CHECK (value IN (0,1))` 限定。 |
| 散列 | SHA-256、token 摘要和幂等键摘要使用固定长度 `BINARY(32)`；不保存完整 token。 |
| 密码 | 保存包含算法、参数、随机盐和摘要的 PHC 编码串，列为有界 ASCII `VARBINARY`；不另存明文或可逆密钥。 |
| JSON | 只用于有版本、大小上限且非关系权威的进度或脱敏扩展信息；状态、所有权、目标和可筛选字段必须是普通列。 |
| 删除 | 业务实体保留历史并显式变更状态；外键省略 `ON DELETE/ON UPDATE` 子句，使用 InnoDB 立即检查的默认 `NO ACTION`（等价 `RESTRICT`），不得使用业务级 `CASCADE DELETE`。 |

所有表名和列名使用 `snake_case`。普通业务表至少包含 `created_at`、`updated_at` 和单调 `version`；
仅追加的历史表可以用事件时间代替 `updated_at/version`。DDL 必须显式写出字符集、排序规则、存储引擎、
主键、外键、`CHECK` 和索引，不能依赖服务器默认值。

连接初始化必须验证严格 SQL mode，Repository 禁止 `INSERT IGNORE`、`UPDATE IGNORE`、`REPLACE` 和关闭
`foreign_key_checks`。这些语句可能把约束失败降为警告或绕过校验，重新启用外键检查也不会追溯验证
绕过期间写入的行。

### 2.2 约束责任分层

| 层次 | 必须保证的内容 |
| :--- | :--- |
| DDL | 单行状态/类型一致性、非负数、对齐、稳定唯一键、外键引用、P0 `replica_no=0`、同 Zone 单一未解决 Quarantine。 |
| 短事务与 Repository | 父目录当时为 ACTIVE 目录、根保护、无目录环、状态跃迁、版本 CAS、Content 当前 Placement 为同 Content 的 LIVE 副本、用量守恒、跨 Extent 不重叠。 |
| 启动/Reconcile | 每个 User 恰有一个根、引用和用量汇总、当前 Placement 指针、Zone/Extent 与设备观察漂移、初始权限目录完整性。 |

数据库触发器不承载业务状态机。原因是触发器会隐藏锁顺序和状态推进，难以传入 owner/Fence，也不利于
故障注入。不能由单行 DDL 表达的约束必须由同一 Repository 事务实现，并有并发和回滚测试。

### 2.3 权威边界

- `entries.parent_id + normalized_name` 是路径权威；Schema 不保存权威完整路径。
- `content_objects.active_placement_id` 是当前物理副本的唯一裁决点；不增加 `is_current`。
- `hm_smr_extents` 和 `zone_quarantine_incidents` 是分配/隔离账本；Zone observation 不是分配授权。
- `/dev/sdX`、挂载路径、SMART 与写指针只存在于带时间的观察表，不进入通用 Entry/Content 模型。
- 配置文件仍是运行配置权威；数据库不保存 MySQL 密码、监听地址、Prometheus token 或 Spool 路径。

### 2.4 MySQL 8.4 可实现性依据

- MySQL 8.4 会执行未声明 `NOT ENFORCED` 的 `CHECK`；表达式为 FALSE 时拒绝行。因为 NULL 得到 UNKNOWN
  也会通过，每个 nullable 状态组合都必须显式检查 NULL 形状。
- InnoDB 支持索引确定性生成列，因此可用 `CASE ... ELSE NULL` 表达 ACTIVE/未解决行的条件唯一性。
- 复合外键的父键全部显式声明 `PRIMARY KEY` 或 `UNIQUE`，不依赖 MySQL 已弃用的“引用非唯一索引”扩展。
- MySQL 禁止对参与 `CHECK` 的列再声明显式 `ON UPDATE/ON DELETE` 动作；本设计省略动作子句，使用
  InnoDB 默认的立即 `NO ACTION/RESTRICT`，并在 manifest 中验证没有 CASCADE/SET NULL。
- InnoDB 原子 DDL 只保证**单条** DDL 原子，不使多条 DDL 成为事务，所以第 11 节仍要求 journal、
  manifest 和逐步补偿。

实现依据为 MySQL 8.4 官方文档：[CHECK Constraints](https://dev.mysql.com/doc/refman/8.4/en/create-table-check-constraints.html)、
[Generated Columns](https://dev.mysql.com/doc/refman/8.4/en/create-table-generated-columns.html)、
[FOREIGN KEY Constraints](https://dev.mysql.com/doc/refman/8.4/en/create-table-foreign-keys.html) 和
[Atomic DDL](https://dev.mysql.com/doc/refman/8.4/en/atomic-ddl.html)。

## 3. 全部数据库表目录

| 序号 | 表名 | 领域 | 权威级别 | 备份策略 | 主要关系/职责 |
| :---: | :--- | :--- | :--- | :--- | :--- |
| 1 | `schema_metadata` | Schema | 权威单例 | Header only | 当前 Schema 状态、版本和 manifest。 |
| 2 | `schema_history` | Schema | 只追加权威历史 | Header only | 已成功 Migration 的不可变历史。 |
| 3 | `schema_migration_attempts` | Schema | 只追加执行历史 | 排除 | 初始化、升级和回滚尝试。 |
| 4 | `system_state` | 运行时 | 权威单例 | 导出 | 首次引导状态和全局串行化行。 |
| 5 | `admin_principals` | Admin 身份 | 权威 | 导出 | Admin 凭据和安全版本。 |
| 6 | `admin_roles` | Admin 授权 | 权威/固定目录 | 内置仅 Header，自定义导出 | Admin 角色。 |
| 7 | `admin_permissions` | Admin 授权 | Migration 固定目录 | Header only | 稳定权限 code。 |
| 8 | `admin_role_permissions` | Admin 授权 | 权威/固定目录 | 内置仅 Header，自定义导出 | 角色与权限多对多关系。 |
| 9 | `admin_role_bindings` | Admin 授权 | 权威 | 导出 | Admin 与角色多对多关系。 |
| 10 | `admin_sessions` | Admin 会话 | 敏感运行状态 | 排除 | 可撤销的持久 Session。 |
| 11 | `admin_session_tokens` | Admin 会话 | 敏感运行状态 | 排除 | access/refresh token 哈希和轮换历史。 |
| 12 | `file_users` | 文件用户 | 权威 | 导出 | 文件用户、权限、逻辑配额和预占。 |
| 13 | `entries` | 文件树 | 权威 | 导出 | 私有树节点、名称和 Content 引用。 |
| 14 | `content_objects` | 内容 | 权威 | 导出 | 全局内容身份、状态和当前 Placement 指针。 |
| 15 | `upload_sessions` | 上传 | 持久协调状态 | 导出 | 上传、Spool、配额预占和提交责任。 |
| 16 | `storage_targets` | 存储 | 权威 | 导出 | Target 稳定身份和生命周期。 |
| 17 | `storage_target_observations` | 存储观察 | 非权威缓存/历史 | 排除 | 设备路径、挂载、健康和容量观察。 |
| 18 | `content_placements` | 放置 | 权威 | 导出 | Content 的 generation、Target 和写入状态。 |
| 19 | `hm_smr_extents` | HM-SMR | 权威分配账本 | 导出 | Placement 的有序 Zone 物理范围。 |
| 20 | `zone_observations` | HM-SMR 观察 | 非权威缓存 | 排除 | 每个 Zone 的最近设备观察。 |
| 21 | `zone_quarantine_incidents` | HM-SMR 安全 | 权威隔离账本 | 导出 | Zone 隔离、Reset 和事故历史。 |
| 22 | `runtime_leases` | 运行时所有权 | 权威运行状态 | 排除 | Lease owner、expiry 和 Fence。 |
| 23 | `jobs` | 后台作业 | 权威协调状态 | 导出 | Job 状态、当前 owner 和进度。 |
| 24 | `job_attempts` | 后台作业 | 只追加执行历史 | 导出 | 每次 Job 执行尝试。 |
| 25 | `recursive_delete_jobs` | 文件树作业 | 权威扩展 | 导出 | 递归删除根、游标和结算进度。 |
| 26 | `audit_events` | 审计 | 只追加权威历史 | 导出 | Admin、文件用户和系统审计。 |
| 27 | `authentication_throttles` | 认证安全 | 可清理运行状态 | 排除 | 账号/来源失败窗口和锁定。 |

| 关系规则 | 约束 |
| :--- | :--- |
| 删除方向 | 上表关系不表示删除方向；业务外键全部使用默认 `NO ACTION`，不级联删除历史。 |
| Content/Placement 循环 | `content_objects.active_placement_id` 在基础表创建后通过单独 Migration 引用 `content_placements(content_id,id)`。 |
| READY 门禁 | 27 张表、全部键/约束/索引和循环外键安装并验证完成前，Schema 不得进入 `READY`。 |

## 4. Schema 与初始化元数据

### 4.1 `schema_metadata`

单例行是 ZoneVault Schema 标记和 readiness 的首要权威。

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `singleton_id` | `TINYINT UNSIGNED` | `NOT NULL` | PK；`CHECK (=1)` | 单例键。 |
| `product_marker` | `VARBINARY(32)` | `NOT NULL` | `CHECK (= BINARY 'zonevault')` | ZoneVault 数据库标记。 |
| `database_uuid` | `BINARY(16)` | `NOT NULL` | UNIQUE | 数据库实例身份；备份恢复后保留。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (INITIALIZING,READY,MIGRATING,FAILED)` | Schema 生命周期。 |
| `current_version` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 最近完整验证版本。 |
| `manifest_sha256` | `BINARY(32)` | `NOT NULL` | — | 当前对象清单摘要。 |
| `last_attempt_id` | `BINARY(16)` | `NULL` | FK → `schema_migration_attempts.id`，后加 | 最近 Migration 尝试。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 初始化时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 最近状态变更时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | 单调 CAS 版本。 |

`state != READY`、版本不等于当前二进制要求、manifest 不匹配或单例缺失时，readiness 必须失败。

### 4.2 `schema_history`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `version` | `BIGINT UNSIGNED` | `NOT NULL` | PK；`CHECK (>0)` | 成功 Schema 版本。 |
| `migration_id` | `BINARY(16)` | `NOT NULL` | UNIQUE | Migration 发布身份。 |
| `name` | `VARCHAR(191)` | `NOT NULL` | — | 稳定迁移名称。 |
| `plan_sha256` | `BINARY(32)` | `NOT NULL` | — | SQL/迁移计划摘要。 |
| `from_manifest_sha256` | `BINARY(32)` | `NOT NULL` | — | 迁移前对象清单。 |
| `to_manifest_sha256` | `BINARY(32)` | `NOT NULL` | — | 迁移后对象清单。 |
| `release_version` | `VARCHAR(64)` ASCII | `NOT NULL` | — | 发布二进制版本。 |
| `executor_instance_id` | `BINARY(16)` | `NOT NULL` | — | 执行实例；不设运行时 FK。 |
| `started_at` | `DATETIME(6)` | `NOT NULL` | — | 开始时间。 |
| `completed_at` | `DATETIME(6)` | `NOT NULL` | `CHECK (>= started_at)` | 完成时间。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 写模型 | 只记录成功版本且只追加；普通 Repository 无更新/删除方法。 |
| 连续性 | Migration 提交事务验证上一版本与 `from_manifest_sha256`。 |

### 4.3 `schema_migration_attempts`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 尝试 ID。 |
| `from_version` | `BIGINT UNSIGNED` | `NOT NULL` | — | 尝试前版本，空库为 0。 |
| `target_version` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 目标版本。 |
| `direction` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (INITIALIZE,UP,ROLLBACK)` | 执行方向。 |
| `precheck_result` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (PENDING,PASSED,FAILED)` | 前置检查结果。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (RUNNING,SUCCEEDED,FAILED,ROLLED_BACK)` | 尝试状态。 |
| `executor_instance_id` | `BINARY(16)` | `NOT NULL` | — | 执行实例。 |
| `fence` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | Schema maintenance Fence。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `started_at` | `DATETIME(6)` | `NOT NULL` | INDEX | 开始时间。 |
| `completed_at` | `DATETIME(6)` | `NULL` | `CHECK (NULL OR >= started_at)` | 终止时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 最近 journal 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 禁止字段 | 原因 |
| :--- | :--- |
| SQL 正文、DSN、数据库密码、堆栈 | 防止 Migration 日志泄密。 |

### 4.4 `system_state`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `singleton_id` | `TINYINT UNSIGNED` | `NOT NULL` | PK；`CHECK (=1)` | 单例键。 |
| `bootstrap_required` | `BOOLEAN` | `NOT NULL DEFAULT TRUE` | `CHECK IN (0,1)` | 首次改密是否尚未完成。 |
| `bootstrap_completed_at` | `DATETIME(6)` | `NULL` | 与 bootstrap 状态成对检查 | 首次改密完成时间。 |
| `security_version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | 全局安全状态版本。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 单例创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 最近状态变更时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本和 P0 单 ACTIVE Target 串行化点。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 完整性 | Schema 检查要求恰有 `singleton_id=1` 一行。 |
| 权威边界 | 保存引导状态，不保存配置或秘密；备份恢复保留该行。 |

## 5. 身份、授权与会话

### 5.1 Admin 身份域

#### 5.1.1 `admin_principals`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Admin 稳定 ID。 |
| `username` | `VARCHAR(64)` | `NOT NULL` | — | 原始用户名。 |
| `normalized_username` | `VARCHAR(64)` ASCII | `NOT NULL` | UNIQUE | 规范用户名。 |
| `password_hash` | `VARBINARY(255)` | `NOT NULL` | — | PHC 编码密码哈希。 |
| `status` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ACTIVE,DISABLED)` | Admin 状态。 |
| `auth_version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | 会话失效版本。 |
| `must_change_password` | `BOOLEAN` | `NOT NULL DEFAULT FALSE` | `CHECK IN (0,1)` | 是否只允许进入改密引导。 |
| `password_changed_at` | `DATETIME(6)` | `NULL` | — | 最近改密时间。 |
| `failed_login_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 账号级失败计数。 |
| `locked_until` | `DATETIME(6)` | `NULL` | INDEX | 账号锁定截止。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 固定 Admin | `admin` 使用普通稳定 ID，不用用户名作外键。 |
| 最后 Super Admin | 锁定 Admin、角色绑定和角色行的事务保证，不能由单行 `CHECK` 表达。 |

#### 5.1.2 `admin_roles`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 角色 ID。 |
| `code` | `VARCHAR(64)` ASCII | `NOT NULL` | UNIQUE | 稳定角色 code。 |
| `display_name` | `VARCHAR(128)` | `NOT NULL` | — | 展示名称。 |
| `is_builtin` | `BOOLEAN` | `NOT NULL DEFAULT FALSE` | `CHECK IN (0,1)` | 是否为 Migration 内置角色。 |
| `status` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ACTIVE,DISABLED)` | 角色状态。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

#### 5.1.3 `admin_permissions`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 权限 ID。 |
| `code` | `VARCHAR(96)` ASCII | `NOT NULL` | UNIQUE | 稳定权限 code。 |
| `category` | `VARCHAR(32)` ASCII | `NOT NULL` | `CHECK IN (system,device,content,zone,user,job,index,audit,identity,database)` | 已批准权限类别。 |
| `description` | `VARCHAR(512)` | `NOT NULL` | — | 权限说明。 |
| `introduced_schema_version` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 引入版本。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 目录写入时间。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 维护方 | 仅 Migration 增加目录项；运行时不得删除或改变已有 code 的含义。 |
| 能力边界 | action code 只能细分已批准类别，不能借 Schema 增加 PRD 外能力。 |

#### 5.1.4 `admin_role_permissions`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `role_id` | `BINARY(16)` | `NOT NULL` | PK(1)；FK → `admin_roles.id` | 角色。 |
| `permission_id` | `BINARY(16)` | `NOT NULL` | PK(2)；FK → `admin_permissions.id` | 权限。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 绑定时间。 |

#### 5.1.5 `admin_role_bindings`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `admin_id` | `BINARY(16)` | `NOT NULL` | PK(1)；FK → `admin_principals.id` | Admin。 |
| `role_id` | `BINARY(16)` | `NOT NULL` | PK(2)；FK → `admin_roles.id` | 角色。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 绑定时间。 |
| `created_by_admin_id` | `BINARY(16)` | `NULL` | FK → `admin_principals.id` | 创建者；初始化时为空。 |

| 初始数据 | 定义 |
| :--- | :--- |
| `SUPER_ADMIN` | M2 唯一必须种子的角色，绑定全部初始权限；增加其他内置角色需后续权限/API 评审。 |

#### 5.1.6 `admin_sessions`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Session ID。 |
| `admin_id` | `BINARY(16)` | `NOT NULL` | FK → `admin_principals.id`；INDEX | 所属 Admin。 |
| `auth_version` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 创建时安全版本快照。 |
| `absolute_expires_at` | `DATETIME(6)` | `NOT NULL` | INDEX | 绝对到期。 |
| `last_activity_at` | `DATETIME(6)` | `NOT NULL` | — | 最近活动时间。 |
| `revoked_at` | `DATETIME(6)` | `NULL` | — | 撤销时间。 |
| `revoke_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏撤销原因。 |
| `source_hash` | `BINARY(32)` | `NULL` | — | 来源摘要。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

#### 5.1.7 `admin_session_tokens`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Token 记录 ID。 |
| `session_id` | `BINARY(16)` | `NOT NULL` | FK → `admin_sessions.id`；INDEX | 所属 Session。 |
| `kind` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ACCESS,REFRESH)` | Token 类型。 |
| `generation` | `BIGINT UNSIGNED` | `NOT NULL` | UNIQUE(`session_id`,`kind`,`generation`) | 轮换代次。 |
| `token_hash` | `BINARY(32)` | `NOT NULL` | UNIQUE | Token 摘要。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ACTIVE,USED,REVOKED,EXPIRED)` | Token 状态。 |
| `active_kind` | `VARCHAR(16)` ASCII GENERATED | `NULL` | UNIQUE(`session_id`,`active_kind`) | ACTIVE 时等于 kind，否则 NULL。 |
| `expires_at` | `DATETIME(6)` | `NOT NULL` | INDEX | Token 到期。 |
| `used_at` | `DATETIME(6)` | `NULL` | — | refresh 使用时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 状态更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | Token 状态 CAS 版本。 |

| 会话事务 | 定义 |
| :--- | :--- |
| Refresh 轮换 | 同一事务把旧 refresh 标为 USED、插入下一代 access/refresh；同种 kind 最多一个 ACTIVE。 |
| 全局失效 | 撤销、改密和安全属性变化按 Session 与 `auth_version` 立即拒绝。 |
| 明文边界 | Token 明文不进入数据库、日志、审计或备份。 |

### 5.2 文件用户身份域与配额

#### 5.2.1 `file_users`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 文件用户 ID。 |
| `username` | `VARCHAR(64)` | `NOT NULL` | — | 原始用户名。 |
| `normalized_username` | `VARCHAR(64)` ASCII | `NOT NULL` | UNIQUE | 规范用户名；与 Admin 域独立。 |
| `password_hash` | `VARBINARY(255)` | `NOT NULL` | — | PHC 编码密码哈希。 |
| `status` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ACTIVE,DISABLED)` | 用户状态。 |
| `can_read` | `BOOLEAN` | `NOT NULL DEFAULT TRUE` | `CHECK IN (0,1)` | 读取权限。 |
| `can_write` | `BOOLEAN` | `NOT NULL DEFAULT FALSE` | `CHECK IN (0,1)` | 写入权限。 |
| `can_delete` | `BOOLEAN` | `NOT NULL DEFAULT FALSE` | `CHECK IN (0,1)` | 删除权限。 |
| `auth_version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | Basic 认证安全版本。 |
| `quota_bytes` | `BIGINT UNSIGNED` | `NOT NULL` | — | 逻辑字节配额。 |
| `logical_used_bytes` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | `CHECK (<= quota_bytes)` | ACTIVE 文件逻辑用量。 |
| `reserved_bytes` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | 条件更新保证不超配额 | 上传字节预占。 |
| `active_file_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | ACTIVE 文件计数。 |
| `reserved_entry_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | Entry 预占计数。 |
| `failed_login_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 账号级认证失败计数。 |
| `locked_until` | `DATETIME(6)` | `NULL` | INDEX | 锁定截止。 |
| `password_changed_at` | `DATETIME(6)` | `NULL` | — | 最近改密时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 配额预占 | 条件更新验证 `requested_bytes <= quota_bytes - logical_used_bytes - reserved_bytes`，避免超卖和无符号溢出。 |
| 根创建 | 同一事务先插入 User，再插入其持久根 Entry；事务外不能观察到缺根 User。 |
| Entry 计数 | 仅用于并发守恒和配置上限，不新增独立用户可见 Entry 配额。 |
| 删除边界 | User 停用或未来软删除不级联 Entry、Content 或审计。 |

## 6. 文件树、内容、上传与配额

### 6.1 `entries`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK；UNIQUE(`id`,`user_id`) | 稳定 Entry ID。 |
| `user_id` | `BINARY(16)` | `NOT NULL` | FK → `file_users.id`；INDEX | 文件树所有者。 |
| `parent_id` | `BINARY(16)` | `NULL` | 复合 FK (`parent_id`,`user_id`) → `entries(id,user_id)` | NULL 只允许持久根。 |
| `name` | `VARCHAR(255)` | `NOT NULL` | — | 原始段名；根为空。 |
| `normalized_name` | `VARBINARY(1020)` | `NOT NULL` | — | 规范化 UTF-8 字节；根为空。 |
| `kind` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (DIRECTORY,FILE)` | Entry 类型。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ACTIVE,DELETED)` | Entry 状态。 |
| `content_id` | `BINARY(16)` | `NULL` | FK → `content_objects.id`；INDEX | 文件的不可变 Content；删除后保留。 |
| `etag_version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | 强 ETag 数据库版本输入。 |
| `deleted_at` | `DATETIME(6)` | `NULL` | 与 state 成对检查 | 逻辑删除时间。 |
| `active_normalized_name` | `VARBINARY(1020)` GENERATED | `NULL` | UNIQUE(`user_id`,`parent_id`,`active_normalized_name`) | ACTIVE 非根时等于规范名，否则 NULL。 |
| `root_user_id` | `BINARY(16)` GENERATED | `NULL` | UNIQUE | 根时等于 user ID，否则 NULL。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

DDL 约束：

- `UNIQUE(id, user_id)` 支持同 User 复合父外键；
- 自引用 `FOREIGN KEY(parent_id, user_id) REFERENCES entries(id, user_id)` 阻止跨 User 父子关系；
- 文件的 `content_id` 必须非空，目录必须为空；
- 根必须是 ACTIVE 目录、空名称、空规范名；非根名称和规范名不得为空；
- DELETED 与 `deleted_at` 同时为空或同时非空；
- 生成列 `active_normalized_name = CASE WHEN state='ACTIVE' AND parent_id IS NOT NULL THEN normalized_name END`，
  唯一索引 `(user_id, parent_id, active_normalized_name)` 保证 ACTIVE 兄弟规范名唯一；
- 生成列 `root_user_id = CASE WHEN parent_id IS NULL THEN user_id END` 使用唯一索引保证每 User 最多一个根；
- 索引 `(user_id, parent_id, state, normalized_name, id)` 支持目录 keyset 分页，
  `(user_id, state, content_id, id)` 支持引用和用量检查。

每个 User **至少**一个根、父在操作时为 ACTIVE 目录、根保护和无目录环由创建/移动事务与启动检查保证。
MySQL 外键不能表达“父当前是 ACTIVE 目录”，而把外键指向 ACTIVE 生成列会阻止递归删除根先隐藏、
后分批删除后代的已批准流程，因此不采用该错误约束。

路径解析从 User 根逐段查询。ID 查询、搜索和统计必须向上证明不存在 DELETED 祖先；不保存闭包表，
避免目录移动时改写整棵子树。Repository 对深度和候选批次设界，并用 `(user_id,id,parent_id,state)`
覆盖索引支持祖先遍历。

### 6.2 `content_objects`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Content ID。 |
| `sha256` | `BINARY(32)` | `NOT NULL` | UNIQUE(`sha256`,`size_bytes`) | 逻辑字节 SHA-256。 |
| `size_bytes` | `BIGINT UNSIGNED` | `NOT NULL` | UNIQUE(`sha256`,`size_bytes`) | 逻辑长度，允许空文件。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (WRITING,AVAILABLE,FAILED,DELETED,RECLAIMED)` | Content 状态。 |
| `active_placement_id` | `BINARY(16)` | `NULL` | 复合 FK (`id`,`active_placement_id`) → `content_placements(content_id,id)`，后加 | 当前权威 Placement。 |
| `writer_owner_id` | `BINARY(16)` | `NULL` | 组合检查 | 当前 writer owner。 |
| `writer_fence` | `BIGINT UNSIGNED` | `NULL` | 组合检查；`CHECK (>0 OR NULL)` | writer Fence。 |
| `writer_lease_expires_at` | `DATETIME(6)` | `NULL` | INDEX(`state`,`writer_lease_expires_at`,`id`) | writer 到期时间。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `strong_verified_at` | `DATETIME(6)` | `NULL` | — | 最近强校验时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | INDEX(`state`,`updated_at`,`id`) | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

约束与索引：

- `UNIQUE(sha256, size_bytes)` 保证全实例唯一内容身份；身份列不允许 Repository 更新；
- 后加的复合外键保证指针只能引用同 Content 的 Placement；
- AVAILABLE 当且仅当 active pointer 非空；WRITING/FAILED/DELETED/RECLAIMED 的 pointer 必须为空，
  且不得向普通读取提供内容；
- writer owner、Fence 和 expiry 必须整组存在或整组为空；
- `(state, writer_lease_expires_at, id)` 支持恢复扫描；
- `(state, updated_at, id)` 支持 Reconcile/GC keyset 扫描。

指针指向 `replica_no=0` 且 LIVE 的约束由锁定 Content 与 Placement 的同一事务保证，并由启动 Reconcile
复核；普通读取绝不能回退为选择最大 generation。

### 6.3 `upload_sessions`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | UploadSession ID。 |
| `user_id` | `BINARY(16)` | `NOT NULL` | FK → `file_users.id`；UNIQUE(`user_id`,`idempotency_key_hash`) | 上传用户。 |
| `idempotency_key_hash` | `BINARY(32)` | `NOT NULL` | UNIQUE(`user_id`,`idempotency_key_hash`) | 幂等键摘要。 |
| `request_id` | `VARBINARY(128)` | `NOT NULL` | INDEX | 请求 ID。 |
| `state` | `VARCHAR(24)` ASCII | `NOT NULL` | `CHECK IN (ACCEPTING,SPOOLED,RESOLVING,WAITING_CONTENT,WRITING,COMMITTING,SUCCEEDED,FAILED)` | Session 状态。 |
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
| `reserved_bytes` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 本 Session 字节预占。 |
| `reserved_entry_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | `CHECK (<=1)` | 本 Session Entry 预占。 |
| `reservation_state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (HELD,SETTLED,RELEASED)` | 配额预占状态。 |
| `owner_id` | `BINARY(16)` | `NULL` | 组合检查 | Session 恢复 owner。 |
| `owner_fence` | `BIGINT UNSIGNED` | `NULL` | 组合检查；`CHECK (>0 OR NULL)` | owner Fence。 |
| `owner_expires_at` | `DATETIME(6)` | `NULL` | INDEX(`state`,`owner_expires_at`,`expires_at`,`id`) | owner 到期。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `expires_at` | `DATETIME(6)` | `NOT NULL` | INDEX | Session 过期。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

约束与索引：

- `(user_id, idempotency_key_hash)` 唯一；幂等键原文不落库；
- 目标父引用使用 `(parent_entry_id,user_id)` 复合外键；事务仍须验证父为 ACTIVE 目录；
- 实际 SHA/长度仅在 SPOOLED 及后续状态允许存在；SUCCEEDED 必须有 Content 且预占已结算；
- FAILED 不表示清理已经完成，另用 `spool_cleanup_state` 和 `reservation_state` 记录责任；
- `(state, owner_expires_at, expires_at, id)` 支持恢复和清理；
- opaque spool ID 只能解析到配置的 Spool 根内，数据库不保存绝对宿主机路径。

Session 创建和 User 配额预占同事务；Entry 提交、用量差额、预占结算、Session SUCCEEDED 和旧 Content
引用释放同事务。Content 身份冲突时锁唯一 Content，等待者不得创建第二个 Placement writer。

## 7. 存储目标、Placement 与 HM-SMR 私有表

### 7.1 `storage_targets`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 稳定 target UUID。 |
| `backend_kind` | `VARCHAR(32)` ASCII | `NOT NULL` | `CHECK (= HM_SMR_ZONEFS)` | 后端类型。 |
| `identity_kind` | `VARCHAR(32)` ASCII | `NOT NULL` | UNIQUE(`identity_kind`,`normalized_identity`) | WWN 或批准的稳定组合类型。 |
| `normalized_identity` | `VARBINARY(512)` | `NOT NULL` | UNIQUE(`identity_kind`,`normalized_identity`) | 永久设备身份。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL DEFAULT DISABLED` | `CHECK IN (DISABLED,ACTIVE,DRAINING,REMOVED)` | Target 状态。 |
| `registered_geometry_sha256` | `BINARY(32)` | `NOT NULL` | — | 注册时几何摘要。 |
| `geometry_generation` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | 当前几何代次。 |
| `removed_at` | `DATETIME(6)` | `NULL` | 与 REMOVED 成对检查 | 逻辑移除时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 注册时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

- 永久身份 `(identity_kind, normalized_identity)` 唯一且 REMOVED 后仍占用；
- P0 只允许一个 ACTIVE Target，由激活事务锁定单例 `system_state` 后检查；
- REMOVED 终态、稳定身份不可改和安全移除前置条件由 Repository CAS 保证；
- 本表不保存 `/dev/sdX`、挂载点或把缓存容量当作可分配容量。

### 7.2 `storage_target_observations`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Observation ID。 |
| `target_id` | `BINARY(16)` | `NOT NULL` | FK → `storage_targets.id`；INDEX(`target_id`,`observed_at` DESC,`id` DESC) | Target。 |
| `geometry_generation` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 观察几何代次。 |
| `observed_identity_kind` | `VARCHAR(32)` ASCII | `NOT NULL` | — | 实时身份类型。 |
| `observed_identity` | `VARBINARY(512)` | `NOT NULL` | — | 实时永久身份。 |
| `device_node` | `VARBINARY(4096)` | `NOT NULL` | — | 当前设备节点。 |
| `mount_path` | `VARBINARY(4096)` | `NOT NULL` | — | 当前 zonefs 挂载点。 |
| `is_host_managed` | `BOOLEAN` | `NOT NULL` | `CHECK IN (0,1)` | HM 类型验证。 |
| `is_zonefs` | `BOOLEAN` | `NOT NULL` | `CHECK IN (0,1)` | zonefs 验证。 |
| `mount_source_matches` | `BOOLEAN` | `NOT NULL` | `CHECK IN (0,1)` | 挂载来源验证。 |
| `service_write_check` | `BOOLEAN` | `NOT NULL` | `CHECK IN (0,1)` | 服务身份业务 Zone 可写检查。 |
| `capacity_bytes` | `BIGINT UNSIGNED` | `NOT NULL` | — | 观察总容量。 |
| `writable_bytes` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (<= capacity_bytes)` | 保守可写容量摘要。 |
| `smart_summary` | `JSON` | `NULL` | 应用大小/schema 限制 | 脱敏 SMART 摘要。 |
| `result` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (PASSED,DEGRADED,FAILED)` | 核验结果。 |
| `error_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏错误类别。 |
| `observed_at` | `DATETIME(6)` | `NOT NULL` | INDEX | 观察时间。 |
| `expires_at` | `DATETIME(6)` | `NOT NULL` | INDEX | 缓存过期时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 持久化时间。 |

路径字段仅供管理诊断，输出和日志必须按权限脱敏；任一旧 observation 不能授权分配、写入或 Reset。

### 7.3 `content_placements`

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
| `write_started_at` | `DATETIME(6)` | `NULL` | — | 写入开始时间。 |
| `write_completed_at` | `DATETIME(6)` | `NULL` | — | 写入完成时间。 |
| `strong_verified_at` | `DATETIME(6)` | `NULL` | LIVE 形状检查 | 强回读校验时间。 |
| `verified_sha256` | `BINARY(32)` | `NULL` | LIVE 形状检查 | 强校验摘要。 |
| `media_touch_state` | `VARCHAR(16)` ASCII | `NOT NULL DEFAULT UNKNOWN` | `CHECK IN (NO,YES,UNKNOWN)` | 是否可能触及介质。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

约束与索引：

- `CHECK(replica_no=0)`，`UNIQUE(content_id, replica_no, generation)`；
- `UNIQUE(content_id, id)` 和 `UNIQUE(id, target_id)` 为复合一致性外键提供父键；
- LIVE 必须有强校验时间且校验摘要等于 Content SHA-256，由发布事务比较；
- owner/Fence/expiry 整组一致，物理字节非负；
- `(state, writer_lease_expires_at, id)`、`(target_id,state,id)` 支持恢复、Target 移除和 GC；
- 已提交计划的 Target、generation 和物理字节不可就地修改，Repository 只允许状态/所有权字段 CAS。

基础表建立后增加：

```text
content_objects(id, active_placement_id)
  -> content_placements(content_id, id)
```

该复合外键保证 active pointer 属于同一 Content；LIVE 和 replica 守卫仍由原子发布事务保证。

### 7.4 `hm_smr_extents`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Extent ID。 |
| `placement_id` | `BINARY(16)` | `NOT NULL` | 复合 FK (`placement_id`,`target_id`) → `content_placements(id,target_id)`；UNIQUE(`placement_id`,`ordinal`) | Placement。 |
| `target_id` | `BINARY(16)` | `NOT NULL` | FK → `storage_targets.id`；INDEX(`target_id`,`geometry_generation`,`zone_no`,`physical_offset`) | Target。 |
| `ordinal` | `BIGINT UNSIGNED` | `NOT NULL` | 联合 UNIQUE | 从 0 开始的顺序号。 |
| `geometry_generation` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 计划几何代次。 |
| `zone_no` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 非零 Zone 编号。 |
| `zone_type` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK (=SEQUENTIAL)` | Zone 类型。 |
| `physical_offset` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (MOD(...,4096)=0)` | 物理 offset。 |
| `physical_length` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0 AND MOD(...,4096)=0)` | 对齐物理长度。 |
| `logical_length` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0 AND <= physical_length)` | 有效逻辑长度。 |
| `planned_write_pointer` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (MOD(...,4096)=0)` | 计划时写指针。 |
| `media_touch_state` | `VARCHAR(16)` ASCII | `NOT NULL DEFAULT UNKNOWN` | `CHECK IN (NO,YES,UNKNOWN)` | 触及介质证据。 |
| `last_verified_at` | `DATETIME(6)` | `NULL` | — | 最近物理范围核验时间。 |
| `last_verify_result` | `VARCHAR(16)` ASCII | `NULL` | `CHECK IN (PASSED,FAILED) OR NULL` | 最近核验结果。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 计划创建时间；记录不可就地改范围。 |

DDL 约束：

- `UNIQUE(placement_id, ordinal)`；ordinal 从 0 开始且连续性由计划提交事务验证；
- `(placement_id,target_id)` 复合外键引用 Placement，防止 Extent 指向不同 Target；
- Zone 必须非零且类型为 `SEQUENTIAL`；物理/逻辑长度大于 0，逻辑长度不大于物理长度；
- offset 和物理长度 `MOD 4096 = 0`；
- `(target_id, geometry_generation, zone_no, physical_offset)` 支持重叠和 GC 检查；
- 范围、顺序、Target 和 generation 在插入后不可更新。

同 Placement 的逻辑长度之和恰好等于 Content 长度、ordinal 连续、物理范围不溢出/不重叠，以及计划与
实时写指针一致，均由写入前的 Repository 事务和设备锁内复核完成。

### 7.5 `zone_observations`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `target_id` | `BINARY(16)` | `NOT NULL` | PK(1)；FK → `storage_targets.id` | Target。 |
| `geometry_generation` | `BIGINT UNSIGNED` | `NOT NULL` | PK(2)；`CHECK (>0)` | 几何代次。 |
| `zone_no` | `BIGINT UNSIGNED` | `NOT NULL` | PK(3) | Zone 编号。 |
| `zone_type` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (CONVENTIONAL,SEQUENTIAL)` | Zone 类型。 |
| `condition` | `VARCHAR(24)` ASCII | `NOT NULL` | — | 设备报告 condition。 |
| `start_offset` | `BIGINT UNSIGNED` | `NOT NULL` | — | Zone 开始 offset。 |
| `capacity_bytes` | `BIGINT UNSIGNED` | `NOT NULL` | — | Zone 容量。 |
| `write_pointer` | `BIGINT UNSIGNED` | `NOT NULL` | — | 观察写指针。 |
| `scan_id` | `BINARY(16)` | `NOT NULL` | INDEX(`target_id`,`scan_id`,`zone_no`) | 扫描批次。 |
| `error_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏异常类别。 |
| `observed_at` | `DATETIME(6)` | `NOT NULL` | INDEX(`target_id`,`observed_at`) | 观察时间；旧时间不得覆盖新行。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 缓存更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

索引支持 Target/扫描分页和陈旧时间查询。此表不被 Extent 外键引用；删除或陈旧缓存不改变任何分配账本。

### 7.6 `zone_quarantine_incidents`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 事故轮次 ID。 |
| `target_id` | `BINARY(16)` | `NOT NULL` | FK → `storage_targets.id` | Target。 |
| `geometry_generation` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 几何代次。 |
| `zone_no` | `BIGINT UNSIGNED` | `NOT NULL` | — | Zone 编号。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (QUARANTINED,RESETTING,RESOLVED)` | 事故状态。 |
| `open_incident` | `TINYINT UNSIGNED` GENERATED | `NULL` | UNIQUE(`target_id`,`geometry_generation`,`zone_no`,`open_incident`) | 未解决时为 1，否则 NULL。 |
| `reason_category` | `VARCHAR(64)` ASCII | `NOT NULL` | — | 脱敏隔离原因。 |
| `source_placement_id` | `BINARY(16)` | `NULL` | FK → `content_placements.id` | 来源 Placement。 |
| `source_job_id` | `BINARY(16)` | `NULL` | FK → `jobs.id` | 来源 Job。 |
| `reset_owner_id` | `BINARY(16)` | `NULL` | RESETTING 形状检查 | Reset owner。 |
| `reset_fence` | `BIGINT UNSIGNED` | `NULL` | RESETTING 形状检查；`CHECK (>0 OR NULL)` | Reset Fence。 |
| `first_observed_at` | `DATETIME(6)` | `NOT NULL` | — | 首次观察。 |
| `last_observed_at` | `DATETIME(6)` | `NOT NULL` | `CHECK (>= first_observed_at)` | 最近观察。 |
| `resolved_at` | `DATETIME(6)` | `NULL` | RESOLVED 形状检查 | 解决时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 事故创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

生成列 `open_incident = CASE WHEN state IN ('QUARANTINED','RESETTING') THEN 1 END`，唯一索引
`(target_id, geometry_generation, zone_no, open_incident)` 保证同一 Zone 最多一个未解决轮次；NULL 允许
保留多次已解决历史。RESETTING 必须有 owner/Fence，RESOLVED 必须有解决时间。任何状态都不级联删除。

## 8. Job、Lease 与恢复所有权

### 8.1 `runtime_leases`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `lease_key` | `VARCHAR(191)` ASCII | `NOT NULL` | PK | 稳定职责键。 |
| `owner_id` | `BINARY(16)` | `NULL` | 组合检查 | 当前 owner instance。 |
| `fence` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 单调 Fence；0 表示尚未取得。 |
| `expires_at` | `DATETIME(6)` | `NULL` | INDEX | Lease 到期。 |
| `acquired_at` | `DATETIME(6)` | `NULL` | — | 最近取得时间。 |
| `renewed_at` | `DATETIME(6)` | `NULL` | — | 最近续租时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 初始 `lease_key` | 作用 |
| :--- | :--- |
| `instance` | 数据库实例服务所有权。 |
| `write-scheduler` | 写入调度职责。 |
| `gc` | GC 职责。 |
| `device-maintenance` | 设备维护职责。 |
| `schema-maintenance` | Schema 维护职责。 |
| `job-scheduler` | Job 调度职责。 |

取得过期 Lease 的单条条件更新必须同时写入新 owner、`fence=fence+1` 和新 expiry；续租与释放包含旧
owner/Fence 条件。Fence 达到上限时失败关闭，不回绕。业务事务使用数据库时间比较，不使用进程本地
时钟裁决所有权。

### 8.2 `jobs`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Job ID。 |
| `type` | `VARCHAR(32)` ASCII | `NOT NULL` | INDEX(`type`,`state`,`created_at`,`id`) | Job 类型。 |
| `state` | `VARCHAR(16)` ASCII | `NOT NULL DEFAULT PENDING` | `CHECK IN (PENDING,RUNNING,SUCCEEDED,FAILED,CANCELLED)` | Job 状态。 |
| `priority` | `INT UNSIGNED` | `NOT NULL DEFAULT 100` | INDEX(`state`,`lease_expires_at`,`priority`,`created_at`,`id`) | 领取优先级。 |
| `target_type` | `VARCHAR(32)` ASCII | `NOT NULL` | INDEX | 稳定目标类型。 |
| `target_id` | `BINARY(16)` | `NOT NULL` | INDEX | 稳定目标 ID；类型化 Repository 校验。 |
| `requested_by_type` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ADMIN,SYSTEM)` | 请求主体类型。 |
| `requested_by_id` | `BINARY(16)` | `NULL` | — | Admin ID；系统任务为空。 |
| `request_id` | `VARBINARY(128)` | `NOT NULL` | INDEX | 请求 ID。 |
| `idempotency_key_hash` | `BINARY(32)` | `NOT NULL` | UNIQUE(`type`,`target_type`,`target_id`,`idempotency_key_hash`) | 作业幂等键摘要。 |
| `attempt_no` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 当前/最近 attempt 编号。 |
| `owner_id` | `BINARY(16)` | `NULL` | RUNNING 形状检查 | 当前 owner。 |
| `fence` | `BIGINT UNSIGNED` | `NULL` | RUNNING 形状检查；`CHECK (>0 OR NULL)` | 当前 Fence。 |
| `lease_expires_at` | `DATETIME(6)` | `NULL` | RUNNING 形状检查；INDEX | 当前执行租约。 |
| `progress_current` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 当前进度。 |
| `progress_total` | `BIGINT UNSIGNED` | `NULL` | `CHECK (NULL OR >= progress_current)` | 可空总量。 |
| `progress_unit` | `VARCHAR(32)` ASCII | `NULL` | — | 进度单位。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `cancel_requested_at` | `DATETIME(6)` | `NULL` | — | 取消请求时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `completed_at` | `DATETIME(6)` | `NULL` | 终态形状检查 | 完成时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

### 8.3 `job_attempts`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | Attempt ID。 |
| `job_id` | `BINARY(16)` | `NOT NULL` | FK → `jobs.id`；UNIQUE(`job_id`,`attempt_no`) | Job。 |
| `attempt_no` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)`；联合 UNIQUE | 尝试序号。 |
| `owner_id` | `BINARY(16)` | `NOT NULL` | — | 执行 owner。 |
| `fence` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 本次 Fence。 |
| `result` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (RUNNING,SUCCEEDED,FAILED,CANCELLED,EXPIRED)` | 尝试结果。 |
| `progress_cursor` | `VARBINARY(1024)` | `NULL` | — | 有界稳定游标。 |
| `progress_summary` | `JSON` | `NULL` | 应用大小/schema 限制 | 版本化脱敏进度。 |
| `failure_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏失败类别。 |
| `started_at` | `DATETIME(6)` | `NOT NULL` | — | 开始时间。 |
| `lease_expires_at` | `DATETIME(6)` | `NOT NULL` | — | 本次最后 Lease 到期。 |
| `completed_at` | `DATETIME(6)` | `NULL` | — | 结束时间。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 记录创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 进度更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | 进度 CAS 版本。 |

索引 `(state, lease_expires_at, priority, created_at, id)` 用于领取，`(type,state,created_at,id)` 用于管理
分页，幂等键按 job type/目标唯一。旧 owner 的任何进度或状态提交都必须包含 job ID、RUNNING、owner、
Fence 和未过期条件。

### 8.4 `recursive_delete_jobs`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `job_id` | `BINARY(16)` | `NOT NULL` | PK；FK → `jobs.id` | 通用 Job。 |
| `user_id` | `BINARY(16)` | `NOT NULL` | FK → `file_users.id` | 文件树所有者。 |
| `root_entry_id` | `BINARY(16)` | `NOT NULL` | UNIQUE；复合 FK (`root_entry_id`,`user_id`) → `entries(id,user_id)` | 已隐藏目录根。 |
| `root_version` | `BIGINT UNSIGNED` | `NOT NULL` | `CHECK (>0)` | 确认时根版本。 |
| `cursor_entry_id` | `BINARY(16)` | `NULL` | — | 稳定批处理游标。 |
| `deleted_entry_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 已结算 Entry 数。 |
| `released_logical_bytes` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 已释放逻辑字节。 |
| `created_at` | `DATETIME(6)` | `NOT NULL` | — | 创建时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 游标更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

后续批次只沿该稳定 Entry ID 的父子关系处理后代，不按后来可能复用的路径名称匹配，因此不会删除
原路径上后来新建的节点。

## 9. 审计与认证节流

### 9.1 `audit_events`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `id` | `BINARY(16)` | `NOT NULL` | PK | 审计事件 ID。 |
| `occurred_at` | `DATETIME(6)` | `NOT NULL` | INDEX(`domain`,`occurred_at` DESC,`id` DESC) | 事件时间。 |
| `domain` | `VARCHAR(16)` ASCII | `NOT NULL` | `CHECK IN (ADMIN,FILE,SYSTEM)` | 审计域。 |
| `actor_type` | `VARCHAR(16)` ASCII | `NOT NULL` | INDEX | 服务端推导主体类型。 |
| `actor_id` | `BINARY(16)` | `NULL` | INDEX；不设 FK | 主体 ID 快照。 |
| `actor_display` | `VARCHAR(128)` | `NULL` | — | 脱敏主体名快照。 |
| `action` | `VARCHAR(96)` ASCII | `NOT NULL` | INDEX | 稳定动作 code。 |
| `target_type` | `VARCHAR(32)` ASCII | `NOT NULL` | INDEX | 目标类型。 |
| `target_id` | `BINARY(16)` | `NULL` | INDEX；不设 FK | 目标 ID 快照。 |
| `target_display` | `VARCHAR(512)` | `NULL` | — | 脱敏目标显示值。 |
| `result` | `VARCHAR(16)` ASCII | `NOT NULL` | INDEX | 稳定结果类别。 |
| `reason` | `VARCHAR(512)` | `NULL` | Admin 管理写操作为 1–512 字符 | 用户提供的真实原因。 |
| `request_id` | `VARBINARY(128)` | `NOT NULL` | INDEX | 请求 ID。 |
| `source_address_hash` | `BINARY(32)` | `NULL` | — | 来源地址摘要。 |
| `source_logical_path` | `VARCHAR(2048)` | `NULL` | — | 移动等操作的源逻辑路径。 |
| `target_logical_path` | `VARCHAR(2048)` | `NULL` | — | 文件操作目标逻辑路径。 |
| `error_category` | `VARCHAR(64)` ASCII | `NULL` | — | 脱敏错误类别。 |
| `detail_version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | JSON 详情 schema 版本。 |
| `details` | `JSON` | `NULL` | 应用大小/schema 限制 | 有界脱敏扩展详情。 |

约束和索引：

- Admin 管理写操作 reason 为 1–512 字符；系统/文件事件可为空；
- request ID、action、target、result 都是普通列，不埋入 JSON；
- actor/target 不使用会因软删除阻止审计保留的外键；
- `(domain, occurred_at DESC, id DESC)` 为默认 keyset，另有 actor、action、target、result、request ID
  的有界组合索引；
- 不保存密码、密码哈希、完整 token/token 哈希、SQL、文件内容、DSN、Spool/设备绝对路径或堆栈。

### 9.2 `authentication_throttles`

| 字段 | MySQL 类型 | 空值/默认 | 键与约束 | 语义 |
| :--- | :--- | :--- | :--- | :--- |
| `identity_domain` | `VARCHAR(16)` ASCII | `NOT NULL` | PK(1)；`CHECK IN (ADMIN,FILE)` | 身份域。 |
| `account_key_hash` | `BINARY(32)` | `NOT NULL` | PK(2) | 规范账号摘要；不存在账号也使用。 |
| `source_key_hash` | `BINARY(32)` | `NOT NULL` | PK(3) | 来源摘要。 |
| `window_started_at` | `DATETIME(6)` | `NOT NULL` | — | 当前计数窗口起点。 |
| `failure_count` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 0` | — | 窗口失败数。 |
| `locked_until` | `DATETIME(6)` | `NULL` | INDEX | 锁定截止。 |
| `expires_at` | `DATETIME(6)` | `NOT NULL` | INDEX | 可清理时间。 |
| `updated_at` | `DATETIME(6)` | `NOT NULL` | — | 更新时间。 |
| `version` | `BIGINT UNSIGNED` | `NOT NULL DEFAULT 1` | `CHECK (>0)` | CAS 版本。 |

| 表级规则 | 定义 |
| :--- | :--- |
| 主体边界 | 不使用主体外键；存在和不存在的账号走相同键空间与更新路径。 |
| 生命周期 | 安全运行状态，可按 `expires_at` 有界清理。 |

## 10. 初始数据与空库初始化

### 10.1 固定初始数据

首版 Migration 必须在同一受控初始化流程中建立：

1. `schema_metadata` 单例和 `system_state` 单例；
2. 已批准的 Admin 权限类别和权限目录；
3. 不可改 code 的内置 `SUPER_ADMIN` 角色及其全部权限绑定；
4. 固定用户名 `admin` 的 ACTIVE Admin，随机盐 PHC 哈希对应编译时 `admininit`；
5. `admin` 到 `SUPER_ADMIN` 的绑定；
6. `must_change_password=true` 和系统 `bootstrap_required=true`；
7. 必需的全局 Lease key 空槽，不预置有效 owner。

`admininit` 明文只来自已批准的编译时常量，用完即丢弃，不进入 SQL 文件、Migration history、日志、
审计或备份。首次改密事务必须写入新随机盐哈希、递增 `auth_version`、清除 bootstrap 标志并撤销全部
引导 Session；完成前 readiness 失败。

`system_state` 使用 `singleton_id=1`，保存 `bootstrap_required`、可空 `bootstrap_completed_at`、当前实例
安全版本和普通 CAS 字段；不保存运行配置或秘密。

### 10.2 初始化判定

启动先验证配置和 MySQL 8.4 版本，再以固定名称取得 MySQL advisory lock，防止两个空库初始化者并发。

| 数据库状态 | 行为 |
| :--- | :--- |
| 真正空库 | 创建 `schema_metadata(INITIALIZING)`，执行 V1，校验固定 manifest 和初始数据，成功后原子标记 `READY`。 |
| 完整、受支持版本 | 只读验证 manifest/history/约束/初始目录，再取得实例 Lease；不重写 Schema。 |
| ZoneVault 旧版本 | 进入明确的启动 Migration 阶段，取得 schema-maintenance Lease/Fence，执行已打包且可回滚的有序版本；成功前不开放 API/readiness。 |
| 非空但无 ZoneVault marker | 视为外部或错误数据库，拒绝初始化和 readiness，不删除任何对象。 |
| marker 存在但不完整/FAILED | 只允许按 attempt journal 证明安全的同版本恢复或回滚；不能证明时失败关闭并要求人工处理。 |
| 比二进制更新或 history/manifest 漂移 | 拒绝启动和 readiness；不得猜测兼容。 |

advisory lock 只解决 bootstrap 表尚不存在时的并发，不代替持久 Lease/Fence。锁名从配置中的数据库名
经过固定哈希生成，不含 DSN 或密码。

## 11. Migration、失败回滚与发布

每个 Migration 是随二进制发布的不可变资源，包含版本、名称、前置版本和 manifest、向前步骤、逐步
后置验证、反向补偿步骤、SQL/计划 SHA-256、最小/最大应用版本和数据迁移界限。已发布版本不得改写；
修正必须增加新版本。

MySQL 8.4 的单条 DDL 是原子的，但跨多条 DDL 的整个 Migration 不是一个可回滚事务。因此：

1. 每一步执行前写 attempt journal 和预期对象状态；
2. 优先使用兼容的 expand → backfill → validate → contract 阶段；
3. 数据 backfill 使用有界 keyset 批次并记录稳定游标，不与长 DDL 放在同一事务；
4. 失败时仅对本 attempt 已创建且 manifest 精确匹配的对象执行反向补偿；
5. 任何不能无损反向的步骤必须在发布前建立并验证恢复副本，且不会在普通服务启动中自动 contract；
6. 补偿后重新验证旧 manifest；验证失败则保持 `FAILED`，readiness 关闭；
7. 成功时才追加 `schema_history` 并把 `schema_metadata.current_version/manifest` 原子推进。

主 HTTP 服务在 Schema 进入 `READY`、初始目录验证完成和实例 Lease 取得前不绑定业务路由。Migration
过程不提供新增 CLI 管理入口，也不通过普通 Admin API 绕过启动门禁。

## 12. 备份与受控恢复格式

M2 固定备份容器语义，M3/M4 再实现服务和 UI：

- 文件头包含魔数 `ZONEVAULT-METADATA-BACKUP`、格式版本、Schema 版本、database UUID、创建时间、
  固定表 manifest、逐表行数和整体 SHA-256；
- 负载是 ZoneVault 导出器生成的受限 SQL 数据表示，但导入器不得把文本交给 MySQL 执行；
- 导入器有界词法解析固定 `INSERT` 数据子集，拒绝 DDL、注释指令、变量、函数、表达式、未知表/列、
  重复表段、额外语句和尾随内容；
- 解析结果只通过内置表映射和参数化语句写入；全部业务数据在一个事务内导入，任一错误全部回滚；
- 导入只进入版本和 manifest 完全匹配的空业务 Schema，不能覆盖活动数据；提交后运行完整一致性检查；
- 临时文件位于受限临时目录，受总大小/记录/字段上限，成功失败都清理。

恢复目标必须是“当前版本结构完整、除固定种子外没有业务行”的 pristine Schema。导入事务先精确验证
该状态，再移除本次空库产生的 bootstrap Admin/绑定，导入备份主体；目标存在任何额外业务行时拒绝，
不覆盖或合并。权限目录、内置角色和其权限绑定由目标 Migration 提供并与备份 header 校验，不接受
备份数据改写。

导入始终保持 `foreign_key_checks=1`，按父子拓扑写入。循环的 Content/Placement 使用同一事务内的
受控两阶段：Content 先以非可读状态和空 pointer 插入，Placement/Extent 插入后再恢复原状态和
`active_placement_id`，最后才插入 Entry；提交前运行完整一致性检查，事务外不可观察中间形状。

### 12.1 固定表集

| 分类 | 表 | 规则 |
| :--- | :--- | :--- |
| 固定目录 | `admin_permissions`、内置 `admin_roles` 和对应 `admin_role_permissions` | 只把 code/manifest 写入 header；目标 Migration 生成并验证，不导入数据。 |
| 权威元数据 | `system_state`、`admin_principals`、自定义 `admin_roles`/`admin_role_permissions`、`admin_role_bindings`、`file_users`、`entries`、`content_objects`、`storage_targets`、`content_placements`、`hm_smr_extents`、`zone_quarantine_incidents` | 导出；密码 PHC 哈希属于敏感恢复数据但不是明文，必须导出以保留账号。 |
| 持久工作 | `upload_sessions`、`jobs`、`job_attempts`、`recursive_delete_jobs` | 导出；恢复时在导入事务内清除 owner/expiry，使恢复器按状态接管。 |
| 历史 | `audit_events` | 导出并保留事件 ID/时间。 |
| Schema | marker、版本、history | 只进入签名文件头，不作为可执行数据导入；目标 Schema 由当前二进制先安装验证。 |
| 排除 | `admin_sessions`、`admin_session_tokens`、`authentication_throttles`、`runtime_leases`、`storage_target_observations`、`zone_observations`、`schema_migration_attempts` | 不导出；它们是凭据、执行记录或可重建运行状态。 |

导出不包含 token 明文或哈希、运行配置、MySQL 凭据、绝对设备/Spool 路径。备份文件包含密码哈希、
用户名、文件名和审计，因此产品实现必须把它视为高敏感数据；M4 下载响应禁止缓存并明确提示安全保管。

恢复事务提交后：所有 Lease 为空、Admin Session 不存在、Job/Placement/Content writer 所有权过期、
Zone observation 为空；服务必须重新核验 Schema、引用/用量和真实 Target 身份后才能开放 readiness。
恢复不写介质，也不声称能恢复缺失或损坏的文件字节。

## 13. 必需查询与索引门禁

实现 DDL 前必须为下列查询记录 `EXPLAIN` 证据，并使用代表性数据量验证无无界全表扫描：

| 查询族 | 主要索引起点 |
| :--- | :--- |
| 目录列表/逐段路径 | Entry `(user,parent,state,normalized_name,id)` |
| Entry 祖先可见性 | Entry `(user,id,parent,state)` |
| Content 身份收敛 | Content `(sha256,size)` unique |
| Content ACTIVE 引用 | Entry `(user,state,content,id)` 或按 Content 的等价覆盖索引 |
| 过期上传/writer | Session/Content/Placement `(state,expiry,id)` |
| 当前 Placement | Content 主键读取 pointer，再按 Placement 主键；禁止 `MAX(generation)` |
| Zone 占用/GC | Extent `(target,geometry,zone,offset)`，Placement `(target,state,id)` |
| 未解决 Quarantine | 唯一 `(target,geometry,zone,open_incident)` |
| Job 领取/管理列表 | Job `(state,lease_expiry,priority,created,id)`、`(type,state,created,id)` |
| Audit keyset/filter | `(domain,time,id)` 加主体/动作/目标/结果的受控组合 |
| Reconcile | 每个状态表的 `(state,updated_at,id)` 和所有外键反向索引 |

Zone observation 需要用代表性 Zone 数量比较全量扫描和增量 upsert 的耗时、redo/索引写放大与陈旧扫描
竞争；缓存缺失或过期时的分配测试必须证明实时扫描或失败关闭，不能命中缓存后继续危险操作。

## 14. 一致性与故障验证矩阵

### 14.1 DDL/Repository 约束测试

至少覆盖：

- 相同 Content 身份、ACTIVE 同名 Entry、User 根、Placement generation 和未解决 Quarantine 的并发冲突；
- 跨 User 父引用、文件/目录 Content 形状、P0 replica、非对齐/零长度 Extent 的拒绝；
- Content active pointer 的同 Content 复合外键及 LIVE/replica Repository 守卫；
- 父状态、目录环、Extent 连续/覆盖、配额条件更新和最后引用删除的事务回滚；
- 递归删除根/Job 二者同时提交或同时不存在；
- Lease 重取 Fence 递增，旧 owner 无法提交 Job、Placement、Quarantine 或进度；
- 任意业务外键没有 CASCADE DELETE，软删除历史仍可查询。

### 14.2 初始化与 Migration

在隔离临时 MySQL 8.4 中至少测试：

1. 真空数据库一次初始化成功并通过表、列、索引、外键、`CHECK`、初始角色和 manifest 检查；
2. 两个初始化者竞争时只有一个执行，结果收敛；
3. 每个初始化步骤前后注入失败，成功回滚到真空或留下可证明、可恢复且 readiness 关闭的 FAILED marker；
4. 非空无 marker、缺表、缺索引、错误约束、history 缺口、checksum 漂移、新旧不兼容版本全部拒绝；
5. 每个 Migration 步骤失败后补偿并恢复旧 manifest，旧版本仍可读；
6. Schema Lease 过期后旧 Fence 不能写 history 或推进版本；
7. 初始化 admin、角色和权限重复执行不产生重复或覆盖用户修改。

### 14.3 备份恢复

至少测试固定表集往返、最大允许输入、截断/篡改 checksum、未知表/列/SQL、重复主键、错误外键、
错误 Schema 版本、事务提交失败、临时文件清理、Session/Token/Lease/observation 不导出，以及恢复后
引用、用量、active pointer、Job/owner 和 readiness 检查。

这些测试只允许使用临时 MySQL、临时目录和合成设备标识。自动化结果不能替代 M7 真实硬件验收。

## 15. M2 分阶段退出条件

| 阶段 | 状态 | 退出证据 |
| :--- | :--- | :--- |
| M2-D1 逻辑 Schema 设计 | `IN_PROGRESS` | 本文获批准，所有 M1 不变量有 DDL/Repository/启动责任。 |
| M2-D2 Migration 与初始化实现 | `NOT_STARTED` | SQL/Go 实现、固定 manifest、空库及失败注入测试。 |
| M2-D3 备份恢复实现 | `NOT_STARTED` | 固定格式、有界解析、事务回滚和敏感字段排除测试。 |
| M2-D4 性能与完整门禁 | `NOT_STARTED` | 代表性 EXPLAIN/Zone observation 测试及全量隔离 MySQL 门禁。 |

M2 只有在 D1 至 D4 全部完成、相关需求达到 `VERIFIED` 且用户批准后才能退出。本文获批本身只完成
设计阶段，不能替代可执行 DDL、Migration、备份恢复或测试。

## 16. 待评审结论

本草案请求确认下列内部表示；它们不新增用户入口或改变 P0 产品流程：

1. 主键使用服务端 UUIDv7 的 `BINARY(16)` 表示；
2. 持久根 Entry，以生成列唯一索引保证每 User 最多一个根，以 User+根创建事务保证至少一个；
3. 状态使用 `VARCHAR + CHECK`，不使用 MySQL `ENUM` 或业务触发器；
4. 文件树不建立闭包表，移动只改必要节点，ID/搜索查询通过有界祖先检查排除 DELETED 祖先；
5. Admin Token 使用独立 token 表保存哈希和轮换历史，备份排除全部 Session/Token；
6. 备份导入只接受受限数据 SQL 子集并转为固定参数化写入，不执行上传 SQL；
7. Zone observation 保存每个几何 generation/Zone 的最近缓存，不作为分配或 Reset 权威；
8. Migration 使用显式 journal 和逐步补偿处理 MySQL 跨语句 DDL 不可整体回滚的现实。

任一结论改变时，先更新本文及受影响的约束/测试矩阵，再进入实现。
