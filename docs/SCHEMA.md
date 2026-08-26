# ZoneVault M2 MySQL 8.4 Schema 设计

版本：0.1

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

## 3. 关系概览

```text
schema_metadata ── schema_history ── schema_migration_attempts

admin_principals ──< admin_role_bindings >── admin_roles ──< admin_role_permissions >── admin_permissions
       └──< admin_sessions ──< admin_session_tokens

file_users ──< entries ──> content_objects ──active_placement_id──┐
    │             │                 └──< content_placements <─────┘
    │             │                              ├── storage_targets
    │             │                              └──< hm_smr_extents
    │             └──< upload_sessions
    │
    └── logical usage/reservations

storage_targets ──< storage_target_observations
       ├──< zone_observations
       └──< zone_quarantine_incidents

jobs ──< job_attempts
  └── recursive_delete_jobs ── entries

runtime_leases
audit_events
```

图中的引用方向不表示删除方向。循环引用 `content_objects.active_placement_id` 在基础表创建后通过单独
Migration 增加；所有循环外键安装完成并验证前，Schema 不得进入 `READY`。

## 4. Schema 与初始化元数据

### 4.1 `schema_metadata`

单例行是 ZoneVault Schema 标记和 readiness 的首要权威。

| 字段 | 类型/约束 | 语义 |
| :--- | :--- | :--- |
| `singleton_id` | `TINYINT UNSIGNED PRIMARY KEY CHECK (=1)` | 保证只有一行。 |
| `product_marker` | `VARBINARY(32) NOT NULL CHECK (= 'zonevault')` | 区分外部或错误数据库。 |
| `database_uuid` | `BINARY(16) NOT NULL UNIQUE` | 数据库实例身份；备份恢复后保留。 |
| `state` | ASCII `VARCHAR(16)` | `INITIALIZING`、`READY`、`MIGRATING`、`FAILED`。 |
| `current_version` | `BIGINT UNSIGNED NOT NULL` | 已完整验证的版本；不能指向部分 Migration。 |
| `manifest_sha256` | `BINARY(32) NOT NULL` | 当前版本的固定对象清单摘要。 |
| `last_attempt_id` | `BINARY(16) NULL` | 最近一次 Migration 尝试。 |
| `created_at/updated_at` | `DATETIME(6)` | 初始化与最后状态变更时间。 |

`state != READY`、版本不等于当前二进制要求、manifest 不匹配或单例缺失时，readiness 必须失败。

### 4.2 `schema_history`

只记录成功版本，字段为 `version` 主键、唯一 `migration_id`、名称、SQL/计划 SHA-256、from/to manifest、
二进制发布版本、执行者实例、开始/完成时间。历史只追加，不允许普通 Repository 更新或删除。

### 4.3 `schema_migration_attempts`

记录每次初始化、升级或回滚尝试：attempt ID、目标版本、方向、前置检查结果、状态
`RUNNING/SUCCEEDED/FAILED/ROLLED_BACK`、执行者实例、数据库 Fence、脱敏失败类别和时间。不得保存 SQL
正文、DSN、数据库密码或堆栈。

### 4.4 `system_state`

运行期单例行保存 `bootstrap_required`、可空 `bootstrap_completed_at`、安全状态版本和普通 CAS 字段。
它是“首次改密是否完成”和 P0 单 ACTIVE Target 激活事务的共同串行化行，不保存配置或秘密。Schema
完整性检查要求该行存在且 `singleton_id=1`；备份恢复保留其引导状态。

## 5. 身份、授权与会话

### 5.1 Admin 身份域

#### `admin_principals`

字段包括：ID、原始/规范用户名、PHC 密码哈希、状态 `ACTIVE/DISABLED`、`auth_version`、
`must_change_password`、密码变更时间、失败计数/锁定截止时间、版本和时间戳。

关键约束与索引：

- `UNIQUE(normalized_username)`；用户名格式的完整规则仍由服务层统一验证；
- `auth_version > 0`，失败计数非负；
- 固定 `admin` 仍使用普通稳定 ID，不以用户名作为外键；
- 最后一个活动 `SUPER_ADMIN` 的保护由锁定角色和 Admin 行的事务完成，不能由单行 `CHECK` 推断。

#### `admin_roles`、`admin_permissions`

角色字段为 ID、唯一稳定 code、显示名、是否内置、状态和版本。权限字段为唯一稳定 code、类别、说明和
引入版本；权限目录是 Migration 管理的初始数据，运行时不得删除或改变既有 code 的含义。

M2 初始权限类别固定为：`system`、`device`、`content`、`zone`、`user`、`job`、`index`、`audit`、
`identity`、`database`。精确 action code 在 HTTP API 设计时只能细分这些已批准类别，不能绕过 PRD
增加新的管理能力。

`admin_role_permissions(role_id, permission_id)` 和
`admin_role_bindings(admin_id, role_id)` 使用复合主键和默认 `NO ACTION` 外键。内置 `SUPER_ADMIN` 是 M2
唯一必须种子的角色，绑定全部初始权限；其他内置角色只有在后续权限/API 评审明确其边界后才能加入。

#### `admin_sessions`、`admin_session_tokens`

Session 保存 ID、Admin ID、创建时的 `auth_version`、绝对到期时间、最后活动时间、撤销时间/原因类别、
来源摘要和版本。Token 表按 Session 保存 `ACCESS/REFRESH`、rotation generation、`BINARY(32)` token
哈希、状态 `ACTIVE/USED/REVOKED/EXPIRED`、到期和使用时间。

约束包括：

- token 哈希全局唯一，且同一 Session/kind/generation 唯一；
- 生成列只让同一 Session 每种 kind 最多一个 `ACTIVE` token；
- refresh 轮换在同一事务把旧 token 标记 `USED`、插入下一代并更新 Session；
- 撤销、改密、权限安全属性变化按 Session 和 `auth_version` 立即失效；
- 任何 token 明文都不进入数据库、日志、审计或备份。

### 5.2 文件用户身份域与配额

#### `file_users`

字段包括：ID、原始/规范用户名、PHC 密码哈希、状态 `ACTIVE/DISABLED`、读/写/删除权限、
`auth_version`、`quota_bytes`、`logical_used_bytes`、`reserved_bytes`、`active_file_count`、
`reserved_entry_count`、失败计数/锁定截止时间、版本和时间戳。

关键约束：

- 规范用户名唯一，Admin 与文件用户各自独立唯一，不做跨域唯一；
- 所有用量和预占非负，`logical_used_bytes <= quota_bytes`；
- 预占通过条件更新验证 `requested_bytes <= quota_bytes - logical_used_bytes - reserved_bytes`，避免加法溢出；
- 用户创建事务先插入 User，再插入其持久根 Entry；事务外不能观察到缺根 User；
- User 停用或未来软删除不级联 Entry、Content 或审计。

`active_file_count` 与 `reserved_entry_count` 用于并发守恒和配置上限裁决，不在 M2 新增独立的用户可见
Entry 配额产品行为。

## 6. 文件树、内容、上传与配额

### 6.1 `entries`

| 字段 | 类型/约束 | 语义 |
| :--- | :--- | :--- |
| `id` | `BINARY(16) PRIMARY KEY` | 稳定 Entry ID。 |
| `user_id` | `BINARY(16) NOT NULL` | 文件树所有者。 |
| `parent_id` | `BINARY(16) NULL` | `NULL` 只允许持久根。 |
| `name` | `VARCHAR(255) NOT NULL` | 原始段名；根为零长度。 |
| `normalized_name` | `VARBINARY(1020) NOT NULL` | 服务层统一规范化后的 UTF-8 字节；根为空。 |
| `kind` | ASCII `VARCHAR(16)` | `DIRECTORY/FILE`。 |
| `state` | ASCII `VARCHAR(16)` | `ACTIVE/DELETED`。 |
| `content_id` | `BINARY(16) NULL` | 文件的不可变 Content。删除后保留引用历史。 |
| `etag_version` | `BIGINT UNSIGNED NOT NULL` | 强 ETag 的数据库版本输入。 |
| `deleted_at` | `DATETIME(6) NULL` | 逻辑删除时间。 |
| `created_at/updated_at/version` | 常规字段 | 审计和 CAS。 |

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

字段包括：ID、`sha256 BINARY(32)`、`size_bytes`、状态
`WRITING/AVAILABLE/FAILED/DELETED/RECLAIMED`、可空 `active_placement_id`、writer owner/Fence/expiry、
失败类别、校验时间、版本和时间戳。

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

字段包括：ID、User、请求幂等键摘要、状态
`ACCEPTING/SPOOLED/RESOLVING/WAITING_CONTENT/WRITING/COMMITTING/SUCCEEDED/FAILED`、目标父 Entry、
原始/规范目标名、目标 Entry/预期 ETag、声明/实际长度和 SHA-256、opaque spool ID、Content ID、
预占字节/Entry 数、预占结算状态、owner/Fence/expiry、脱敏失败类别、过期时间、版本和时间戳。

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

字段包括：稳定 target UUID（主键）、backend kind `HM_SMR_ZONEFS`、永久身份类型和值、状态
`DISABLED/ACTIVE/DRAINING/REMOVED`、注册时几何摘要、当前几何 generation、版本和时间戳。

- 永久身份 `(identity_kind, normalized_identity)` 唯一且 REMOVED 后仍占用；
- P0 只允许一个 ACTIVE Target，由激活事务锁定单例 `system_state` 后检查；
- REMOVED 终态、稳定身份不可改和安全移除前置条件由 Repository CAS 保证；
- 本表不保存 `/dev/sdX`、挂载点或把缓存容量当作可分配容量。

### 7.2 `storage_target_observations`

每次核验的有界历史记录：Target、observation ID/时间、几何 generation、设备节点和挂载点、观察到的
永久身份、HM 类型、zonefs/mount 验证、服务身份可写检查、容量摘要、SMART 脱敏摘要、结果和过期时间。
索引 `(target_id, observed_at DESC, id DESC)` 取得最新观察。

路径字段仅供管理诊断，输出和日志必须按权限脱敏；任一旧 observation 不能授权分配、写入或 Reset。

### 7.3 `content_placements`

字段包括：ID、Content、Target、`replica_no`、generation、状态
`PLANNED/WRITING/LIVE/FAILED/GARBAGE/RECLAIMED`、物理字节、writer owner/Fence/expiry、计划/写入/
强校验时间、校验摘要、介质触及状态 `NO/YES/UNKNOWN`、失败类别、版本和时间戳。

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

字段包括：ID、Placement、Target、ordinal、几何 generation、Zone 编号和类型、物理 offset、物理长度、
逻辑长度、计划时写指针、介质触及状态、最后核验时间/结果和创建时间。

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

保存 Target、几何 generation、Zone 编号/类型、condition、capacity、write pointer、开始 offset、观察时间、
扫描 ID 和脱敏异常类别。`UNIQUE(target_id, geometry_generation, zone_no)` 保存每个当前 Zone 的最近缓存，
批量 upsert 受扫描 ID 和 observed_at CAS 保护，防止旧扫描覆盖新扫描。

索引支持 Target/扫描分页和陈旧时间查询。此表不被 Extent 外键引用；删除或陈旧缓存不改变任何分配账本。

### 7.6 `zone_quarantine_incidents`

字段包括：事故 ID、Target、几何 generation、Zone 编号、状态 `QUARANTINED/RESETTING/RESOLVED`、原因
类别、来源 Placement/Job、reset owner/Fence、首次/最后观察、解决时间、版本和时间戳。

生成列 `open_incident = CASE WHEN state IN ('QUARANTINED','RESETTING') THEN 1 END`，唯一索引
`(target_id, geometry_generation, zone_no, open_incident)` 保证同一 Zone 最多一个未解决轮次；NULL 允许
保留多次已解决历史。RESETTING 必须有 owner/Fence，RESOLVED 必须有解决时间。任何状态都不级联删除。

## 8. Job、Lease 与恢复所有权

### 8.1 `runtime_leases`

以稳定 `lease_key VARCHAR(191)` 为主键，保存 owner instance ID、单调 Fence、到期时间、取得/续租时间和
版本。初始 key 至少包括 `instance`、`write-scheduler`、`gc`、`device-maintenance`、`schema-maintenance`
和 `job-scheduler`；按 Target/Job 细分的 key 使用有界、规范格式。

取得过期 Lease 的单条条件更新必须同时写入新 owner、`fence=fence+1` 和新 expiry；续租与释放包含旧
owner/Fence 条件。Fence 达到上限时失败关闭，不回绕。业务事务使用数据库时间比较，不使用进程本地
时钟裁决所有权。

### 8.2 `jobs` 与 `job_attempts`

Job 保存 ID、type、状态 `PENDING/RUNNING/SUCCEEDED/FAILED/CANCELLED`、目标类型/ID、请求者、request ID、
幂等键摘要、当前 attempt、owner/Fence/expiry、进度计数、脱敏错误类别、取消请求、版本和时间戳。

Attempt 是只追加历史，保存 `(job_id, attempt_no)` 唯一键、owner、Fence、开始/结束、结果、进度游标和
有版本的有界 JSON 摘要。Job 的 RUNNING owner/Fence/expiry 必须整组存在；终态不得保留有效 owner。

索引 `(state, lease_expires_at, priority, created_at, id)` 用于领取，`(type,state,created_at,id)` 用于管理
分页，幂等键按 job type/目标唯一。旧 owner 的任何进度或状态提交都必须包含 job ID、RUNNING、owner、
Fence 和未过期条件。

### 8.3 `recursive_delete_jobs`

Job ID 同时为主键和外键，另存 User、唯一 root Entry ID、确认时的根版本、稳定后代游标和累计结算值。
`UNIQUE(root_entry_id)` 保证一个被删除根只有一个递归删除 Job。确认事务同时把根标记 DELETED、创建
Job 和本行；失败时全部回滚。

后续批次只沿该稳定 Entry ID 的父子关系处理后代，不按后来可能复用的路径名称匹配，因此不会删除
原路径上后来新建的节点。

## 9. 审计与认证节流

### 9.1 `audit_events`

审计是只追加表，字段包括：事件 ID/时间、domain `ADMIN/FILE/SYSTEM`、服务端推导的 actor type/ID 与
脱敏名称快照、action、target type/ID 与脱敏显示值、结果、原因、request ID、来源地址摘要、源/目标
逻辑路径（仅要求的文件操作）、错误类别和版本化有界 JSON 详情。

约束和索引：

- Admin 管理写操作 reason 为 1–512 字符；系统/文件事件可为空；
- request ID、action、target、result 都是普通列，不埋入 JSON；
- actor/target 不使用会因软删除阻止审计保留的外键；
- `(domain, occurred_at DESC, id DESC)` 为默认 keyset，另有 actor、action、target、result、request ID
  的有界组合索引；
- 不保存密码、密码哈希、完整 token/token 哈希、SQL、文件内容、DSN、Spool/设备绝对路径或堆栈。

### 9.2 `authentication_throttles`

使用身份域、规范账号摘要和来源摘要组成主键，保存窗口、失败数、锁定截止和版本；不存在的账号也走
相同键空间与更新路径，避免从数据库行为暴露账号是否存在。该表是安全运行状态，不使用主体外键，
可按过期时间有界清理。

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
