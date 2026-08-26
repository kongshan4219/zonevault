# ZoneVault 可实现需求与追踪基线

版本：1.5

状态：M0、M1 已批准；统一 Principal/RBAC 身份修订已确认；M2 Schema 设计中（未批准）

批准日期：2026-08-26

## 1. 文档定位

本文档把已批准的 P0 产品范围转换为实现与验收追踪基线。需求行为的权威原文仍在
[`PRD.md`](PRD.md)；本文档不复制需求正文，只记录需求 ID、计划里程碑、实现状态和验证证据，
避免形成第二套产品定义。

本基线包含：

- PRD 第 8 节的 114 项 P0 功能需求。
- PRD 第 11 节的 16 项首版非功能需求。
- PRD 第 14.1 节的 26 条 P0 产品验收标准。
- M0/M1 批准状态、后续里程碑和已批准的内部表示。

PRD 已批准的 P1/P2 范围边界不纳入本文件的 P0 实现完成度；真实硬件验收结果、Schema 字段、
HTTP 字段和工程包结构也不会因 M0 批准而自动确定。任何新增或改变用户可见行为的需求，必须先
更新并批准 PRD，再进入本文件。

## 2. 状态与证据规则

### 2.1 实现状态

| 状态 | 含义 |
| :--- | :--- |
| `NOT_STARTED` | 已进入批准基线，但尚无可验收实现。 |
| `IN_PROGRESS` | 正在设计或实现，尚未满足全部验收条件。 |
| `IMPLEMENTED` | 生产代码和相关文档已完成，但尚未通过全部规定门禁。 |
| `VERIFIED` | 已运行并通过该需求要求的自动化门禁，证据已记录。 |
| `BLOCKED` | 存在明确阻塞条件，并在证据栏记录原因、责任和解除条件。 |

状态只能随真实证据向前更新。页面、Mock、类型、表或未运行的测试不能使需求成为 `IMPLEMENTED`
或 `VERIFIED`。

### 2.2 验证证据

验证证据至少记录：

- 实现提交或文件位置。
- 自动化测试名称及实际运行命令。
- HTTP API 需求对应的 `HTTP_API.md` 契约位置。
- 失败路径、授权和崩溃恢复测试结果。
- 需要真实硬件的项目只记录“自动化通过”与“硬件待验收”的独立状态，不相互替代。

M1 关联需求的设计证据指向 [`LIFECYCLE_DESIGN.md`](LIFECYCLE_DESIGN.md)；M2 Schema 设计证据指向
[`SCHEMA.md`](SCHEMA.md)。设计证据只支持 `IN_PROGRESS`，不表示生产实现或自动化验证完成；未进入
M1/M2 设计范围的需求仍未开始。

## 3. 里程碑状态

| 里程碑 | 范围 | 状态 | 退出证据 |
| :--- | :--- | :--- | :--- |
| M0 | 产品定稿与 P0 行为批准 | `VERIFIED` | [`PRD.md`](PRD.md) 1.2；用户于 2026-08-26 确认统一 Principal/RBAC 身份修订 |
| M1 | 生命周期、状态机、事务与崩溃恢复设计 | `VERIFIED` | [`LIFECYCLE_DESIGN.md`](LIFECYCLE_DESIGN.md) 1.1；统一 Principal 所有权术语已同步，不改变已批准状态机 |
| M2 | MySQL 8.4 Schema、Migration 与初始化基线 | `IN_PROGRESS` | [`SCHEMA.md`](SCHEMA.md) 0.4 草案；统一 Principal/RBAC 后收敛为 17 表，仅为设计证据，尚无 DDL、Migration 或隔离 MySQL 测试 |
| M3 | 核心服务与单目标 HM-SMR 后端 | `NOT_STARTED` | — |
| M4 | Web UI 与管理面 | `NOT_STARTED` | — |
| M5 | HTTP 文件能力与端到端契约 | `NOT_STARTED` | — |
| M6 | P1 多目标运营能力 | `NOT_STARTED` | — |
| M7 | 经单独批准的真实硬件验收 | `NOT_STARTED` | — |

## 4. P0 功能需求追踪

以下需求均已批准，需求正文见 PRD 对应小节。计划里程碑列列出该需求必须产出设计、实现或验证
证据的阶段；列出的全部阶段完成后，需求才能标记为 `VERIFIED`。

### 4.1 管理入口、CLI 与配置

PRD 来源：[第 8.1 节](PRD.md#81-管理入口cli-与配置)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-UI-001` | M4 | `NOT_STARTED` | — |
| `ZV-FR-CLI-001` | M3 | `NOT_STARTED` | — |
| `ZV-FR-CONFIG-001` | M3 | `NOT_STARTED` | — |
| `ZV-FR-CONFIG-002` | M2/M3 | `IN_PROGRESS` | [`SCHEMA.md` §10.2](SCHEMA.md#102-初始化判定) |
| `ZV-FR-UI-002` | M4 | `NOT_STARTED` | — |

### 4.2 身份、权限与会话

PRD 来源：[第 8.2 节](PRD.md#82-身份权限与会话)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-ID-001` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §5](SCHEMA.md#5-principalrbac-与会话) |
| `ZV-FR-ID-002` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §5](SCHEMA.md#5-principalrbac-与会话) |
| `ZV-FR-ID-003` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §5.1](SCHEMA.md#51-principals)、[`SCHEMA.md` §5.3](SCHEMA.md#53-role_permissions) |
| `ZV-FR-ID-004` | M2/M3 | `IN_PROGRESS` | [`SCHEMA.md` §5](SCHEMA.md#5-principalrbac-与会话) |
| `ZV-FR-ID-005` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §5.5](SCHEMA.md#55-sessions) |
| `ZV-FR-ID-007` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-ID-008` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-ID-009` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-ID-010` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §10.1](SCHEMA.md#101-固定初始数据) |
| `ZV-FR-ID-011` | M3/M4/M5 | `NOT_STARTED` | — |

### 4.3 Admin 管理

PRD 来源：[第 8.3 节](PRD.md#83-admin-管理)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-ADMIN-001` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-ADMIN-002` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-ADMIN-003` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-ADMIN-004` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-ADMIN-005` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-ADMIN-006` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §8](SCHEMA.md#8-joblease-与恢复所有权)、[`SCHEMA.md` §9.1](SCHEMA.md#91-audit_events) |

### 4.4 用户文件树与 Entry

PRD 来源：[第 8.4 节](PRD.md#84-用户文件树与-entry)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-ENTRY-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.2](LIFECYCLE_DESIGN.md#32-entry) |
| `ZV-FR-ENTRY-002` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.2](LIFECYCLE_DESIGN.md#32-entry) |
| `ZV-FR-ENTRY-003` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-ENTRY-004` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §4](LIFECYCLE_DESIGN.md#4-并发与锁顺序) |
| `ZV-FR-ENTRY-005` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.5](LIFECYCLE_DESIGN.md#55-新建目录移动重命名与复制) |
| `ZV-FR-ENTRY-006` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.2](LIFECYCLE_DESIGN.md#32-entry) |
| `ZV-FR-ENTRY-007` | M3/M5 | `NOT_STARTED` | — |
| `ZV-FR-ENTRY-008` | M2/M3/M5 | `IN_PROGRESS` | [`SCHEMA.md` §6.1](SCHEMA.md#61-entries) |
| `ZV-FR-ENTRY-009` | M3/M5 | `NOT_STARTED` | — |
| `ZV-FR-ENTRY-010` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-ENTRY-011` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §2](LIFECYCLE_DESIGN.md#2-全局不变量) |
| `ZV-FR-ENTRY-012` | M1/M2/M3/M5 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.5](LIFECYCLE_DESIGN.md#55-新建目录移动重命名与复制) |

### 4.5 Content、上传与去重

PRD 来源：[第 8.5 节](PRD.md#85-content上传与去重)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-CONTENT-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.3](LIFECYCLE_DESIGN.md#33-contentobject) |
| `ZV-FR-CONTENT-002` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.3](LIFECYCLE_DESIGN.md#33-contentobject) |
| `ZV-FR-UPLOAD-001` | M1/M3/M5 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.2](LIFECYCLE_DESIGN.md#52-上传新文件) |
| `ZV-FR-UPLOAD-002` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.2](LIFECYCLE_DESIGN.md#52-上传新文件) |
| `ZV-FR-UPLOAD-003` | M1/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.2](LIFECYCLE_DESIGN.md#52-上传新文件) |
| `ZV-FR-UPLOAD-004` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.3](LIFECYCLE_DESIGN.md#53-去重与等待者) |
| `ZV-FR-UPLOAD-005` | M3/M5 | `NOT_STARTED` | — |
| `ZV-FR-UPLOAD-006` | M1/M2/M3/M5 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.4](LIFECYCLE_DESIGN.md#54-覆盖文件) |
| `ZV-FR-UPLOAD-007` | M5 | `NOT_STARTED` | — |
| `ZV-FR-UPLOAD-008` | M3/M5 | `NOT_STARTED` | — |
| `ZV-FR-UPLOAD-009` | M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-UPLOAD-010` | M3/M4/M5 | `NOT_STARTED` | — |

### 4.6 读取、预览与校验

PRD 来源：[第 8.6 节](PRD.md#86-读取预览与校验)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-READ-001` | M3/M5 | `NOT_STARTED` | — |
| `ZV-FR-READ-002` | M3/M5 | `NOT_STARTED` | — |
| `ZV-FR-READ-003` | M3/M5 | `NOT_STARTED` | — |
| `ZV-FR-VERIFY-001` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-VERIFY-002` | M3 | `NOT_STARTED` | — |
| `ZV-FR-READ-004` | M5 | `NOT_STARTED` | — |
| `ZV-FR-READ-005` | M3/M5 | `NOT_STARTED` | — |
| `ZV-FR-READ-006` | M5 | `NOT_STARTED` | — |
| `ZV-FR-MEDIA-001` | M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-MEDIA-002` | M4/M5 | `NOT_STARTED` | — |

### 4.7 StorageTarget 与设备

PRD 来源：[第 8.7 节](PRD.md#87-storagetarget-与设备)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-TARGET-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.5](LIFECYCLE_DESIGN.md#35-storagetarget) |
| `ZV-FR-TARGET-002` | M1/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.5](LIFECYCLE_DESIGN.md#35-storagetarget) |
| `ZV-FR-TARGET-003` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.5](LIFECYCLE_DESIGN.md#35-storagetarget) |
| `ZV-FR-TARGET-006` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-TARGET-007` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.5](LIFECYCLE_DESIGN.md#35-storagetarget) |
| `ZV-FR-DEV-001` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-DEV-002` | M3/M4/M7 | `NOT_STARTED` | — |
| `ZV-FR-DEV-003` | M1/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §4](LIFECYCLE_DESIGN.md#4-并发与锁顺序) |
| `ZV-FR-DEV-004` | M3 | `NOT_STARTED` | — |

### 4.8 Placement 与 HM-SMR Extent

PRD 来源：[第 8.8 节](PRD.md#88-placement-与-hm-smr-extent)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-PLACE-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.4](LIFECYCLE_DESIGN.md#34-contentplacement) |
| `ZV-FR-PLACE-002` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.4](LIFECYCLE_DESIGN.md#34-contentplacement) |
| `ZV-FR-PLACE-003` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.8](LIFECYCLE_DESIGN.md#58-placement-搬迁) |
| `ZV-FR-HMSMR-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.6](LIFECYCLE_DESIGN.md#36-hmsmr-extent) |
| `ZV-FR-HMSMR-002` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.6](LIFECYCLE_DESIGN.md#36-hmsmr-extent) |
| `ZV-FR-HMSMR-003` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.8](LIFECYCLE_DESIGN.md#38-jobleasefence-与-quarantine) |
| `ZV-FR-HMSMR-004` | M1/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.6](LIFECYCLE_DESIGN.md#36-hmsmr-extent) |
| `ZV-FR-HMSMR-005` | M1/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.6](LIFECYCLE_DESIGN.md#36-hmsmr-extent) |

### 4.9 删除、GC 与回收

PRD 来源：[第 8.9 节](PRD.md#89-删除gcplacement-搬迁与-drain)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-DELETE-001` | M1/M2/M3/M5 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.6](LIFECYCLE_DESIGN.md#56-删除文件与空目录) |
| `ZV-FR-DELETE-002` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.6](LIFECYCLE_DESIGN.md#56-删除文件与空目录) |
| `ZV-FR-DELETE-003` | M1/M2/M3/M4/M5 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.7](LIFECYCLE_DESIGN.md#57-递归目录删除) |
| `ZV-FR-GC-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.6](LIFECYCLE_DESIGN.md#56-删除文件与空目录) |
| `ZV-FR-GC-002` | M1/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.9](LIFECYCLE_DESIGN.md#59-zone-gc-与-reset) |
| `ZV-FR-GC-003` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-GC-004` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.8](LIFECYCLE_DESIGN.md#58-placement-搬迁) |
| `ZV-FR-GC-005` | M1/M2/M3/M7 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.9](LIFECYCLE_DESIGN.md#59-zone-gc-与-reset) |

### 4.10 恢复、作业与运行时租约

PRD 来源：[第 8.10 节](PRD.md#810-恢复作业与运行时租约)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-REC-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §6](LIFECYCLE_DESIGN.md#6-崩溃恢复矩阵) |
| `ZV-FR-REC-002` | M1/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §6](LIFECYCLE_DESIGN.md#6-崩溃恢复矩阵) |
| `ZV-FR-REC-003` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §6](LIFECYCLE_DESIGN.md#6-崩溃恢复矩阵) |
| `ZV-FR-JOB-001` | M1/M2/M3/M4 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.8](LIFECYCLE_DESIGN.md#38-jobleasefence-与-quarantine) |
| `ZV-FR-JOB-002` | M1/M2/M3/M4 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.8](LIFECYCLE_DESIGN.md#38-jobleasefence-与-quarantine) |
| `ZV-FR-LEASE-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.8](LIFECYCLE_DESIGN.md#38-jobleasefence-与-quarantine) |
| `ZV-FR-LEASE-002` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.8](LIFECYCLE_DESIGN.md#38-jobleasefence-与-quarantine) |

### 4.11 配额与用量

PRD 来源：[第 8.11 节](PRD.md#811-配额与用量)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-QUOTA-001` | M1/M2/M3/M4/M5 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.7](LIFECYCLE_DESIGN.md#37-uploadsession-与配额预占) |
| `ZV-FR-QUOTA-002` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §7](SCHEMA.md#7-存储目标placement-与-hm-smr-私有表) |
| `ZV-FR-QUOTA-003` | M1/M2/M3/M5 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3.7](LIFECYCLE_DESIGN.md#37-uploadsession-与配额预占) |

### 4.12 HTTP 文件 API

PRD 来源：[第 8.12 节](PRD.md#812-http-文件-api)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-PROTO-001` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-PROTO-002` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-PROTO-004` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-PROTO-005` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-PROTO-009` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-PROTO-010` | M4/M5 | `NOT_STARTED` | — |

### 4.13 审计与管理可观测性

PRD 来源：[第 8.13 节](PRD.md#813-审计)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-AUDIT-001` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §9.1](SCHEMA.md#91-audit_events) |
| `ZV-FR-AUDIT-002` | M2/M3/M4/M5 | `IN_PROGRESS` | [`SCHEMA.md` §9.1](SCHEMA.md#91-audit_events) |
| `ZV-FR-AUDIT-003` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-AUDIT-004` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-AUDIT-005` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-OBS-001` | M3/M4 | `NOT_STARTED` | — |

### 4.14 运行时与可观测性

PRD 来源：[第 8.14 节](PRD.md#814-运行时与可观测性)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-OPS-001` | M2/M3 | `IN_PROGRESS` | [`SCHEMA.md` §8.1](SCHEMA.md#81-runtime_leases) |
| `ZV-FR-OPS-002` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §4.1](SCHEMA.md#41-schema_migrations)、[`SCHEMA.md` §10](SCHEMA.md#10-初始数据与空库初始化) |
| `ZV-FR-OPS-003` | M3/M4 | `NOT_STARTED` | — |
| `ZV-FR-OPS-004` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-FR-OPS-005` | M3/M4 | `NOT_STARTED` | — |

### 4.15 Schema 与备份恢复

PRD 来源：[第 8.15 节](PRD.md#815-schema-与备份恢复)

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-FR-SCHEMA-001` | M2 | `IN_PROGRESS` | [`SCHEMA.md` §11](SCHEMA.md#11-migration失败回滚与发布) |
| `ZV-FR-SCHEMA-002` | M2/M3 | `IN_PROGRESS` | [`SCHEMA.md` §10.2](SCHEMA.md#102-初始化判定) |
| `ZV-FR-SCHEMA-003` | M2 | `IN_PROGRESS` | [`SCHEMA.md` §11](SCHEMA.md#11-migration失败回滚与发布) |
| `ZV-FR-BACKUP-001` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §12](SCHEMA.md#12-备份与受控恢复格式) |
| `ZV-FR-BACKUP-002` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §12](SCHEMA.md#12-备份与受控恢复格式) |
| `ZV-FR-BACKUP-003` | M2/M3/M4 | `IN_PROGRESS` | [`SCHEMA.md` §12](SCHEMA.md#12-备份与受控恢复格式) |
| `ZV-FR-SCHEMA-004` | M2/M3 | `IN_PROGRESS` | [`SCHEMA.md` §10](SCHEMA.md#10-初始数据与空库初始化)、[`SCHEMA.md` §14.2](SCHEMA.md#142-初始化与-migration) |

## 5. P0 非功能需求追踪

PRD 来源：[第 11 节](PRD.md#11-非功能需求)。这些需求全部属于首版横向门禁。

| 需求 ID | 计划里程碑 | 实现状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-NFR-DATA-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §2](LIFECYCLE_DESIGN.md#2-全局不变量) |
| `ZV-NFR-CRASH-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §6](LIFECYCLE_DESIGN.md#6-崩溃恢复矩阵) |
| `ZV-NFR-SAFE-001` | M1/M3/M4/M7 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.9](LIFECYCLE_DESIGN.md#59-zone-gc-与-reset) |
| `ZV-NFR-PERF-001` | M3/M5 | `NOT_STARTED` | — |
| `ZV-NFR-PERF-002` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-NFR-PERF-003` | M3/M5 | `NOT_STARTED` | — |
| `ZV-NFR-SEC-001` | M3/M4 | `NOT_STARTED` | — |
| `ZV-NFR-SEC-002` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-NFR-SEC-003` | M3/M4/M5 | `NOT_STARTED` | — |
| `ZV-NFR-BACKEND-001` | M1/M3/M5 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §3](LIFECYCLE_DESIGN.md#3-模型与所有权) |
| `ZV-NFR-OPS-001` | M3/M4 | `NOT_STARTED` | — |
| `ZV-NFR-OPS-002` | M3 | `NOT_STARTED` | — |
| `ZV-NFR-DB-001` | M1/M2/M3 | `IN_PROGRESS` | [`LIFECYCLE_DESIGN.md` §5.1](LIFECYCLE_DESIGN.md#51-通用规则) |
| `ZV-NFR-TEST-001` | M2/M3/M4/M5 | `IN_PROGRESS` | [`SCHEMA.md` §14](SCHEMA.md#14-一致性与故障验证矩阵) |
| `ZV-NFR-ARCH-001` | M4/M5 | `NOT_STARTED` | — |
| `ZV-NFR-ARCH-002` | M3/M4/M5 | `NOT_STARTED` | — |

## 6. P0 产品验收追踪

验收正文以 [PRD 第 14.1 节](PRD.md#141-p0-产品验收)为准。本节为其中 26 条验收标准分配稳定追踪
编号；编号顺序与 PRD 列表顺序一致，不改变产品语义。

| 验收 ID | 主要关联需求 | 状态 | 验证证据 |
| :--- | :--- | :--- | :--- |
| `ZV-AC-P0-001` | `ZV-FR-UPLOAD-002`、`ZV-FR-UPLOAD-003`、`ZV-FR-ENTRY-006` | `NOT_STARTED` | — |
| `ZV-AC-P0-002` | `ZV-FR-CONTENT-001`、`ZV-FR-CONTENT-002`、`ZV-FR-QUOTA-001` | `NOT_STARTED` | — |
| `ZV-AC-P0-003` | `ZV-FR-UPLOAD-006`、`ZV-FR-DELETE-002`、`ZV-FR-GC-001` | `NOT_STARTED` | — |
| `ZV-AC-P0-004` | `ZV-FR-UPLOAD-002`、`ZV-FR-UPLOAD-003`、`ZV-FR-UPLOAD-004`、`ZV-FR-REC-001`、`ZV-FR-REC-002`、`ZV-FR-REC-003`、`ZV-NFR-CRASH-001` | `NOT_STARTED` | — |
| `ZV-AC-P0-005` | `ZV-FR-ENTRY-004`、`ZV-FR-ENTRY-005`、`ZV-FR-ENTRY-012` | `NOT_STARTED` | — |
| `ZV-AC-P0-006` | `ZV-FR-READ-001`、`ZV-FR-READ-004`、`ZV-FR-MEDIA-001`、`ZV-FR-HMSMR-004` | `NOT_STARTED` | — |
| `ZV-AC-P0-007` | `ZV-FR-DELETE-002`、`ZV-FR-GC-002`、`ZV-FR-GC-003`、`ZV-FR-GC-004`、`ZV-FR-GC-005` | `NOT_STARTED` | — |
| `ZV-AC-P0-008` | `ZV-FR-LEASE-002`、`ZV-FR-DEV-003`、`ZV-FR-GC-005` | `NOT_STARTED` | — |
| `ZV-AC-P0-009` | `ZV-FR-TARGET-001`、`ZV-FR-TARGET-002`、`ZV-FR-TARGET-006`、`ZV-FR-DEV-002` | `NOT_STARTED` | — |
| `ZV-AC-P0-010` | `ZV-FR-ID-001`、`ZV-FR-ID-002`、`ZV-FR-ID-003`、`ZV-FR-ADMIN-001`、`ZV-FR-ADMIN-002` | `NOT_STARTED` | — |
| `ZV-AC-P0-011` | `ZV-FR-SCHEMA-001`、`ZV-FR-SCHEMA-002`、`ZV-FR-SCHEMA-003`、`ZV-FR-SCHEMA-004` | `NOT_STARTED` | — |
| `ZV-AC-P0-012` | `ZV-FR-ENTRY-001`、`ZV-FR-ENTRY-004`、`ZV-FR-ENTRY-008`、`ZV-FR-ENTRY-011` | `NOT_STARTED` | — |
| `ZV-AC-P0-013` | `ZV-FR-READ-004`、`ZV-FR-READ-005`、`ZV-FR-UPLOAD-006`、`ZV-FR-ENTRY-012` | `NOT_STARTED` | — |
| `ZV-AC-P0-014` | `ZV-FR-UPLOAD-008`、`ZV-FR-QUOTA-003`、`ZV-NFR-PERF-003` | `NOT_STARTED` | — |
| `ZV-AC-P0-015` | `ZV-FR-ID-005`、`ZV-FR-ID-009` | `NOT_STARTED` | — |
| `ZV-AC-P0-016` | `ZV-FR-UI-001`、`ZV-FR-PROTO-001`、`ZV-FR-PROTO-002`、`ZV-FR-PROTO-005` | `NOT_STARTED` | — |
| `ZV-AC-P0-017` | `ZV-FR-OPS-001`、`ZV-FR-OPS-002`、`ZV-NFR-SEC-003` | `NOT_STARTED` | — |
| `ZV-AC-P0-018` | `ZV-FR-BACKUP-001`、`ZV-FR-BACKUP-002`、`ZV-FR-BACKUP-003`、`ZV-FR-ADMIN-006` | `NOT_STARTED` | — |
| `ZV-AC-P0-019` | `ZV-FR-UI-001`、`ZV-FR-ADMIN-001`、`ZV-NFR-ARCH-001`、`ZV-NFR-ARCH-002` | `NOT_STARTED` | — |
| `ZV-AC-P0-020` | `ZV-FR-AUDIT-001`、`ZV-FR-AUDIT-004`、`ZV-FR-OPS-004` | `NOT_STARTED` | — |
| `ZV-AC-P0-021` | `ZV-FR-JOB-001`、`ZV-FR-JOB-002`、`ZV-FR-LEASE-001`、`ZV-FR-LEASE-002` | `NOT_STARTED` | — |
| `ZV-AC-P0-022` | `ZV-FR-ID-007`、`ZV-NFR-SEC-001` | `NOT_STARTED` | — |
| `ZV-AC-P0-023` | `ZV-FR-PROTO-010`、`ZV-FR-UI-001` | `NOT_STARTED` | — |
| `ZV-AC-P0-024` | `ZV-FR-PLACE-002`、`ZV-FR-VERIFY-002` | `NOT_STARTED` | — |
| `ZV-AC-P0-025` | `ZV-FR-ID-004`、`ZV-FR-ID-010`、`ZV-FR-ID-011`、`ZV-FR-OPS-002` | `NOT_STARTED` | — |
| `ZV-AC-P0-026` | `ZV-FR-DELETE-003`、`ZV-FR-JOB-001`、`ZV-FR-JOB-002`、`ZV-FR-QUOTA-001` | `NOT_STARTED` | — |

## 7. 延期与待评审项

### 7.1 不属于 P0 基线的功能需求

以下 P1 需求保留在 PRD 中，但不计入本文件的 P0 完成度：

| 需求 ID | 原因 |
| :--- | :--- |
| `ZV-FR-TARGET-004` | 多 ACTIVE Target 调度属于 M6。 |
| `ZV-FR-TARGET-005` | Target Drain 与跨目标搬迁属于 M6。 |
| `ZV-FR-DRAIN-001` | Drain 状态机与运营能力属于 M6。 |
| `ZV-FR-QUOTA-004` | Usage 重建属于 M6 增强能力。 |

### 7.2 M1/M2 内部决策

下列内部表示不改变已批准的产品行为，已完成评审；M2 仍须验证对应 DDL、性能和故障路径：

| 决策 ID | 决策点 | 当前状态 | 批准证据与 M2 验证入口 |
| :--- | :--- | :--- | :--- |
| `ZV-D-006` | 是否持久化 Zone 状态缓存 | `VERIFIED` | 批准持久化非权威 Zone observation；[`PRD.md` §10.6](PRD.md#106-zone-observation)；[`LIFECYCLE_DESIGN.md` §10.1](LIFECYCLE_DESIGN.md#101-zv-d-006zone-状态缓存) |
| `ZV-D-008` | 当前 Placement generation 的数据库表示 | `VERIFIED` | 批准 `ContentObject.active_placement_id`；[`PRD.md` `ZV-FR-PLACE-003`](PRD.md#88-placement-与-hm-smr-extent)；[`LIFECYCLE_DESIGN.md` §10.2](LIFECYCLE_DESIGN.md#102-zv-d-008当前-placement-generation-表示) |

## 8. 变更与完成规则

1. 每个实现分支必须列出所覆盖的需求 ID，并只更新有实际证据的状态。
2. HTTP API 需求进入实现前必须建立或同步 `docs/HTTP_API.md`。
3. Schema 需求必须在隔离临时 MySQL 上验证，且不得用开发数据库或生产数据库代替。
4. React 页面只有在真实 Go Handler、授权和错误状态测试存在时才能标记为 `IMPLEMENTED`。
5. 涉及 HM-SMR/ZBD 的自动化测试使用合成标识和临时目录；M7 真实硬件验收必须另行逐命令批准。
6. 一个里程碑只有在其全部必需需求为 `VERIFIED`、退出条件有证据且无未处理阻塞时才能完成。
7. PRD 与本文件不一致时停止实现：先明确差异，更新并批准产品基线，再继续开发。
