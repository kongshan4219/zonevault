# ZoneVault 产品需求文档（PRD）

版本：1.0-draft

状态：草案，待产品与架构评审

最后更新：2026-08-24

## 0. 文档定位

本文档定义 **ZoneVault** 的产品目标、功能边界、核心流程、安全不变量和验收
标准。项目从空白 Schema 和新代码基开始实现。

本文档是新项目的产品需求来源。详细 DDL、Go 包结构、React 组件树和 HTTP 字段将在 PRD
批准后分别进入 Schema、API 和工程设计。本文档不能单独作为操作真实设备或生产数据的授权。

### 0.1 技术基线

| 层次 | 选型 | 产品约束 |
| :--- | :--- | :--- |
| Web UI | React + TypeScript | 同源管理界面，由 Go 服务嵌入和提供静态资源 |
| 后端 | Go | 负责 HTTP API、认证授权、设备管理、Zone I/O、恢复、GC 和后台作业 |
| 元数据 | MySQL 8.4 | 作为身份、逻辑文件、物理放置、作业和审计的权威数据源 |
| 存储介质 | Linux HM-SMR/ZBD + zonefs | 以对齐顺序写、稳定设备身份和可恢复状态机保护数据 |
| 交付形式 | 单一 Go 可执行文件 | 内嵌 React 产物，本地优先部署，运行配置集中管理 |

### 0.2 产品边界

- Web UI 是日常使用和管理入口。
- HTTP 文件 API 是核心数据访问接口；WebDAV 和 S3 为可选协议端点。
- MySQL 只保存元数据，文件字节写入受管理的存储目标。
- 高风险设备操作始终要求精确目标、明确确认、租约、Fence 和审计。
- 页面、组件或数据表的存在不代表功能完成；每项功能必须由可调用 API 和自动化测试验证。

## 1. 执行摘要

**ZoneVault** 是运行在 Linux 上、面向 Host-Managed SMR/ZBD 大容量归档场景的本地
Content Storage System。它通过同源内嵌 Web UI 提供文件空间和管理控制台，管理用户、逻辑文件、
存储目标、数据校验、恢复和空间回收，并提供 HTTP 文件 API 以及可选的 WebDAV 和 S3 常用子集。

项目使用以下分层产品模型：

```text
Protocol
  ↓
Namespace / Entry
  ↓
ContentObject
  ↓
ContentPlacement
  ↓
StorageTarget
  ↓
Backend-specific Extent
  ↓
Physical Media
```

其中：

- Entry 回答“这份数据叫什么、属于哪里”。
- ContentObject 回答“这份不可变二进制数据是什么”。
- ContentPlacement 回答“当前有效物理副本在哪里”。
- Storage Backend 回答“如何在具体介质上读、写、校验和回收”。

这个边界使文件覆盖、去重、多存储目标、设备内数据搬迁、崩溃恢复和未来后端扩展可以在不污染
协议与逻辑目录模型的前提下实现。

## 2. 背景与问题

### 2.1 产品价值

本项目要为用户提供以下核心价值：

- 发现、注册和管理 HM-SMR/ZBD 设备。
- 在 zonefs 上执行对齐的顺序写入和按逻辑长度读取。
- 管理目录、文件、校验散列和异常状态。
- 处理未完成写入、恢复、GC、SMART 和操作日志。
- 使用 MySQL 保存运行时元数据，并提供可选 S3/WebDAV 访问。
- 通过单一 Web UI 暴露高风险操作及明确确认流程。
- 通过条件请求、Range、内容散列和逻辑长度保护文件读取与并发修改。
- 通过独立 Admin/User 身份、RBAC、审计、健康探针和维护任务保护运营边界。

### 2.2 要解决的问题

产品设计必须解决以下问题：

1. 使文件路径、协议对象和物理 Zone 位置能够独立演进。
2. 防止通用领域模型暴露 `zone_no`、`offset` 或设备路径，为其他存储后端保留扩展边界。
3. 将去重、空间分配、数据库意图、写盘、校验和索引提交拆成可持久状态，使任意崩溃点都可恢复。
4. 明确逻辑删除、内容引用和物理回收边界，隔离用户操作与破坏性设备操作。
5. 为多个存储目标、设备 Drain、跨目标搬迁和未来多副本建立稳定产品模型。
6. 让各协议共用统一逻辑记录，避免同一内容出现多个权威索引。

## 3. 产品定位

### 3.1 产品陈述

面向需要使用 HM-SMR/ZBD 保存大文件归档、又需要可靠目录管理、校验、恢复和空间整理的
个人或小型运维团队，**ZoneVault** 提供一个本地优先、Web 管理、数据库索引的内容存储
系统。它将用户可见名称与底层物理位置分离，从而在设备和数据风险可控的前提下支持长期
演进。

### 3.2 目标

| 编号 | 目标 |
| :--- | :--- |
| `ZV-G-001` | 建立 Entry、Content、Placement、StorageTarget 和 Backend Extent 的稳定边界。 |
| `ZV-G-002` | 保证写入在任意进程崩溃或主机断电点都可诊断、可恢复，且半成品不可见。 |
| `ZV-G-003` | 支持内容级去重，同时保持用户逻辑配额与实际物理占用分离。 |
| `ZV-G-004` | 支持多个 Storage Target 同时工作，以及可控的 Drain 和跨目标搬迁。 |
| `ZV-G-005` | 让 HTTP、WebDAV、S3 和 Web UI 复用同一逻辑内容模型。 |
| `ZV-G-006` | 保持单一 Web 管理入口、明确危险操作和真实设备保护边界。 |
| `ZV-G-007` | 使 HM-SMR/zonefs 成为可替换后端，而不是业务层永久依赖。 |
| `ZV-G-008` | 用可测试契约覆盖安全、协议、媒体、维护和可观测能力，防止未实现功能进入生产界面。 |

### 3.3 非目标

首发版本不承诺：

- 通用 POSIX 文件系统或透明挂载文件系统。
- 通用 NAS、分布式对象 存储或跨地域集群。
- 完整实现 AWS S3 标准及其全部一致性、策略和生命周期能力。
- 首发提供多副本、纠删码或跨节点高可用。
- 首发支持 Btrfs Zoned；只要求架构不阻止后续增加该后端。
- 自动操作未知真实设备、自动格式化、无确认恢复或无确认 GC。
- 通过 CLI 提供设备、文件、恢复、GC 或数据库维护工作流。
- 用数据库状态替代对真实介质状态的检查。
- 文件用户自助注册、忘记密码、公开分享链接、回收站或 Admin 模拟文件用户。
- multipart HTTP Range；首发只承诺单段字节范围。
- 自动创建 MySQL 数据库或跨版本滚动升级。
- 用前端占位、Mock、Entity 或数据库表宣称不存在生产 Handler 的能力。

## 4. 用户与角色

| 角色 | 主要目标 | 主要权限边界 |
| :--- | :--- | :--- |
| 系统管理员 | 配置系统、管理身份、注册设备、执行恢复和 GC、查看审计 | 独立 Admin 身份域和 RBAC |
| 存储用户 | 上传、浏览、读取、校验、移动和删除自己的逻辑数据 | User 身份、Namespace 授权和逻辑配额 |
| 审计员 | 查看状态、作业和审计记录，不执行写入或维护 | 只读 Admin 角色 |
| 协议客户端 | 通过 HTTP、WebDAV 或 S3 子集访问获授权数据 | 独立协议凭据或存储用户凭据，不获得管理权限 |
| 后端维护任务 | 校验、恢复、Placement 搬迁、Drain、Scrub 和 GC | Lease、Fence Token、作业租约和最小后端权限 |
| 监控系统 | 读取最小健康状态和低基数指标 | 匿名 liveness/readiness；Prometheus 使用独立高熵凭据 |

建议内置 Admin 角色：

- `SUPER_ADMIN`：身份、配置、设备和数据维护的完整权限。
- `OPERATOR`：日常设备、作业和数据维护权限，不管理最高权限身份。
- `AUDITOR`：只读查看状态、日志和审计。

## 5. 核心概念

| 概念 | 产品定义 | 禁止承载的信息 |
| :--- | :--- | :--- |
| User | 拥有逻辑空间、配额和协议凭据的存储主体 | Admin 会话、物理设备位置 |
| AdminSession | 可轮换、可撤销且数据库只保存 token 哈希的管理会话 | 明文 access/refresh token |
| Namespace | 独立逻辑空间，例如默认文件空间或 S3 Bucket | Zone、offset、设备路径 |
| Entry | Namespace 内的目录、文件或对象名称 | Zone、offset、当前设备路径 |
| UploadSession | 一次有配额预占、接收进度和失败清理责任的上传事务 | 用户最终路径之外的永久命名语义 |
| ContentObject | 由 SHA-256 和逻辑大小标识的不可变二进制内容 | 文件名、路径、Bucket、协议 Key |
| ContentPlacement | Content 某一代、某一副本的物理放置记录 | HTTP 路径、文件名、协议 Key |
| StorageTarget | 可被调度、读取、Drain 或停用的通用存储目标 | 特定后端私有 Extent 结构 |
| HMSMR Extent | Placement 在 HM-SMR 上的一段物理位置 | 用户、路径、协议权限 |
| Job | 可租约执行、重试、审计的后台维护工作 | 明文密钥或完整用户文件内容 |
| Lease | 对共享运行时职责或危险操作的时限所有权 | 永久锁定或无 Fence 的破坏性权限 |

### 5.1 推荐的 Namespace 产品语义

本 PRD 推荐保留 Namespace：

- 每个存储用户至少有一个默认 `FILESPACE`。
- 每个 S3 Bucket 是一个独立 `S3_BUCKET` Namespace，因此空 Bucket 可以存在。
- Web UI 和 HTTP 可以浏览用户有权访问的 Namespace。
- WebDAV 挂载映射到一个明确的 Namespace。
- S3 对象 Key 映射为对应 Bucket Namespace 中的 Entry。
- 不同 Namespace 可以引用同一个 ContentObject，不复制物理内容。
- 每个 ACTIVE Entry 都计入所属用户的逻辑配额；去重只减少物理占用。

该语义在批准前仍是提案。如果最终选择“每个用户只有一棵统一树”，则应移除 Namespace
需求，并在 Schema 设计前重新确认 S3 Bucket、空 Bucket、权限和生命周期的表达方式。

## 6. 产品原则与不变量

1. ContentObject 一旦创建，其 SHA-256 和逻辑大小永不修改。
2. 文件覆盖创建新的 ContentObject 或复用已有 ContentObject，再原子切换 Entry 引用。
3. Entry 不包含任何后端私有物理位置。
4. ContentObject 不包含路径、文件名、Bucket 或协议 Key。
5. Placement 不包含用户可见路径或协议语义。
6. 后端私有字段只存在于对应后端模型中。
7. 触及目标介质前必须持久化 UploadSession、provisional Placement 或等价写入意图及后端计划。
8. 只有校验通过的 LIVE Placement 才能使 ContentObject 变为 AVAILABLE。
9. 只有引用 AVAILABLE ContentObject 的 ACTIVE Entry 才能作为正常文件或对象对外可见。
10. 删除 Entry 不直接回收介质；最后一个有效引用消失后才进入 Content GC。
11. 业务数据默认软删除，不使用业务级级联物理删除。
12. 设备永久身份不得依赖 `/dev/sdX` 或当前挂载路径。
13. 危险设备操作必须同时具备设备锁、有效 Lease 和 Fence Token。
14. 数据库事务不能证明物理写入成功，物理写入成功也不能绕过数据库提交。
15. 协议层只解释协议语义，不选择 Zone、Extent 或设备写入策略。

## 7. 范围与优先级

| 优先级 | 范围 | 发布含义 |
| :---: | :--- | :--- |
| P0 | React Web UI、Go 后端、核心模型、单副本 HM-SMR 后端、文件 HTTP、S3/WebDAV 协议子集、写入/读取/校验、Job 化恢复与 GC、配额、身份、安全、审计和探针 | 项目首个可交付版本的最低条件 |
| P1 | 多个 ACTIVE Target、调度、Drain、跨目标搬迁、Scrub、用量重建和增强可观测性 | 可长期运营的增强条件 |
| P2 | Btrfs Zoned 后端、多副本、Scrub 策略增强、Namespace 高级策略 | 后续版本，不阻塞首发 |

## 8. 功能需求

### 8.1 管理入口、CLI 与配置

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-UI-001` | 同源内嵌 Web UI 是唯一日常管理入口，明确分为文件空间和管理控制台，覆盖文件、Namespace、用户、设备、作业、恢复、GC、状态和审计。 | P0 |
| `ZV-FR-CLI-001` | CLI 无参数时启动服务，只额外接受 `reset admin [password]`；不得增加设备或数据维护子命令。 | P0 |
| `ZV-FR-CONFIG-001` | 所有运行配置来自真实可执行文件目录中的 `config.json`；用户、Admin 密码和登录 token 不写入配置。 | P0 |
| `ZV-FR-CONFIG-002` | MySQL 是唯一运行时元数据库；配置不完整或数据库不可用时服务拒绝启动。 | P0 |
| `ZV-FR-UI-002` | 危险操作必须展示目标、影响、不可逆风险和确认要求；设备初始化保留精确路径二次确认。 | P0 |

### 8.2 身份、权限与会话

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-ID-001` | Admin 与存储用户使用独立身份域、独立凭据和独立授权模型，不能通过普通 User 权限获得 Admin 身份。 | P0 |
| `ZV-FR-ID-002` | Admin 支持角色和细粒度权限；系统必须保护最后一个可用 `SUPER_ADMIN`，避免永久锁死。 | P0 |
| `ZV-FR-ID-003` | 存储用户支持启用/禁用、读/写/删除等授权、Namespace 范围和逻辑配额。 | P0 |
| `ZV-FR-ID-004` | 密码只保存为带随机盐的抗暴力哈希；访问密钥只保存不可逆校验信息或受保护密文，不在响应和日志中泄露。 | P0 |
| `ZV-FR-ID-005` | Admin 使用短期 access token 和有绝对到期时间的 refresh token；数据库只保存哈希，刷新时一次性轮换，支持会话查询、单会话/全会话撤销、数量上限和 `auth_version` 失效。 | P0（待批准） |
| `ZV-FR-ID-006` | S3 Access Key 可独立启用、禁用和轮换；协议凭据不能调用 Admin 管理接口。 | P0 |
| `ZV-FR-ID-007` | HTTP 文件 API 使用无状态 Basic 认证；停用用户不得认证，浏览器中的文件凭据只保存在当前页面内存，不写 Cookie、URL 或 Web Storage。 | P0 |
| `ZV-FR-ID-008` | 文件用户可查询自己的规范用户名、权限、配额和实时逻辑用量，并在验证当前密码后修改密码。 | P0 |
| `ZV-FR-ID-009` | Admin 与文件用户认证都使用通用失败响应；连续失败按账号和来源限速或锁定，不向客户端泄露账号是否存在。 | P0 |
| `ZV-FR-ID-010` | 首次引导令牌必须由外部注入、具有足够熵且只可创建首个 Super Admin；创建后可写入不可逆关闭标记。CLI `reset admin` 仍是本机固定 Admin 创建/恢复入口。 | P0（待批准） |
| `ZV-FR-ID-011` | 用户名规范为 3–64 位受限小写字符；新密码为 12–128 个字符且不超过所选密码哈希实现的安全字节上限。 | P0 |

### 8.3 Admin 管理

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-ADMIN-001` | Admin API 按系统、设备、内容、Zone、用户、任务、索引、审计和身份等细粒度权限授权；路由守卫与服务端同时检查。 | P0 |
| `ZV-FR-ADMIN-002` | 非 Super Admin 不得授予自己没有的权限或 Super Admin；内置角色不可修改，最后一个活动 Super Admin 不得停用或移除角色。 | P0 |
| `ZV-FR-ADMIN-003` | 有权 Admin 可分页查看 Content、Placement/Extent 和全部协议引用，并在引用、writer 和状态门禁允许时显式标记失败或删除。 | P0 |
| `ZV-FR-ADMIN-004` | 有权 Admin 可分页查看、人工隔离和解除 Quarantine；RESETTING 轮次不能由普通人工解除。 | P0 |
| `ZV-FR-ADMIN-005` | 有权 Admin 可管理文件用户、管理员、角色、会话与密码重置，响应和审计不得返回密码、哈希或完整 token。 | P0 |
| `ZV-FR-ADMIN-006` | 仅 Super Admin 可执行存储元数据重建；必须要求稳定设备身份、固定确认文本和原因，支持不写入的 Dry-run，且不得触碰介质字节。 | P0 |

### 8.4 Namespace 与 Entry

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-ENTRY-001` | Namespace 支持 `FILESPACE` 和 `S3_BUCKET`，具有唯一名称、所有者、状态和独立生命周期。 | P0（待决策） |
| `ZV-FR-ENTRY-002` | Entry 支持目录、文件和对象，维护父子关系、名称、规范 Key、类型、状态、内容引用和协议元数据。 | P0 |
| `ZV-FR-ENTRY-003` | 支持按目录浏览、ID 定位、搜索、新建目录、复制、移动、重命名和逻辑删除。 | P0 |
| `ZV-FR-ENTRY-004` | 同一 Namespace 内规范 Key 必须唯一；并发创建、移动和重命名不得产生两个 ACTIVE 冲突项。 | P0 |
| `ZV-FR-ENTRY-005` | 目录移动和重命名对用户表现为原子操作；完整路径是权威值还是索引缓存由 Schema 设计决定。 | P0 |
| `ZV-FR-ENTRY-006` | Entry 状态至少表达 ACTIVE 和 DELETED；不可用内容通过 Content/Placement 状态映射为稳定的用户可见异常状态。 | P0 |
| `ZV-FR-ENTRY-007` | HTTP 逻辑路径使用绝对规范路径，最长 2048 字符；单段最长 255 字符，拒绝空段、`.`、`..`、NUL 和控制字符，根路径只允许目录语义。 | P0 |
| `ZV-FR-ENTRY-008` | 目录列表只返回直接子节点，使用稳定 keyset 游标分页；页大小和最大页大小由服务端限制并通过契约公开。 | P0 |
| `ZV-FR-ENTRY-009` | 目录创建对已存在目录幂等并可创建缺失父目录；根目录受保护，移动不得把目录放入自身子树。 | P0 |
| `ZV-FR-ENTRY-010` | 支持搜索、目录统计和逻辑复制，并遵循 Namespace、用户和分页边界。 | P0 |
| `ZV-FR-ENTRY-011` | 文件查询、写锁、唯一约束和用量统计都绑定认证用户与 Namespace；不同用户的相同逻辑路径必须完全隔离。 | P0 |
| `ZV-FR-ENTRY-012` | 文件或目录移动在单一事务内完成；目标父目录必须存在，只允许文件覆盖文件，目录子树节点数受配置上限保护。 | P0 |

### 8.5 Content、上传与去重

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-CONTENT-001` | ContentObject 以 `(sha256, size_bytes)` 作为全局内容身份，并保持不可变。 | P0 |
| `ZV-FR-CONTENT-002` | 多个 Entry 可以引用同一个 AVAILABLE ContentObject；删除一个 Entry 不影响其他引用。 | P0 |
| `ZV-FR-UPLOAD-001` | 上传必须使用有界内存处理大文件，客户端数据流不需要重复发送，临时或 provisional 数据必须受容量限制并可清理。 | P0 |
| `ZV-FR-UPLOAD-002` | 触及目标介质前必须持久化 UploadSession、provisional Placement 或等价写入意图及后端计划；Content 身份可以在散列完成后再最终确定。 | P0 |
| `ZV-FR-UPLOAD-003` | 写入完成后必须从目标介质回读或执行等价强校验；校验成功前不得创建正常可见 Entry。 | P0 |
| `ZV-FR-UPLOAD-004` | 并发上传相同内容时只保留一个规范 ContentObject；失败竞争者的 provisional Placement 必须转为可回收状态。 | P0 |
| `ZV-FR-UPLOAD-005` | 用户声明 SHA-256 时，服务必须独立计算并拒绝不一致内容。 | P0 |
| `ZV-FR-UPLOAD-006` | 上传覆盖必须先获得可用新内容，再原子切换 Entry；失败时原文件版本保持可读。 | P0 |
| `ZV-FR-UPLOAD-007` | HTTP 文件上传使用原始请求体 PUT，而不是 multipart；新建与覆盖返回不同成功状态，并返回 ETag 与 SHA-256。 | P0 |
| `ZV-FR-UPLOAD-008` | 上传同时限制声明长度、实际读取长度、并发请求、实例临时文件总量、临时盘低水位和目标介质实时低水位；超限稳定返回 413、429 或 507。 | P0 |
| `ZV-FR-UPLOAD-009` | 服务提供动态限制接口，文件空间在上传前展示当前最大文件大小和可用配额，不使用硬编码文案。 | P0 |

### 8.6 读取、预览与校验

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-READ-001` | 支持完整流式读取、HTTP Range、下载和受限预览，读取结果严格裁剪到逻辑长度。 | P0 |
| `ZV-FR-READ-002` | 读取通过当前有效 Placement 定位数据；协议层不得直接拼装 Zone 或 Extent。 | P0 |
| `ZV-FR-READ-003` | Content 不可用、Placement 失败或校验损坏时返回稳定错误状态，不得静默返回不完整数据。 | P0 |
| `ZV-FR-VERIFY-001` | 支持文件、目录、Content 和 StorageTarget 范围的回读 SHA-256 校验，并记录结果与原因。 | P0 |
| `ZV-FR-VERIFY-002` | 校验失败可以标记内容或副本异常，但不得在无恢复计划时自动删除唯一副本。 | P0 |
| `ZV-FR-READ-004` | 文件 GET 支持单段 `bytes` Range，返回 200/206；非法或多段 Range 返回带完整长度的 416。HEAD 只返回元数据，不打开内容流。 | P0 |
| `ZV-FR-READ-005` | GET/HEAD 支持 `If-Match` 与 `If-None-Match`；PUT、DELETE、移动和覆盖使用同一强实体标签语义，前置条件失败返回 412。 | P0 |
| `ZV-FR-READ-006` | 文件响应返回 Content-Length、ETag、SHA-256 和 Accept-Ranges；错误使用稳定 `code/message/path` 信封且不暴露 SQL、栈或宿主机设备路径。 | P0 |
| `ZV-FR-MEDIA-001` | Web UI 支持受限文本、图片/GIF、PDF、音视频内联预览和图片缩略图；类型、字节/行数上限与不支持提示由稳定契约定义。 | P0 |
| `ZV-FR-MEDIA-002` | 完整浏览器下载必须直接流式写入用户选择的文件；优先使用 File System Access API，并为不支持的浏览器提供不会整文件驻留内存的明确兼容方案或非能力提示。 | P0 |

### 8.7 StorageTarget 与设备

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-TARGET-001` | StorageTarget 使用稳定 `target_uuid`；HM-SMR 设备优先以 WWN 建立永久身份，无 WWN 时使用经验证的稳定组合。 | P0 |
| `ZV-FR-TARGET-002` | `/dev/sdX` 和挂载点只作为当前运行时路径，路径变化不得创建新的永久设备身份。 | P0 |
| `ZV-FR-TARGET-003` | 支持 ACTIVE、DRAINING、DISABLED 和 REMOVED 状态，并按状态限制读写和调度。 | P0 |
| `ZV-FR-TARGET-004` | 系统支持多个 ACTIVE Target；调度器只向满足容量、健康、状态和后端约束的目标写入。 | P1 |
| `ZV-FR-TARGET-005` | DRAINING Target 可读但不接受新写；系统可搬迁其 LIVE Placement 并报告剩余数据。 | P1 |
| `ZV-FR-TARGET-006` | Target 激活和服务 readiness 必须实时核验 Host-Managed 类型、稳定身份、Zone 几何、挂载来源、zonefs 和服务身份可写的业务 Zone。 | P0 |
| `ZV-FR-TARGET-007` | REMOVED 是终态；有 LIVE/WRITING Placement、运行中 Job 或永久历史约束时，禁止不安全移除或修改稳定身份。 | P0 |
| `ZV-FR-DEV-001` | 支持只读扫描、注册、注销、几何信息、Zone 信息、挂载检查和 SMART 降级展示。 | P0 |
| `ZV-FR-DEV-002` | 初始化必须精确匹配确认路径，并清楚展示会卸载、Reset、擦除签名和重建 zonefs 的影响。 | P0 |
| `ZV-FR-DEV-003` | 同一设备的读取取得共享租约，写入、初始化、Reset 和物理回收取得排他租约；进程内协调与跨进程文件锁共同防止危险交错。 | P0 |
| `ZV-FR-DEV-004` | 可写容量从实时 zonefs 写指针保守计算，排除保留、隔离、非零受保护 Zone 和无法对齐利用的尾部，不以登记总容量代替。 | P0 |

### 8.8 Placement 与 HM-SMR Extent

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-PLACE-001` | Placement 至少支持 PLANNED、WRITING、LIVE、FAILED、GARBAGE 和 RECLAIMED 状态。 | P0 |
| `ZV-FR-PLACE-002` | 每个 Placement 记录 generation、target、物理大小、写入所有权和租约时间；首发只要求 `replica_no=0`。 | P0 |
| `ZV-FR-PLACE-003` | 当前有效 generation 的切换必须原子完成；数据库使用 active pointer、current flag 或其他表示由 Schema 设计决定。 | P0 |
| `ZV-FR-HMSMR-001` | HM-SMR Extent 记录有序的 Zone 类型、Zone 编号、offset、物理长度和逻辑长度。 | P0 |
| `ZV-FR-HMSMR-002` | Extent 计划必须在写盘前持久化；未完成写入占用的区域不得重新分配。 | P0 |
| `ZV-FR-HMSMR-003` | 暂时不可分配的 Zone 进入 Quarantine，保留每次事故历史，并支持 QUARANTINED、RESETTING、RESOLVED。 | P0 |
| `ZV-FR-HMSMR-004` | 打开读取前验证 Extent 集合按序恰好覆盖逻辑长度、物理范围合法且不重叠；校验失败时拒绝读取。 | P0 |
| `ZV-FR-HMSMR-005` | 写入只分配非零 Sequential Zone，排除保留和 Quarantine Zone；物理 offset/长度按 4096 字节对齐，摘要只覆盖逻辑字节。 | P0 |

### 8.9 删除、GC、Placement 搬迁与 Drain

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-DELETE-001` | 用户删除只把 Entry 标记为 DELETED，并原子更新逻辑用量。 | P0 |
| `ZV-FR-DELETE-002` | Content 仍被任一 ACTIVE Entry 引用时不得进入物理回收。 | P0 |
| `ZV-FR-GC-001` | 最后一个引用消失后，Content 转为 DELETED，LIVE Placement 转为 GARBAGE，随后由后台 GC 回收。 | P0 |
| `ZV-FR-GC-002` | HM-SMR GC 按 Zone 评估碎片，只搬迁满足策略的受害 Zone 内容，并在切换前后校验内容。 | P0 |
| `ZV-FR-GC-003` | Dry-run 使用与正式 GC 相同的候选规则，但不得修改 Entry、Content、Placement、Extent 或设备。 | P0 |
| `ZV-FR-GC-004` | 新 Placement LIVE 并原子切换当前 generation 后，旧 Placement 才能成为 GARBAGE。 | P0 |
| `ZV-FR-GC-005` | 物理 Reset 只处理完整、非零 Sequential Zone；Zone 内不得存在 LIVE/WRITING Extent，设备不得有活动写入；Reset 前持久化 RESETTING 并再次校验任务 Lease 与 Fence。 | P0 |
| `ZV-FR-DRAIN-001` | Drain 复用 Placement 搬迁状态机，支持进度、重试、取消边界和失败后继续读取旧副本。 | P1 |

### 8.10 恢复、作业与运行时租约

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-REC-001` | 启动或人工触发恢复时识别超时 PLANNED/WRITING Placement，并依据持久化 Extent 计划决定继续、失败、隔离或回收。 | P0 |
| `ZV-FR-REC-002` | 恢复不得把未知物理区域直接重新分配；无法证明安全时必须进入 Quarantine。 | P0 |
| `ZV-FR-REC-003` | 恢复只接管 writer Lease 已过期的写入；活动 writer 不得被抢占。回读散列匹配后按引用状态发布或退休，不匹配则失败并隔离已知 Zone。 | P0 |
| `ZV-FR-JOB-001` | 恢复、校验、回收、Scrub、Drain、Usage 重建和元数据 Reconcile 统一为可租约后台 Job；P0 至少实现恢复和 Zone 回收。 | P0 |
| `ZV-FR-JOB-002` | Job 支持 PENDING、RUNNING、SUCCEEDED、FAILED 和 CANCELLED，记录尝试次数、进度和脱敏错误；失败任务只有满足状态与 Fence 条件时才可重开。 | P0 |
| `ZV-FR-LEASE-001` | 写入调度、GC、设备维护、Schema 维护和作业调度使用独立 lease key。 | P0 |
| `ZV-FR-LEASE-002` | 每次重新取得 Lease 都递增 Fence Token；后端执行破坏性动作前必须验证最新 Token。 | P0 |

### 8.11 配额与用量

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-QUOTA-001` | 用户逻辑用量等于其 ACTIVE 文件/对象 Entry 的逻辑大小之和，内容去重不降低逻辑用量。 | P0 |
| `ZV-FR-QUOTA-002` | 物理用量按 Placement/Backend 实际占用独立统计，不归入用户逻辑配额。 | P0 |
| `ZV-FR-QUOTA-003` | 并发上传使用逻辑字节和 Entry 数量预占，提交或失败时原子结算，避免超额竞争。 | P0 |
| `ZV-FR-QUOTA-004` | Usage 可由后台 Job 从权威 Entry 重建，并检测计数漂移。 | P1 |

### 8.12 HTTP、WebDAV 与 S3

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-PROTO-001` | Web UI、HTTP、WebDAV 和 S3 通过统一 Entry/Content 服务访问数据，不直接调用后端分配器或原始 I/O。 | P0 |
| `ZV-FR-PROTO-002` | 不同协议看到同一 Entry 时必须得到一致内容、大小、散列和可用状态。 | P0 |
| `ZV-FR-PROTO-003` | S3 只承诺经 PRD 与 API 文档列出的常用子集，不扩大为完整 S3 服务。 | P0 |
| `ZV-FR-PROTO-004` | 协议端点使用独立监听和明确认证；管理接口与协议数据访问权限完全隔离。 | P0 |
| `ZV-FR-PROTO-005` | HTTP、WebDAV 和 S3 创建的逻辑对象使用统一 Content 引用，协议间共享内容时不复制物理数据。 | P0 |
| `ZV-FR-PROTO-006` | S3 协议子集包括 SigV4、列 Bucket、Head/Location、按 prefix/delimiter/continuation 列对象、Put/Get/Head/Delete/Copy、单 Range 以及 Multipart 创建、上传 Part、列 Part、完成和中止。 | P0 |
| `ZV-FR-PROTO-007` | S3 明确不支持未列出的完整 AWS 能力；未知长度和 SigV4 streaming-chunk 上传在未实现前返回稳定 NotImplemented/LengthRequired，而不是错误接收。 | P0 |
| `ZV-FR-PROTO-008` | WebDAV 协议子集包括目录列举、MKCOL、PUT、GET/HEAD、DELETE、COPY/MOVE 和 ETag；跨 StorageTarget Move 必须拒绝或转为显式异步复制。 | P0 |
| `ZV-FR-PROTO-009` | Admin 可只读查询 HTTP、S3 Bucket/Object 和 WebDAV Entry/映射；查询能力不得绕过协议启用状态创建写入口。 | P0 |

### 8.13 审计

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-AUDIT-001` | Admin 身份、权限、配置、设备、恢复、GC、Drain 和数据库维护操作写入独立审计记录。 | P0 |
| `ZV-FR-AUDIT-002` | 用户认证、上传、移动、删除、读取失败、校验和协议操作记录带 request ID 的有限审计信息；移动同时记录源与目标。 | P0 |
| `ZV-FR-AUDIT-003` | 日志不得包含密码、Secret Key、完整 token、MySQL 密码、完整用户文件内容或不必要私有路径。 | P0 |
| `ZV-FR-AUDIT-004` | Admin 账号、角色、文件用户、设备和其他管理写操作要求 1–512 字符真实原因；操作者由认证主体推导，客户端头不能覆盖。 | P0 |
| `ZV-FR-AUDIT-005` | Admin 审计和文件用户审计分别分页筛选；支持主体、动作、目标、结果、request ID 和时间范围等必要条件。 | P0 |
| `ZV-FR-OBS-001` | Web UI 展示逻辑用量、物理用量、Target 容量、Placement 状态、Quarantine、作业进度、SMART 和错误摘要。 | P0 |

### 8.14 运行时与可观测性

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-OPS-001` | 服务启动必须取得数据库实例租约；续租失败后立即拒绝新 API 请求并保持失败关闭，直到人工重启。 | P0 |
| `ZV-FR-OPS-002` | liveness 只表达进程生命；readiness 聚合 Schema、实例/职责 Lease、Super Admin、Target 实时核验、上传临时盘和必要后台组件。 | P0 |
| `ZV-FR-OPS-003` | 只公开最小 health 与 Prometheus；health 匿名但不泄露详情，Prometheus 使用独立高熵 Bearer Token。 | P0 |
| `ZV-FR-OPS-004` | 每个请求生成或验证有界 request ID，并进入结构化日志、审计和低基数指标；不得记录凭据、SQL、栈或不必要宿主机路径。 | P0 |
| `ZV-FR-OPS-005` | CORS 默认关闭；开发模式只允许显式 loopback origin，不允许通配符、外部主机或凭据跨域。 | P0 |

### 8.15 Schema 与备份恢复

| 编号 | 需求 | 优先级 |
| :--- | :--- | :---: |
| `ZV-FR-SCHEMA-001` | 运行时数据库目标为 MySQL 8.4，所有 Schema 变化由有序、可审计、失败可回滚的 Migration 管理。 | P0 |
| `ZV-FR-SCHEMA-002` | 运维预先创建数据库；首次启动可在空数据库中创建完整 Schema 和 history，非空且不完整的 Schema 必须阻止 readiness。 | P0 |
| `ZV-FR-SCHEMA-003` | 每次 Schema 变更必须有明确版本、前置检查、失败回滚和发布记录；主服务不在未确认的启动阶段改写生产 Schema。 | P0 |
| `ZV-FR-BACKUP-001` | Super Admin 可导出带 zonevault Schema 标记、版本和固定表集的 MySQL SQL 备份；导出不包含运行配置、明文凭据或 token。 | P0 |
| `ZV-FR-BACKUP-002` | 受控导入只接受本版本导出器格式、明确请求上限和允许表集；SQL 数据经有界解析后使用固定参数化语句在单一事务内写入，不直接执行上传文本。 | P0 |
| `ZV-FR-BACKUP-003` | 导入任一记录、约束或提交失败时全部回滚；临时文件始终清理，响应与审计不包含 SQL 内容、密码或暂存路径。 | P0 |
| `ZV-FR-SCHEMA-004` | 新环境安装必须验证表、索引、外键、枚举约束、初始角色和 Schema 版本完整，再开放 readiness。 | P0 |

## 9. 核心用户流程

### 9.1 Admin 初始化与会话

```text
部署者完成本机监听、MySQL、TLS 边界和外部强引导令牌配置
  ↓
首次引导身份创建第一个 SUPER_ADMIN
  ↓
持久化 Bootstrap 已关闭状态
  ↓
Admin 使用密码登录
  ↓
签发只展示一次的 access / refresh token，数据库只保存哈希
  ↓
access 到期后 refresh 一次性轮换；注销、撤销或安全属性变化立即失效
```

本机拥有部署权限的操作者仍可通过 `reset admin [password]` 创建或恢复固定 `admin`，但该能力不能
演变为通用管理 CLI，也不能绕过数据库连接和密码安全门禁。

### 9.2 上传新内容

```text
认证与 Namespace 授权
  ↓
校验名称、配额和请求上限
  ↓
预占逻辑配额
  ↓
创建持久化 UploadSession
  ↓
选择接收策略
  ├── P0 临时 Spool：单次接收并计算散列；非重复时再持久化 Placement / Extent 计划并写目标
  └── 后续可选直写：先持久化 provisional Placement / Extent 计划，再边接收、边写入、边计算散列
  ↓
完成 SHA-256 + size，并收敛到规范 ContentObject
  ├── 已有 AVAILABLE Content：丢弃 Spool 或把 provisional Placement 标记 GARBAGE
  │     ↓
  │   原子创建 Entry 并结算配额
  └── 新 Content：确保写入计划已持久化并完成目标介质写入
        ↓
      回读校验 SHA-256 与逻辑长度
        ↓
      Placement.LIVE
        ↓
      Content.AVAILABLE
        ↓
      原子创建 Entry 并结算配额
```

任一步失败都必须释放配额预占，并把已经触及的物理区域保留为可恢复、可隔离或可 GC 的
明确状态。

### 9.3 上传重复内容

```text
完成 SHA-256 + size
  ↓
发现已有 AVAILABLE Content
  ├── 未产生物理写：直接创建 Entry
  └── 已产生 provisional Placement：标记 GARBAGE，Entry 引用规范 Content
```

并发冲突不得产生两个相同 `(sha256, size)` 的 AVAILABLE ContentObject。

### 9.4 覆盖文件

```text
旧 Entry → 旧 AVAILABLE Content
  ↓
完成新 Content 的写入或去重复用
  ↓
事务内切换 Entry.content_id
  ↓
更新逻辑用量
  ↓
旧 Content 无其他引用时进入删除/GC 流程
```

新内容提交失败时，旧 Entry 和旧内容必须保持不变。

### 9.5 删除与 GC

```text
Entry.ACTIVE
  ↓ 用户删除
Entry.DELETED
  ↓ 检查 ACTIVE 引用
仍有引用 ──> 结束
无引用
  ↓
Content.DELETED
  ↓
Placement.GARBAGE
  ↓ 后台 GC
物理搬迁/回收与校验
  ↓
Placement.RECLAIMED
  ↓
Content.RECLAIMED
```

### 9.6 Placement 搬迁或 Target Drain

```text
旧 Placement.LIVE
  ↓
新 Placement.PLANNED / WRITING
  ↓
新 Placement 回读校验
  ↓
新 Placement.LIVE
  ↓ 原子切换当前 generation
旧 Placement.GARBAGE
  ↓
后端安全回收
```

搬迁失败时继续读取旧 LIVE Placement；不得先回收旧副本。

### 9.7 崩溃恢复

恢复器至少区分：

| 崩溃位置 | 恢复要求 |
| :--- | :--- |
| Content 已创建，Placement 未计划 | Content 可重试或安全失败，不占用未知介质 |
| Placement 已计划，尚未写盘 | 释放计划或按后端规则确认未写入后回收 |
| 写入中断 | Extent 不得重新分配；回读确认后失败、继续或隔离 |
| 写完但未校验 | 重新校验，成功后继续提交，否则失败并隔离/回收 |
| Placement LIVE，Content 未 AVAILABLE | 幂等完成 Content 提交或回滚为可诊断状态 |
| Content AVAILABLE，Entry 未创建 | 释放配额预占；无引用 Content 后续进入 GC |
| 新旧 generation 切换中 | 依据唯一事务提交点确定当前副本，避免双重回收 |

## 10. 状态模型

### 10.1 Entry

```text
ACTIVE → DELETED
```

恢复删除是否支持、保留期多长和何时清理历史记录属于后续策略；首发不得通过级联删除
直接清除 Content、Placement 或 Extent 历史。

### 10.2 ContentObject

```text
WRITING → AVAILABLE → DELETED → RECLAIMED
    └────────> FAILED
```

FAILED Content 的重试必须解决唯一内容身份冲突，可以复用记录、创建新 generation 或采用
其他经 Schema 评审的方式；不得靠删除故障历史规避约束。

### 10.3 ContentPlacement

```text
PLANNED → WRITING → LIVE → GARBAGE → RECLAIMED
    └────────┴──────> FAILED
```

### 10.4 StorageTarget

```text
ACTIVE ↔ DRAINING
  ↕         ↓
DISABLED ───┘
  ↓
REMOVED
```

取消 Drain 或重新启用 Target 必须先通过健康、身份和容量检查。REMOVED 是逻辑终态，不代表
允许系统自动擦除设备。

### 10.5 Zone Quarantine

```text
QUARANTINED → RESETTING → RESOLVED
```

同一 Zone 可以多次进入 Quarantine，每次事故都保留独立历史。

## 11. 非功能需求

| 编号 | 要求 |
| :--- | :--- |
| `ZV-NFR-DATA-001` | 数据库元数据与介质内容必须通过状态机、校验和恢复流程保持可证明的一致性。 |
| `ZV-NFR-CRASH-001` | 对所有持久化状态转换执行故障注入测试，进程可在任意一步退出且重启后不暴露半成品。 |
| `ZV-NFR-SAFE-001` | 真实设备初始化、恢复、非 Dry-run GC、Reset、Truncate 和 Drain 回收必须有精确目标、影响说明、锁、Lease 和 Fence。 |
| `ZV-NFR-PERF-001` | 大文件上传和下载的 Go 内存占用受配置限制，不随文件总大小线性增长。 |
| `ZV-NFR-PERF-002` | 目录浏览、搜索、审计和作业列表必须分页或按需加载。 |
| `ZV-NFR-PERF-003` | 上传临时目录具有实例总配额、并发上限、绝对/比例低水位和过期文件清理，不能由单个请求耗尽。 |
| `ZV-NFR-SEC-001` | 默认仅监听本机；非本机访问要求认证，并由可信反向代理提供 TLS。 |
| `ZV-NFR-SEC-002` | 所有管理和协议授权以后端判断为准，前端隐藏按钮不能作为安全边界。 |
| `ZV-NFR-SEC-003` | 正式环境文件认证默认要求 HTTPS；无法证明可信代理已建立安全请求边界时 readiness 失败。 |
| `ZV-NFR-BACKEND-001` | 通用领域模型、Repository 和协议 API 不得出现 zonefs、Zone 编号、offset 或 `/dev/sdX`。 |
| `ZV-NFR-OPS-001` | 单一 Go 二进制嵌入 Web UI；开发构建输出到 `/tmp` 或其他明确非生产路径。 |
| `ZV-NFR-OPS-002` | 优雅关闭先拒绝新请求，再为正在进行的流式传输、写入和安全状态提交提供受控收尾时间。 |
| `ZV-NFR-DB-001` | 不依赖数据库级业务 CASCADE DELETE；关键状态切换使用事务和显式条件更新。 |
| `ZV-NFR-TEST-001` | 默认测试使用临时 MySQL、临时目录和合成设备，不触碰生产配置、服务、锁、日志和真实介质。 |
| `ZV-NFR-ARCH-001` | React 页面、TypeScript API 客户端和 Go Handler 使用同一版本化 API 契约，并由契约测试防止字段、权限和错误语义漂移。 |
| `ZV-NFR-ARCH-002` | 页面、客户端函数或数据库表不能单独作为功能完成证据；必须有生产 Handler、授权检查和状态测试。 |

## 12. Web UI 产品信息架构

React Web UI 至少包含：

| 页面 | 核心内容 |
| :--- | :--- |
| 文件登录与账户 | Basic 登录、权限、配额、实时用量、退出和改密；凭据只在页面内存 |
| 文件浏览与上传 | Namespace、分页目录、搜索、统计、原始流上传、预览、流式下载、复制、移动、条件删除和校验 |
| 总览 | readiness、逻辑/物理容量、异常 Content、Quarantine、运行中 Job 和告警 |
| Namespace | 文件空间、S3 Bucket、状态、所有者、配额和协议入口 |
| 内容对象 | Content 状态、Placement/Extent、协议引用及受控状态操作 |
| 用户与权限 | Admin、角色、权限目录、存储用户、配额、会话和 Access Key 生命周期 |
| 存储目标 | 扫描、Target 状态、稳定身份、当前路径、容量、Zone、SMART、Drain 和停用 |
| 协议索引 | HTTP、S3 Bucket/Object 和 WebDAV Entry 的只读查询与详情 |
| 维护作业 | Recovery、Verify、GC、Drain、Scrub、Usage 重建和 Reconcile 的进度与结果 |
| 审计 | Admin 与文件用户审计分页筛选、结果、请求 ID、原因和脱敏错误 |
| 系统设置 | 只展示可安全在线管理的设置；生产路径和高风险配置变更保留明确边界 |

异常状态必须使用稳定枚举和明显徽章，并给出处置建议。PENDING/WRITING、FAILED、CORRUPT、
QUARANTINED 和 DRAINING 不能只依赖颜色表达。

- 文件空间与管理控制台使用独立认证状态和路由守卫；权限不足跳转明确的 403 页面。
- Admin 页面和操作按实时权限隐藏或禁用，但服务端仍是唯一授权边界。
- 浏览器直达已支持 SPA 路由时返回应用入口；API 和静态资源的 404 不得被 SPA 回退吞掉。
- 未绑定服务端契约的搜索、分享、回收站、S3/WebDAV 导航或 Mock 数据不得显示为可用功能。
- 每个生产页面在验收时必须能映射到实际 API、权限和成功/空/加载/错误测试。

## 13. 数据与 API 边界

### 13.1 数据边界

- MySQL 是 Entry、Content、Placement、Target、身份、配额、Job 和审计的权威元数据源。
- 物理介质是二进制数据和设备实际写指针/Zone 状态的事实来源。
- 两者不一致时系统进入显式异常或恢复流程，不猜测成功。
- API 对用户返回逻辑模型和稳定状态，不返回无业务必要的 Zone、offset、设备节点或内部
  Fence Token。
- 后端诊断 API 可以向有权限的 Admin 返回受控物理详情，但协议层不能据此执行写入策略。

### 13.2 API 原则

- 文件用户 API 使用 `/api/v1/files/**`，Admin API 使用 `/api/v1/admin/**`；其他未明确注册的
  `/api/**` 请求默认拒绝。具体资源字段在 Schema 定稿后写入 API 契约。
- 文件 API 以路径资源、原始字节流、ETag、单段 Range、稳定错误信封和 keyset 分页为基线。
- Admin API 使用资源 ID、分页、细粒度权限、原因字段和异步 Job，不能复用文件用户凭据。
- API 必须明确资源身份、幂等语义、分页、错误码和异步 Job 返回方式。
- 高风险操作优先返回 Job，而不是保持长连接等待设备任务完成。
- 所有写接口必须定义重试后是否幂等，以及请求已执行但响应丢失时的查询方式。
- S3、WebDAV、health 和 Prometheus 使用各自独立入口与认证边界，不由 Admin 路由代理。
- API 版本发布后不得在同一主版本内静默改变路径、字段、错误码或幂等语义。

## 14. 验收标准

### 14.1 P0 产品验收

1. 新文件上传后，只有在物理校验成功时才出现 ACTIVE Entry。
2. 相同内容上传两次产生两个逻辑 Entry，但只有一份规范物理内容；逻辑配额计两份。
3. 覆盖失败不会破坏旧文件，覆盖成功后旧内容仅在无引用时进入 GC。
4. 对上传状态机每个持久化步骤注入崩溃，重启后均能恢复为可用、失败、隔离或可回收状态。
5. 目录重命名、移动和并发冲突不会产生重复规范 Key 或孤立可见 Entry。
6. Range、预览、下载和校验严格使用逻辑长度，不返回 padding。
7. GC 只回收无 ACTIVE Entry 引用的内容，并在新副本校验和切换成功后处理旧区域。
8. 失效 Lease 持有者无法凭旧 Fence Token 执行 Reset、Truncate、回收或提交。
9. `/dev/sdX` 变化后，系统仍能把设备识别为原 StorageTarget，并阻止错误目标操作。
10. Admin 与 User 凭据、权限和接口完全隔离，最后一个可用 Super Admin 受到保护。
11. 空 MySQL 数据库可初始化为完整 Schema；任一初始化步骤失败都不得开放 readiness。
12. 两个文件用户使用相同路径时数据完全隔离，目录分页稳定且路径门禁一致。
13. ETag 条件上传、覆盖、删除和移动不会静默丢失更新；HEAD 不打开内容流，多段 Range 明确拒绝。
14. 并发上传不能超卖配额或临时盘；长度、并发和低水位分别产生稳定 413、429 或 507。
15. Admin access/refresh 会话只保存哈希，可轮换、查询、撤销并在密码或安全属性变化后失效。
16. S3 与 WebDAV 协议用例覆盖第 8.12 节子集，所有协议复用同一 Content 且不复制物理数据。
17. 实例 Lease 续期失败后新 API 请求全部失败关闭；readiness 不泄露内部详情并准确反映不可服务。
18. 数据库导出只能由 Super Admin 取得，受控导入的格式错误、未知表和事务失败均不产生部分写入。
19. 每个生产 Web UI 页面均有对应服务端路由和权限测试，不允许依靠 Mock 或未实现客户端函数通过验收。
20. 所有管理写操作记录服务端推导的操作者、真实原因、request ID、目标和结果。
21. Job 丢失租约后停止提交，新的执行者只能用更新的 Fence Token 幂等接管；活动 writer 不被恢复抢占。
22. 文件浏览器刷新、主动退出或收到 401 后遗忘 Basic 凭据，浏览器存储中不存在文件用户密码。
23. 直接访问受支持 Web UI 路由能加载应用，而未知 API 和静态资源保持真实 404/403。

### 14.2 P1 产品验收

1. 多个 ACTIVE Target 存在时，调度不会选择容量、状态、健康或后端约束不满足的目标。
2. DRAINING Target 不接受新写；搬迁失败时旧 Placement 仍可读取。
3. Usage 重建、Scrub 和 Reconcile 能报告漂移且不会自动擦除唯一物理副本。
4. 多目标容量、搬迁和逻辑/物理用量指标保持低基数且不泄露敏感路径。

### 14.3 自动化门禁

涉及实现时至少执行：

```bash
env GOCACHE=/tmp/zonevault-go-build-cache go test ./...
go build -buildvcs=false -o /tmp/zonevault-dev-build .
```

数据库变更必须设置隔离的 `ZONEVAULT_TEST_MYSQL_DSN` 运行全量测试。React Web UI 源码变更必须
使用锁定依赖执行 `npm --prefix web-ui run build`，随后再构建 Go 二进制到 `/tmp`。

### 14.4 真实硬件门禁

自动化测试通过不代表真实 HM-SMR/ZBD 已验收。真实设备测试必须作为单独批准的验收计划，
逐项列出：

- 确切命令和软件版本。
- 目标设备、稳定身份、当前路径和挂载点。
- 是否涉及写入、Reset、格式化、Truncate、Placement 搬迁或回收。
- 预期影响、观察点、停止条件和恢复方案。
- 用户对该次具体操作的明确批准。

## 15. 成功指标

| 指标 | 首发目标 |
| :--- | :--- |
| 半成品可见率 | 故障注入测试中为 0 |
| 内容身份冲突 | 相同 SHA-256 和大小最多一个规范 ContentObject |
| Schema 初始化完整性 | 空库初始化后约束和初始数据检查 100% 通过 |
| 未知物理区域重用 | 恢复测试中为 0；不能确认时进入 Quarantine |
| 大文件内存增长 | 受配置上限约束，不随文件总大小线性增长 |
| 去重物理节省 | 相同内容的额外 Entry 不新增规范物理副本，临时垃圾可回收 |
| 并发配额超卖 | 自动化并发上传测试中为 0 |
| 上传临时文件泄漏 | 成功、失败、取消和重启清理测试中为 0 |
| Admin 会话撤销 | 撤销、改密或安全属性变化后的下一次受保护请求立即失效 |
| 危险操作审计覆盖 | 初始化、恢复、GC、Drain、权限和数据库维护为 100% |
| 后端泄漏 | 通用领域与协议模型中后端私有位置字段为 0 |
| Web UI/API 覆盖 | 每个生产页面和操作都有真实 Handler、权限与状态测试 |
| 前后端契约覆盖 | 所有生产 React 页面和操作均有 Go Handler、授权和错误状态测试 |

## 16. 里程碑

| 阶段 | 交付物 | 退出条件 |
| :--- | :--- | :--- |
| M0 产品定稿 | PRD、Namespace、API 路径、协议、身份、会话和引导决策 | 所有 P0 产品决策获批准 |
| M1 生命周期设计 | 五个核心实体、状态机、事务、崩溃恢复矩阵 | 任意状态可说明下一步和恢复责任 |
| M2 Schema 基线 | MySQL 8.4 DDL、Schema history、约束、索引和初始数据 | 空库初始化、版本门禁、备份恢复与失败回滚测试通过 |
| M3 核心服务 | Entry、Content、Placement 服务和 HM-SMR Backend | 单目标端到端隔离测试通过 |
| M4 Web 管理面 | 文件空间、Admin/User、会话、设备、内容、作业、审计和 API 覆盖 | 所有生产页面的权限与状态测试通过 |
| M5 协议能力 | HTTP、WebDAV 和 S3 常用子集 | 协议契约、权限、幂等与一致性测试通过 |
| M6 多目标运营 | 调度、Drain、跨目标搬迁、Usage 重建和 Scrub | P1 自动化验收通过 |
| M7 硬件验收 | 经批准的真实设备测试记录 | 不从自动化结果推断，单独签收 |

## 17. 风险与缓解

| 风险 | 影响 | 缓解 |
| :--- | :--- | :--- |
| 流式去重只能在末尾确定 Content 身份 | 重复内容可能先占用介质 | P0 使用受控 Spool 先散列去重；后续再评估 provisional 直写 |
| 数据库与设备状态漂移 | 错误读取、重复分配或数据损坏 | 先写意图、回读校验、Reconcile、Quarantine、Fence |
| Namespace 语义未定 | Schema、协议和配额反复修改 | M0 必须完成产品决策，之后才写 DDL |
| 路径去规范化导致目录重命名放大 | 大目录操作慢或不原子 | PRD 只要求行为原子，Schema 阶段评估邻接表与路径索引 |
| 多目标调度过早复杂化 | 延误单目标数据安全 | P0 先完成单目标，P1 再开启多个 ACTIVE Target |
| 持久化 Session 扩大攻击面 | token 泄露或撤销困难 | 只存哈希、短 access TTL、一次性 refresh 轮换、数量上限和全局撤销 |
| React 与 Go API 契约漂移 | 页面调用失败或错误语义不一致 | 生成或共享版本化契约，M4 逐页建立 Handler、权限和状态测试矩阵 |
| 全新项目首发范围过大 | 数据安全核心被外围功能拖延 | 先固化 P0 状态机和安全门禁，P1/P2 按里程碑隔离 |
| 跨用户全局去重泄露内容存在性 | 用户可通过时延或容量差异推断其他用户数据 | API 不暴露命中信息，统一响应语义，并在 M0 确认去重范围 |
| 真实硬件测试误伤现有数据 | 不可恢复的数据损失 | 默认只读、隔离夹具、逐命令审批和恢复方案 |

## 18. 待批准的产品决策

| 编号 | 决策 | 推荐方案 | 不决定的阻塞范围 |
| :--- | :--- | :--- | :--- |
| `ZV-D-001` | 是否保留 Namespace | 保留；默认 FILESPACE，S3 Bucket 独立 Namespace | Entry、配额、协议和 Schema |
| `ZV-D-002` | 三种协议是否共用 Entry | 共用逻辑模型，不共用管理权限或监听凭据 | Protocol API 与数据模型 |
| `ZV-D-003` | 大文件接收策略 | P0 采用受控临时 Spool；provisional 直写在后续容量和故障测试后再决定 | 上传事务与容量规划 |
| `ZV-D-004` | Admin Session 是否持久化 | 采用只保存哈希的 access/refresh 会话、一次性轮换和撤销 | Admin Session 表与登录 UX |
| `ZV-D-005` | 首发是否支持多副本 | 不支持；Schema 预留 `replica_no` | Placement 约束与调度 |
| `ZV-D-006` | 是否保存 Zone 状态缓存 | Schema 阶段用扫描成本、Zone 数、漂移和写放大实测决定 | Allocator、Recovery 性能 |
| `ZV-D-007` | Entry 完整 Key 的权威性 | `parent_id + name` 为逻辑权威，完整 Key 仅作可重建索引 | Rename、搜索与唯一约束 |
| `ZV-D-008` | 当前 generation 的数据库表示 | 只允许一个权威指针，具体列或约束由 Schema 评审决定 | Placement 切换事务 |
| `ZV-D-009` | API 路径与版本策略 | 文件 API 使用 `/api/v1/files/**`，Admin API 使用 `/api/v1/admin/**`，协议端点保持独立 | HTTP API、React 客户端与路由守卫 |
| `ZV-D-010` | 去重范围是否跨用户 | 本地单租户部署可全局去重；多租户场景应按安全域隔离 | Content 唯一约束、配额和侧信道防护 |
| `ZV-D-011` | 首个 Admin 与灾难恢复入口 | 首次引导可用一次性外部强令牌；本机 CLI `reset admin` 仅作固定 Admin 创建/恢复，二者均审计 | Bootstrap State、CLI 与部署 |
| `ZV-D-012` | 目录删除语义 | HTTP 默认只删空目录；递归逻辑删除必须先预览影响并作为明确确认的异步 Job | 文件 API、Web UI 与审计 |

Web UI 工程选型固定为 React + TypeScript，后端固定为 Go。技术选型不代替页面、API、权限和
错误状态的产品验收。

## 19. 需求追踪与变更管理

- 每个生产 API、React 页面、后台 Job 和高风险操作必须关联本 PRD 中的需求编号。
- 新增用户可见行为、路由、数据状态或危险操作前，先更新 PRD 或已批准的需求基线。
- 验收记录必须能从需求编号追踪到 API 契约、自动化测试和必要的真实硬件验收记录。
- 不得以页面截图、Mock 数据、类型定义或数据表存在作为功能完成证据。

## 20. 下一步

1. 评审并批准第 18 节的 `ZV-D-001` 至 `ZV-D-005` 以及 `ZV-D-009` 至 `ZV-D-012`。
2. 用批准后的产品语义定稿 Entry、Content、Placement、StorageTarget 和 HMSMR Extent。
3. 编写完整写入、覆盖、删除、Placement 搬迁、GC 和崩溃恢复事务说明。
4. 生成 MySQL 8.4 Schema、Schema history、约束和空库初始化规格。
5. 定义 `/api/v1/files/**` 与 `/api/v1/admin/**` 契约，并生成 React TypeScript 客户端类型。
6. 建立 Go 后端和 React Web UI 项目骨架，再按 P0 里程碑实现。
