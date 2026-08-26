# ZoneVault M1 生命周期、事务与崩溃恢复设计

版本：1.1

状态：M1 已批准

批准日期：2026-08-26

基线：[`PRD.md`](PRD.md) 1.2、[`REQUIREMENTS.md`](REQUIREMENTS.md) 1.5

## 1. 文档目的与边界

本文档细化 P0 的领域生命周期、事务提交点、执行所有权和崩溃恢复责任，为 M2 MySQL 8.4
Schema、M3 核心服务及后续故障注入测试提供约束。产品行为以 [`PRD.md`](PRD.md) 为权威；本文档
不得增加新的用户入口、API 路由、设备能力或 P1/P2 行为。

M1 只确定以下内容：

- Entry、ContentObject、ContentPlacement、StorageTarget 和 HMSMR Extent 的职责与状态；
- UploadSession、Job、Lease、Fence Token 和 Zone Quarantine 等支撑模型；
- 上传、覆盖、文件树变更、删除、Placement 搬迁和 Zone GC 的事务边界；
- 数据库提交与介质 I/O 之间的崩溃点、恢复所有者和安全退路；
- M2 必须表达的约束，不在本阶段固定表名、字段类型、索引名称或 Go 包结构。

P0 不实现多 ACTIVE Target 调度、Target Drain 执行、多副本、Scrub 或 Usage 重建。P1 所需的
DRAINING 状态和 Placement 搬迁语义可以保留，但不得在 P0 页面或 API 中暴露为可用能力。

### 1.1 需求映射

| 设计范围 | 需求 ID |
| :--- | :--- |
| Entry 与文件树事务 | `ZV-FR-ENTRY-001`、`ZV-FR-ENTRY-002`、`ZV-FR-ENTRY-004`、`ZV-FR-ENTRY-005`、`ZV-FR-ENTRY-006`、`ZV-FR-ENTRY-011`、`ZV-FR-ENTRY-012` |
| Content、上传、去重与覆盖 | `ZV-FR-CONTENT-001`、`ZV-FR-CONTENT-002`；`ZV-FR-UPLOAD-001`、`ZV-FR-UPLOAD-002`、`ZV-FR-UPLOAD-003`、`ZV-FR-UPLOAD-004`、`ZV-FR-UPLOAD-006` |
| Target、设备锁与稳定身份 | `ZV-FR-TARGET-001`、`ZV-FR-TARGET-002`、`ZV-FR-TARGET-003`、`ZV-FR-TARGET-007`；`ZV-FR-DEV-003` |
| Placement、Extent 与 Quarantine | `ZV-FR-PLACE-001`、`ZV-FR-PLACE-002`、`ZV-FR-PLACE-003`；`ZV-FR-HMSMR-001`、`ZV-FR-HMSMR-002`、`ZV-FR-HMSMR-003`、`ZV-FR-HMSMR-004`、`ZV-FR-HMSMR-005` |
| 删除、搬迁与 GC | `ZV-FR-DELETE-001`、`ZV-FR-DELETE-002`、`ZV-FR-DELETE-003`；`ZV-FR-GC-001`、`ZV-FR-GC-002`、`ZV-FR-GC-004`、`ZV-FR-GC-005` |
| 恢复、Job、Lease 与 Fence | `ZV-FR-REC-001`、`ZV-FR-REC-002`、`ZV-FR-REC-003`；`ZV-FR-JOB-001`、`ZV-FR-JOB-002`；`ZV-FR-LEASE-001`、`ZV-FR-LEASE-002` |
| 配额与横向门禁 | `ZV-FR-QUOTA-001`、`ZV-FR-QUOTA-003`；`ZV-NFR-DATA-001`、`ZV-NFR-CRASH-001`、`ZV-NFR-SAFE-001`、`ZV-NFR-BACKEND-001`、`ZV-NFR-DB-001` |

## 2. 全局不变量

下列不变量适用于所有正常路径、重试路径和恢复路径。

| 编号 | 不变量 |
| :--- | :--- |
| `M1-I-001` | 每个 Principal 恰好有一个受保护根 Entry；非根 Entry 的父节点必须是同一 Principal 的 ACTIVE 目录。 |
| `M1-I-002` | 同一 Principal、同一父节点下，ACTIVE Entry 的规范名称唯一；完整路径不是权威数据。 |
| `M1-I-003` | ACTIVE 文件 Entry 只能引用 AVAILABLE Content；目录不得引用 Content。 |
| `M1-I-004` | Content 的 `(sha256, size_bytes)` 创建后不可修改，并在实例内全局唯一。 |
| `M1-I-005` | P0 每个 Content 只允许 `replica_no=0`，且任意时刻最多一个权威当前 Placement。 |
| `M1-I-006` | 只有完成强回读校验的 Placement 才能进入 LIVE；只有当前 LIVE Placement 才能使 Content AVAILABLE。 |
| `M1-I-007` | Entry、Content 和通用 Placement 不包含 Zone、offset、设备节点或挂载路径。 |
| `M1-I-008` | 介质写入前必须持久化 Placement 和完整 Extent 计划；任何可能已写区域在证明安全前不得重新分配。 |
| `M1-I-009` | 数据库事务不跨越长时间 Spool、介质写入、回读校验、Reset 或外部命令。 |
| `M1-I-010` | 删除 Entry 不直接回收介质；ACTIVE Entry 引用清零后 Content 才能进入删除和 GC。 |
| `M1-I-011` | 逻辑用量等于 ACTIVE 文件 Entry 的逻辑大小之和；去重不减少用户逻辑用量。 |
| `M1-I-012` | 配额预占、Entry 提交和预占结算在数据库事务中条件更新，不靠进程内计数保证并发安全。 |
| `M1-I-013` | 破坏性设备动作同时要求有效 Job 所有权、职责 Lease、最新 Fence Token、设备排他锁和执行前复核。 |
| `M1-I-014` | 所有状态变更使用显式条件更新；不得以业务级 `CASCADE DELETE` 清除历史或跨实体推进状态。 |
| `M1-I-015` | 恢复器只接管已过期所有权；不能证明安全时选择保留、失败或隔离，不猜测成功且不复用未知区域。 |
| `M1-I-016` | P0 的唯一副本损坏时只能报告、失败和隔离，不自动宣称修复或删除唯一物理证据。 |

## 3. 模型与所有权

### 3.1 核心关系

```text
Principal
└── Entry tree
    └── file Entry ───────> ContentObject
                              └── active Placement pointer（逻辑概念）
                                  └── ContentPlacement
                                      ├── StorageTarget
                                      └── ordered HMSMR Extents

UploadSession ── reserves Principal quota and requests an Entry commit
Job ──────────── owns resumable recovery/delete/GC work
Lease + Fence ── owns shared runtime duties and rejects stale executors
Quarantine ───── prevents uncertain Zones from allocation or Reset
```

引用方向不表示数据库外键的删除方向。M2 不得通过级联删除 Entry、Content、Placement、Extent、Job、
Quarantine 或审计历史。

### 3.2 Entry

Entry 是文件树的唯一命名权威。其稳定语义至少包括：稳定 ID、Principal、可空的根父引用、原始名称、
规范名称、目录/文件类型、ACTIVE/DELETED 状态，以及文件类型的 Content 引用。根可以采用持久记录或
M2 证明等价的服务层表示，但必须能用数据库约束和事务保证每个 Principal 恰好一个根；本设计推荐持久
根 Entry，以统一父子锁、ID 定位和递归删除边界。

状态与守卫：

| 当前状态 | 操作 | 下一状态 | 必须满足 |
| :--- | :--- | :--- | :--- |
| ACTIVE | 重命名/移动/覆盖 | ACTIVE | Principal 不变；父目录 ACTIVE；名称唯一；条件 ETag 匹配；覆盖只允许文件覆盖文件。 |
| ACTIVE | 删除文件或空目录 | DELETED | 不是根；权限与条件 ETag 匹配；目录确认为空。 |
| ACTIVE | 确认递归删除根 | DELETED | 不是 Principal 根；同事务创建唯一递归删除 Job。 |
| DELETED | 任意用户文件操作 | 拒绝 | P0 不提供恢复或复活。 |

目录根一旦 DELETED，其仍为 ACTIVE 的后代在用户查询中也视为不可见。实现不能依赖随后批处理的
速度提供该语义；路径解析、ID 查询、搜索和统计都必须排除拥有 DELETED 祖先的 Entry，或使用 M2
证明等价且可重建的子树可见性标记。

### 3.3 ContentObject

ContentObject 是全实例去重的不可变逻辑内容。身份 `(sha256, size_bytes)` 不含 Principal、文件名或路径。
状态机如下：

```text
WRITING ──校验并发布──> AVAILABLE ──引用清零──> DELETED ──物理证据处理完──> RECLAIMED
   │                         │
   └──不可恢复失败──> FAILED <──唯一当前副本校验失败
                         │
                         └──受控重试──> WRITING（复用同一内容身份，创建更高 Placement generation）
```

| 状态 | 含义 | 允许的下一责任 |
| :--- | :--- | :--- |
| WRITING | 一个有效 writer 负责建立规范物理内容；其他同内容上传只能等待。 | writer 完成发布；恢复器在所有权过期后接管或置为 FAILED。 |
| AVAILABLE | 存在一个经校验、权威当前且 LIVE 的 Placement。 | Entry 可引用；校验失败可置 FAILED；引用清零可置 DELETED。 |
| FAILED | 当前没有可证明可读的权威副本，物理证据仍保留。 | 管理/恢复 Job 可在无活动 writer 时重试；不得让普通上传并发创建第二个规范 Content。 |
| DELETED | 无 ACTIVE Entry 引用，当前或历史 Placement 等待 GC。 | 新上传命中相同身份时不得直接引用；必须在锁内取消删除并重新证明 LIVE，或完成回收后受控重试。 |
| RECLAIMED | 已无需要保留或回收的 Placement 物理占用。 | 终态；相同身份再次上传时可在保留历史的前提下启动受控重试。 |

从 FAILED、DELETED 或 RECLAIMED 重试必须复用同一个 Content 身份记录并创建递增 generation；是否
保留独立 attempt 记录由 M2 决定。任何重试都不能绕过唯一约束、writer Lease 和回读校验。

### 3.4 ContentPlacement

Placement 表达一个 Content 在某 Target 上的一个 generation 和 replica。P0 的 `replica_no` 固定为
0；迁移期间出现的新旧 generation 是替换过程，不是冗余。

```text
PLANNED ──取得写所有权──> WRITING ──强校验通过──> LIVE ──失去权威/无引用──> GARBAGE
   │                         │                                             │
   └──证明未写或放弃──> FAILED <──写入/校验失败                           └──安全回收──> RECLAIMED
```

| 状态 | 物理含义 | 调度/读取规则 |
| :--- | :--- | :--- |
| PLANNED | Extent 计划已提交，介质可能尚未触及。 | 计划区域已占用，不可分配给其他写入；不可读。 |
| WRITING | writer 可能已写入全部或部分计划区域。 | 区域不可复用；只有当前 writer 或过期后恢复器可推进；不可对用户读取。 |
| LIVE | 介质字节已按逻辑长度强校验。 | 只有被 Content 权威指针选中的 LIVE Placement 才服务读取。 |
| FAILED | 写入或校验失败，是否触及介质必须有记录。 | 不可读、不可直接复用 Extent；已触及或不确定的 Zone 进入 Quarantine/GC。 |
| GARBAGE | 不再权威，但物理区域尚未安全回收。 | 不服务读取；仍计入物理占用；等待 Zone GC。 |
| RECLAIMED | 对应区域已通过完整 Zone Reset 或被证明未触及。 | 不服务读取；历史保留，区域可由后端重新观察后分配。 |

状态转换必须同时校验预期旧状态、generation、writer 所有权和 Fence。对已提交状态的重复请求返回
幂等成功；与更晚状态冲突的旧执行者必须失败，不能倒退状态。

### 3.5 StorageTarget

StorageTarget 以稳定 `target_uuid` 和经核验的永久设备身份为权威，设备节点与挂载路径只是一轮运行时
观察。注册后初始为 DISABLED；只有实时核验通过才能 ACTIVE。

| 当前状态 | 可转移到 | 守卫与 P0 行为 |
| :--- | :--- | :--- |
| DISABLED | ACTIVE | 重新核验 HM 类型、稳定身份、几何、挂载来源、zonefs 和服务身份可写业务 Zone。 |
| DISABLED | REMOVED | 无 LIVE/WRITING Placement、运行中 Job、Lease 或禁止移除的历史约束。 |
| ACTIVE | DISABLED | 停止新写；在途 writer 先安全收尾或失败；后续普通读取按实时核验结果决定可用性。 |
| ACTIVE | DRAINING | P1；P0 不提供触发入口。立即停止新写，旧权威 Placement 继续读。 |
| DRAINING | ACTIVE | P1；取消前重新执行 ACTIVE 全部核验。 |
| DRAINING | DISABLED | P1；无活动写入并满足停止条件。 |
| REMOVED | 无 | 逻辑终态；不表示擦除介质。 |

Target 状态不能替代实时核验。ACTIVE 只是允许参与调度的必要条件；每次新写分配仍须确认本轮设备
身份、Zone 几何、写指针、Quarantine 和容量低水位。P0 同时最多一个 ACTIVE Target。

### 3.6 HMSMR Extent

Extent 是 HM-SMR 后端私有、随 Placement 计划一次性创建的有序物理范围。每个 Extent 至少表达：

- Placement 与稳定 Target 引用、顺序号和 Zone 编号/类型；
- Zone 内物理 offset、4096 字节对齐的物理长度和逻辑长度；
- 计划时观察到的写指针/几何代次或等价前置证据；
- 是否已确认触及介质以及最后一次安全核验结果。

同一 Placement 的 Extent 集合提交后不可就地改写范围；改变计划必须放弃旧 Placement 并创建更高
generation。打开读取前，后端验证 Extent 顺序、Target/Zone 合法性、不重叠、物理对齐以及逻辑长度
恰好覆盖 Content 大小。失败时拒绝读取并触发校验/恢复，不返回截断数据。

Extent 没有独立业务状态，其可读性和回收资格由 Placement 状态、Quarantine、当前 generation 与
实时设备观察共同决定。单个 Extent 不单独 Reset；只有完整 Zone 满足回收门禁时才能 Reset。

### 3.7 UploadSession 与配额预占

UploadSession 是一次用户上传的持久协调记录，不是 Content 身份。推荐状态如下，名称可在 M2 调整，
语义不得削弱：

```text
ACCEPTING -> SPOOLED -> RESOLVING -> WAITING_CONTENT/WRITING -> COMMITTING -> SUCCEEDED
    └────────────── 任意未提交阶段的终止 ───────────────────────────────> FAILED
```

Session 绑定 Principal、目标父 Entry、目标规范名称、覆盖条件、声明长度/散列、实际长度/散列、Spool 清理
责任、Content 引用、配额字节/Entry 预占和过期时间。请求体接收前，配额预占与 Session 创建必须在
同一事务完成。

SUCCEEDED 表示 Entry 提交和配额结算已完成；浏览器传输完成、SPOOLED、Content AVAILABLE 都不能
单独表示上传成功。FAILED 必须带脱敏原因类别，并最终满足预占已释放、Spool 已删除或由清理器持有
明确责任。

### 3.8 Job、Lease、Fence 与 Quarantine

Job 状态固定为 PENDING、RUNNING、SUCCEEDED、FAILED、CANCELLED。每次执行尝试记录独立的 owner、
lease expiry、Fence、attempt、进度游标和脱敏错误。状态规则如下：

- PENDING 只有取得对应职责 Lease 后才能转 RUNNING；重取 Lease 必须得到更大 Fence；
- RUNNING 只允许相同 owner/Fence 续租和提交进度；过期执行者的任何提交都被条件更新拒绝；
- FAILED 只有目标状态仍允许且取得新 Fence 时才能重开；
- CANCELLED 只在安全边界生效。已开始的介质写、原子切换或 Zone Reset 不能在中间取消；
- SUCCEEDED 和 CANCELLED 为本轮 Job 终态，重做需创建新 Job 并保留历史。

Lease key 按职责隔离，至少包括实例、写入调度、GC、设备维护、Schema 维护和 Job 调度。数据库 Lease
保护跨实例所有权，进程内共享/排他协调和跨进程设备文件锁保护同一设备上的 I/O 交错；三者互不
替代。

一次 Quarantine 事故记录一个 Zone 的 QUARANTINED -> RESETTING -> RESOLVED 轮次。QUARANTINED
禁止新分配；RESETTING 仅由持有设备维护 Lease、最新 Fence 和排他锁的 GC/恢复 Job 进入；RESOLVED
只有 Reset 成功且重新观察到符合预期的空 Zone 后提交。RESETTING 不能由人工直接解除。失败或进程
退出时保持 RESETTING 或回到可诊断的 QUARANTINED，绝不假设 Reset 已完成。

## 4. 并发与锁顺序

M2/M3 必须使用条件更新、唯一约束和短事务共同保证并发，而不是依赖单进程互斥。为降低死锁，涉及
多个对象时按以下逻辑顺序取得数据库锁：

1. Principal 用量/配额行；
2. Entry：先父目录，再按稳定 Entry ID 升序；目录移动还需锁目标父目录和被移动目录；
3. Content：按内容身份或稳定 Content ID 排序；
4. Placement：按 Content ID、replica、generation 排序；
5. Job/Lease。

设备侧只在数据库事务外取得锁。典型顺序是：取得数据库职责 Lease 和 Fence，提交意图；取得进程内
设备锁；取得跨进程设备锁；重新读取并验证 Lease/Fence 与设备身份；执行 I/O；释放设备锁；再用短
数据库事务条件提交结果。等待设备锁时不得持有普通业务事务。

关键竞争的裁决点：

| 竞争 | 裁决方式 |
| :--- | :--- |
| 同目录同名创建/移动/重命名 | ACTIVE 规范名称唯一约束；锁父目录；冲突请求回滚。 |
| 覆盖与并发修改/删除 | Entry 版本或强 ETag 条件更新；失败不切换 Content。 |
| 同内容并发上传 | 全局 Content 身份唯一约束；仅一个未过期 writer；其他 Session WAITING_CONTENT。 |
| 最后引用删除与新引用创建 | 锁 Content 后重新计算/维护 ACTIVE 引用；AVAILABLE/DELETED 转换与引用变化同事务。 |
| Placement 迁移与读取 | 读取在短事务中解析权威指针并取得设备共享租约；迁移只原子切换指针，不修改旧 Extent。 |
| GC 与新 writer/读取 | Zone 候选只是快照；Reset 前在排他锁内重查无 LIVE/WRITING Extent和活动 I/O。 |
| Job 重试与旧执行者 | Lease expiry + 单调 Fence；所有进度和状态提交包含 owner/Fence 条件。 |

## 5. 事务与外部 I/O 边界

### 5.1 通用规则

- 每个事务只提交一个可解释的状态跃迁或一个必须原子的业务结果；
- 事务中不读取请求体、不操作 Spool、不执行设备 I/O、不等待 Job，也不调用外部工具；
- 每次状态更新携带预期旧状态、版本和必要的 owner/Fence；影响行数不符即视为并发冲突；
- 写审计与业务提交需要原子一致时放在同一事务，否则记录独立的明确审计失败结果；
- 事务提交成功而响应丢失时，客户端重试必须能通过请求幂等键或当前状态识别已提交结果；
- 任意恢复动作都复用与正常路径相同的条件更新，不提供绕过状态门禁的“强制成功”。

### 5.2 上传新文件

| 阶段 | 类型 | 原子内容 | 提交后的恢复责任 |
| :--- | :--- | :--- | :--- |
| `U1` 接收准备 | DB 事务 | 锁 Principal 用量；验证文件 RBAC 权限、目标父目录/名称/条件；预占逻辑字节与 Entry 数；创建 ACCEPTING Session。 | Session 清理器在过期后释放预占；尚未接收的请求不产生 Content/Placement。 |
| `U2` Spool | 外部文件 I/O | 有界流式写 Spool 并计算实际长度/SHA-256；不保持 DB 事务。 | 临时文件以 Session ID 归属；重启扫描只处理过期且无活动请求的文件。 |
| `U3` Spool 提交 | DB 事务 | 校验声明值和实际限制；记录不可变实际摘要/大小；Session -> SPOOLED/RESOLVING。 | 失败则 Session -> FAILED、释放预占并安排删除 Spool。 |
| `U4` 内容收敛 | DB 事务 | 依赖全局唯一键取得/创建 Content；AVAILABLE 则绑定；WRITING 则等待；可重试状态则取得唯一 writer。 | 一个 Content 只有一个 writer；等待者不写介质。 |
| `U5` 物理计划 | DB 事务 | 在 ACTIVE Target 的实时观察基础上创建 PLANNED Placement 与完整 Extent；记录 writer Lease/Fence。 | 计划范围立即视为占用；未触及证明不足时也不直接复用。 |
| `U6` 写入 | 设备 I/O | 取得设备排他写锁，复核 Target、写指针、Lease/Fence；Placement 条件转 WRITING；按计划顺序写逻辑字节和对齐填充。 | 中断保留 Extent；恢复器回读或隔离，不由新上传接管活动 writer。 |
| `U7` 强校验 | 设备 I/O | 在共享/受控锁下按逻辑长度回读并独立计算 SHA-256，验证 Extent 集合和长度。 | 校验结果未提交时可安全重复校验。 |
| `U8` 内容发布 | DB 事务 | 条件验证 writer/Fence；Placement -> LIVE 并设为权威当前；Content -> AVAILABLE。 | 两者作为一个逻辑提交点；异常不一致由 Reconcile 关闭 readiness 并幂等修复或失败。 |
| `U9` Entry 提交 | DB 事务 | 重新验证父目录、名称/覆盖条件与预占；创建 ACTIVE Entry；结算预占为逻辑用量；Session -> SUCCEEDED。 | Content 已可用但无引用时由清理/GC 处理；不得为完成上传而覆盖并发用户修改。 |
| `U10` 清理 | 外部文件 I/O | 删除 Spool；失败进入受限重试队列。 | 不改变已提交 Entry；临时目录限额继续计入未清理文件。 |

若上传方没有可信声明长度，U1 按配置的最大可接受字节预占，U3 得到实际长度后可以在同一配额锁下
缩减预占；不得因实际流量超过声明值而只按声明值计费。新建预占一个 Entry，覆盖预占零个 Entry；
字节预占按提交后逻辑用量的最大可能增量计算，U9 再按新旧大小差额结算。具体 HTTP 限制与状态码
在 M5 契约确定。

### 5.3 去重与等待者

U4 命中 AVAILABLE Content 时，Session 直接绑定 Content，删除 Spool 后进入 U9。删除 Spool 失败不
阻止 Entry 提交，但仍计入临时目录占用并由清理器负责。

U4 命中 WRITING Content 时，Session 进入 WAITING_CONTENT，不取得 Placement 或设备写锁。等待通过
持久状态/Job 唤醒而非无限持有请求：

- Content 变 AVAILABLE：等待者分别执行 U9，响应不泄露是否跨 Principal 去重；
- Content 变 FAILED：每个等待者在相同规则下竞争一次受控重试，仅一方成为新 writer；
- Session 自身过期/取消：只释放自己的预占和 Spool，不影响规范 writer；
- writer Lease 未过期：恢复器和等待者都不得抢占。

### 5.4 覆盖文件

覆盖复用 U1-U8 得到 AVAILABLE 新 Content，旧 Entry 始终保持 ACTIVE 且指向旧 Content。U9 在单一
事务中：锁目标 Entry、旧/新 Content 和 Principal 用量；验证 Principal、文件权限、文件类型、强 ETag 与目标父目录；
切换 `entry.content_id` 和 Entry 版本；按新旧大小差额结算预占/用量；若旧 Content 的 ACTIVE 引用
清零，则把它及权威 LIVE Placement 转入 DELETED/GARBAGE。任一检查失败全部回滚，旧文件继续可读，
新 Content 若无引用由 GC 处理。

### 5.5 新建目录、移动、重命名与复制

- 新建目录在一个事务中逐段锁父目录并创建缺失节点；已存在同名 ACTIVE 目录幂等成功，同名文件
  冲突；根不创建第二次；
- 移动/重命名锁源 Entry、源/目标父目录和可能被覆盖的文件，验证 Principal、文件权限、ACTIVE 状态、目标类型、
  名称唯一与 ETag；只更新必要节点，不批量重写后代路径；
- 目录移动必须证明目标不在源子树内。M2 可选择祖先查询或可重建闭包索引，但结果必须在同一事务
  和并发锁保护下成立；
- 文件覆盖只允许文件覆盖文件，沿用覆盖事务；目录不能覆盖任何现有 Entry；
- 逻辑复制创建新的 Entry 引用同一 AVAILABLE Content，并按完整文件大小预占/结算配额，不复制
  Placement；目录复制按配置的子树上限和持久 Job/分批原子提交策略在 M3 细化。

单事务移动/重命名没有恢复中间态：提交前保持旧位置，提交后只见新位置。任何可重建路径索引失败
不能回滚权威父子关系；应关闭依赖该索引的查询并由 Reconcile 重建。

### 5.6 删除文件与空目录

删除事务锁 Entry、Principal 用量和文件 Content：验证 Principal、`file.delete`、非根、ACTIVE、ETag；目录必须为空；将
Entry -> DELETED；文件同时扣减逻辑用量并释放 Content 引用。最后一个 ACTIVE 引用消失时，同事务
将 Content AVAILABLE -> DELETED、权威 LIVE Placement -> GARBAGE，并清除逻辑权威当前指针。
事务失败时名称、用量、引用和 Content 状态全部保持不变。

### 5.7 递归目录删除

预览是只读快照，不授权后续删除。确认事务重新验证目录身份、版本、影响上限和确认条件，然后原子
提交目录根 DELETED 与唯一 Job.PENDING。提交后，以该稳定根 ID 标识的旧子树立即不可见；同路径后来
创建的新 Entry 不属于任务。

Job 每批按稳定 ID/持久游标锁定仍属于旧子树的 Entry：子项转 DELETED，文件逐项扣减用量和释放
Content 引用，必要时推进 Content/Placement 到 DELETED/GARBAGE，并原子保存进度。重复执行一批时
已 DELETED 项不重复扣减。Job 失败或重启不恢复根可见性；满足 Fence 的重试从最后提交游标继续。

### 5.8 Placement 搬迁

P0 只为 Zone GC 复用搬迁原语，P1 才暴露 Drain。流程为：

1. 在旧权威 LIVE Placement 保持可读的情况下创建更高 generation 的 PLANNED Placement；
2. 按 U6/U7 写入并强校验新 Placement；失败时新 Placement FAILED，旧指针不变；
3. 单一切换事务锁 Content 与新旧 Placement，验证旧指针、generation、Job Lease/Fence，把新
   Placement -> LIVE、权威指针切到新 generation、旧 Placement -> GARBAGE；
4. 提交后新读取只解析新 Placement；已取得旧共享读取租约的流完成后，旧 Placement 才进入物理
   回收候选；
5. 响应丢失或执行者崩溃时，权威指针是唯一裁决点：指向旧则重试切换或放弃新副本，指向新则只
   能继续回收旧副本。

### 5.9 Zone GC 与 Reset

Dry-run 和正式 GC 使用同一只读候选计算。正式执行的每个受害 Zone 由持久 Job 管理：

1. 记录候选快照；逐个迁移其中仍为权威 LIVE 的 Placement，并在每次迁移前重查；
2. Zone 中只剩 GARBAGE/FAILED/RECLAIMED Extent 后，取得设备维护 Lease 和新 Fence；
3. 在数据库中把本轮 Quarantine/回收记录持久化为 RESETTING；
4. 取得设备排他锁后再次验证稳定身份、完整非零 Sequential Zone、无 LIVE/WRITING Extent、无活动
   读写、Job owner/Lease/Fence 和实时写指针；
5. 执行一次完整 Zone Reset；不允许用 Truncate 或部分范围回收替代；
6. 重新读取 Zone 状态。只有确认空 Zone 后，事务内把相关 Placement -> RECLAIMED、事故 ->
   RESOLVED 并提交 Job 进度。

Reset 返回不确定、进程退出或复核不一致时，Zone 继续禁止分配。恢复器必须重新观察设备；不能仅凭
数据库 RESETTING 推断 Reset 成功，也不能盲目重复破坏性命令。

## 6. 崩溃恢复矩阵

### 6.1 恢复启动与责任

服务启动先取得实例 Lease，检查 Schema 和只读一致性，再为过期 UploadSession、PLANNED/WRITING
Placement、RUNNING Job、RESETTING Quarantine 和无引用 Content 创建或续接持久恢复工作。发现会导致
错误读取或重复分配的不变量破坏时 readiness 失败；liveness 保持成功，管理侧只显示脱敏分类。

恢复分三类：

- **纯数据库补偿**：可由短事务证明未触及介质，如释放未接收 Session 的配额；
- **设备观察后决策**：计划可能已触及介质，必须持有共享/排他锁并核验稳定身份、写指针和字节；
- **人工处置**：唯一副本损坏、设备身份/几何漂移或物理结果无法证明，系统保持失败/隔离并提供原因。

### 6.2 上传与内容发布

| 崩溃/中断位置 | 可观察证据 | 恢复动作 | 责任方 |
| :--- | :--- | :--- | :--- |
| U1 前 | 无 Session、无预占 | 无动作；客户端可重试。 | 客户端 |
| U1 后、请求体前 | ACCEPTING Session、预占存在、无 Spool 或零长度临时文件 | 等待请求 Lease 过期；Session FAILED；同事务释放预占；删除临时文件。 | Session 清理 Job |
| U2 中 | ACCEPTING、部分 Spool | 不把部分字节发布；过期后失败并清理。除非协议能证明请求仍活动，不续接网络上传。 | Session 清理 Job |
| U2 完成、U3 前 | 完整 Spool 可能存在，摘要未提交 | 在限制内重新读取 Spool 计算摘要，或失败清理；不能相信文件名/长度猜测完成。 | Session 恢复 Job |
| U3 后、U4 前 | SPOOLED，实际摘要已持久化 | 幂等重做内容收敛。 | Session 恢复 Job |
| 新 Content WRITING、无 Placement | Content owner 可见，无物理计划 | owner 有效则等待；过期后由恢复器创建计划或把 Content FAILED。 | Content 恢复 Job |
| U5 后、未开始写 | PLANNED + Extent，触及标记可能为否 | 在设备锁内比较写指针/计划证据；只有证明未触及才可 FAILED/RECLAIMED，否则按未知写入隔离。 | Placement 恢复 Job |
| U6 写入中 | WRITING，写指针可能推进 | 活动 writer 不抢占；过期后验证实际范围。完整且散列匹配则转 U7/U8，否则 FAILED 并隔离相关 Zone。 | Placement 恢复 Job |
| 写完、U7 前或 U7 结果未提交 | WRITING，计划完整 | 重做强回读校验；匹配才发布，不匹配则 FAILED/Quarantine。 | Placement 恢复 Job |
| U8 提交响应丢失 | Content AVAILABLE，权威 Placement LIVE | 视为已发布，继续 U9；旧 writer 不得再次创建 generation。 | Session 恢复 Job |
| 发现 LIVE Placement 但 Content WRITING | 不符合 U8 原子不变量 | 锁定两者并重验校验证据；证据完整则幂等设 AVAILABLE，否则 Content/Placement FAILED 且关闭 readiness 直到一致。 | Reconcile/人工 |
| Content AVAILABLE、U9 前 | Session 未成功、无目标 Entry | 重新验证原目标和条件；仍成立则提交 Entry，否则失败 Session、释放预占，无引用 Content 进入 GC。 | Session 恢复 Job |
| U9 提交响应丢失 | Entry ACTIVE、Session SUCCEEDED、预占已结算 | 返回/记录幂等成功；只重试 Spool 清理。 | 请求重试/清理 Job |
| U10 失败 | 已成功 Entry、残留 Spool | 保持文件可用；残留继续计入临时目录容量并有界重试删除。 | Spool 清理 Job |
| WAITING_CONTENT 时退出 | 等待 Session + 规范 Content | Content AVAILABLE 后继续 U9；FAILED 后竞争受控重试；Session 过期则只清理自身。 | Session 恢复 Job |

### 6.3 文件树与配额

| 崩溃位置 | 恢复结果 |
| :--- | :--- |
| 新建、移动、重命名事务提交前 | 全部回滚，旧树保持权威。 |
| 新建、移动、重命名提交后但响应前 | 通过请求幂等键/Entry 版本识别成功；不得再次创建或覆盖。 |
| 覆盖 U8 前 | 旧 Entry/Content 不变；新内容按上传恢复矩阵处理。 |
| 覆盖切换事务中 | Entry 引用、用量差额、预占结算和旧引用释放全部回滚或全部提交。 |
| 单项删除事务中 | Entry、用量、Content/Placement 状态全部回滚或全部提交。 |
| 递归删除确认事务中 | 根 Entry 与 Job 同时不存在，或根 DELETED 且 Job.PENDING。不得出现已隐藏且无 Job 的根。 |
| 递归删除批次中 | 已提交批次保持 DELETED/已结算，未提交批次保持原值；按稳定游标幂等续跑。 |
| 用量与 Entry 求和不一致 | readiness/写入门禁按严重度失败关闭；P0 通过 Reconcile 报告并人工处置，不把 P1 Usage 重建伪装成已实现。 |

### 6.4 搬迁、GC 与设备动作

| 崩溃位置 | 权威判断 | 恢复动作 |
| :--- | :--- | :--- |
| 新 Placement 计划/写入中 | Content 仍指向旧 LIVE | 旧副本继续读；恢复或放弃新 Placement，未知区域隔离。 |
| 新 Placement 校验完成、切换前 | 指针仍指向旧 LIVE | 可在重新校验 Job/Fence 后重试切换；也可把新 Placement GARBAGE。 |
| 切换事务中 | Content 权威指针 | 指向旧表示未切换；指向新表示已切换。禁止同时回收两者。 |
| 切换后、旧 Placement 未标垃圾 | U8/迁移原子不变量异常 | Reconcile 依据权威指针把非当前旧 generation 标 GARBAGE，不改变新指针。 |
| 旧 Placement GARBAGE、搬迁 Job 退出 | 新指针有效 | 新读取继续；旧副本等待 GC，不影响可用性。 |
| Quarantine 已 RESETTING、Reset 前 | 设备实况未知 | 新 Fence + 排他锁内复核；未执行可安全取消回 QUARANTINED。 |
| Reset 命令执行中退出/返回不确定 | 设备实况未知 | 保持隔离，重新扫描 Zone；不得盲目重发 Reset。 |
| Reset 成功、数据库提交前 | 实时 Zone 为空，数据库仍 RESETTING | 新 Fence 下再次核验空 Zone，幂等提交 Placement RECLAIMED、Quarantine RESOLVED。 |
| 数据库已 RESOLVED、响应丢失 | Zone 重新观察为空 | 幂等完成 Job；后续分配仍以实时写指针为准。 |
| Target 路径或身份变化 | 稳定身份/几何核验失败 | 停止新分配和受影响读取，保持数据与历史，不自动注册为新 Target 或改写身份。 |

### 6.5 Job、Lease 与进程关闭

- 旧 owner 在 Lease 到期后恢复运行时，其任何进度、状态切换或设备动作都因 Fence 过期失败；
- 新 owner 不依赖旧进程死亡，只依赖 Lease 过期、单调 Fence 和设备锁；
- 优雅关闭先关闭 readiness 和新请求，停止领取 Job，等待正在进行的短事务和流式读取到安全边界；
- 正在写介质的执行者在配置的收尾时间内完成“提交可恢复状态”，不是保证写完整文件；
- 超时退出后由上述矩阵恢复，不能延长 Lease 来掩盖无法安全停止的动作。

## 7. Reconcile 与一致性门禁

Reconcile 默认只读检查，修复必须是显式、可审计、可条件更新的已知规则。至少检查：

- ACTIVE 文件 Entry 是否引用 AVAILABLE Content，目录是否无 Content；
- Content 身份是否唯一、不可变，逻辑状态是否与权威 Placement 一致；
- P0 是否只有 `replica_no=0` 且最多一个权威当前 Placement；
- LIVE Placement 是否有完整、合法、非重叠并覆盖逻辑长度的 Extent；
- PLANNED/WRITING/FAILED/GARBAGE Extent 是否仍从分配集合排除；
- ACTIVE Entry 引用计数与 Content 删除状态是否一致；
- Principal 逻辑用量/预占与 ACTIVE Entry、活动 Session 是否守恒；
- DELETED 非空目录是否存在相应递归删除 Job 或已完成证据；
- RUNNING Job 和 writer 是否有未过期 Lease，Fence 是否为当前值；
- RESETTING/QUARANTINED Zone 是否被分配，REMOVED Target 是否仍有禁止状态的引用；
- 数据库 Target 身份/几何与只读实时观察是否一致。

任何可能造成错误读取、重复分配或破坏性动作的检查失败都关闭 readiness。自动修复仅限能够由唯一
提交点证明的方向，例如根据权威 Placement 指针把旧 generation 标 GARBAGE；无法证明时只报告并
隔离。

## 8. 故障注入与验证矩阵

M2/M3 测试需要在每个标记提交点的“事务前、提交后响应前、外部 I/O 前、部分完成、I/O 后数据库
提交前”注入退出。合成后端必须能模拟短写、写指针漂移、读取错误、摘要不匹配、锁竞争、Lease
过期、Fence 落后和 Reset 结果不确定。

| 测试族 | 最低断言 |
| :--- | :--- |
| 上传/去重 | 任意退出后最多一个规范 Content/writer；无半成品 Entry；预占最终释放或结算；未知 Extent 不复用。 |
| 覆盖 | 新内容完全可用前旧 Entry 始终可读；切换原子；失败不改变旧 ETag/用量。 |
| 文件树 | 并发同名只有一个成功；跨 Principal/自子树移动拒绝；事务退出不出现双路径或无父节点。 |
| 删除 | Entry、用量、引用和 GC 状态守恒；递归根与 Job 原子；批次重试不重复扣减。 |
| 搬迁 | 切换前只读旧副本，切换后只认新指针；任何退出都不会回收当前权威副本。 |
| GC/Reset | 有 LIVE/WRITING/活动 I/O 或旧 Fence 时绝不 Reset；不确定结果保持隔离；Dry-run 零写入。 |
| 恢复 | 活动 owner 不被抢占；过期 owner 无法提交；多次恢复收敛到同一状态。 |
| Target | 路径变化不改变永久身份；身份/几何不匹配停止分配；REMOVED 不复活。 |

这些自动化测试只使用临时 MySQL、临时目录、合成设备身份和模拟后端。真实 HM-SMR/ZBD 验收属于
M7，必须单独批准，不能由本矩阵替代。

## 9. M2 Schema 必须表达的约束

M2 至少需要证明以下约束可由 MySQL 8.4 DDL、事务和 Repository 条件更新共同实现：

1. Content `(sha256, size_bytes)` 全局唯一且不可变；
2. ACTIVE Entry 的 `(principal_id, parent_id, normalized_name)` 唯一，包括根的唯一表示；
3. Entry 类型与 `content_id` 的一致性、同 Principal ACTIVE 父目录和根保护；
4. P0 `replica_no=0`、每 Content/generation 唯一，以及一个权威当前 Placement；
5. Extent ordinal 唯一、物理/逻辑长度为正、4096 对齐和计划不可变；跨行覆盖检查由 Repository 完成；
6. 状态、版本、writer owner/expiry、Job owner/expiry 和 Fence 的条件更新；
7. 配额上限、逻辑用量、预占字节/Entry 数非负且事务守恒；
8. 递归删除根与 Job 的唯一稳定关联；
9. Quarantine 每次事故独立、同一 Zone 最多一个未解决轮次；
10. 所有业务实体软删除/保留历史，不使用业务级级联删除；
11. Schema history、迁移前置检查和失败回滚不破坏上述不变量；
12. Reconcile 所需查询有明确索引且不会依赖完整文件路径作为权威。

## 10. 已批准的内部表示

### 10.1 `ZV-D-006`：Zone 状态缓存

**批准结论：持久化非权威、带观察时间与设备几何代次的 Zone observation；分配和 Reset 前始终重新读取
真实设备。**

理由：管理员需要看到容量/Zone 状态及其新鲜度，恢复器需要解释计划时写指针与当前写指针的差异，
而每次页面查询都全盘扫描会放大延迟。持久化 observation 可以支持诊断与漂移检测，但必须与分配
账本、Extent 和 Quarantine 分开；过期 observation 只能展示“上次观察”，不能授权写入或 Reset。

M2 验证要求：用代表性 Zone 数量测试全量/增量扫描时延、数据库写放大和陈旧观察行为；证明缓存
缺失或过期时系统会实时扫描或失败关闭，不会以缓存推断可写容量。

### 10.2 `ZV-D-008`：当前 Placement generation 表示

**批准结论：Content 保存可空的 `active_placement_id` 逻辑指针，Placement 不保存可独立修改的
`is_current` 标志。**

理由：搬迁切换只需在锁定 Content 后原子替换一个指针，崩溃恢复也有唯一裁决点；旧 Placement 在
指针切换前保持权威，切换后才能转 GARBAGE。单独 current flag 容易在多行更新或 MySQL NULL 唯一
语义下产生零个/多个 current 的中间表达。

M2 必须验证：指针引用同一 Content 的 `replica_no=0` LIVE Placement；删除/失败 Content 的指针规则；
循环外键的迁移顺序；并发切换和故障注入；Repository 读取不得回退到“最新 generation”猜测当前值。

## 11. M1 退出检查

M1 于 2026-08-26 经用户批准。退出检查结果如下：

- 本文所有状态都有允许操作、下一状态、失败状态和恢复责任；
- 上传、覆盖、删除、递归删除、搬迁和 GC 的数据库/介质边界完成评审；
- 崩溃矩阵覆盖每个持久化提交点、Lease/Fence 换手和不确定 Reset；
- `ZV-D-006`、`ZV-D-008` 已批准并合并到 PRD/需求基线；M2 仍须验证对应 DDL、性能和故障路径；
- M1 关联需求仍只标为 IN_PROGRESS，不因设计文档存在而声称已实现或验证；
- `git diff --check`、引用检查和 PRD/需求一致性检查通过。
