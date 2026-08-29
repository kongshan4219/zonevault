# 切片 06：设备发现与登记

状态：实现完成，待用户黑盒验收
分支：`feature/slice-06-device-discovery`

## 1. 可行性

**解决的问题。** `/admin/devices` 现在是一个占位页（`web-ui/src/DevicesComingSoon.tsx`）：
标题「设备与 Zone」+ 说明文字「存储后端（Host-Managed SMR/ZBD、`zonefs`）还未实现，设备登记
与 Zone 状态管理会在存储后端就绪之后单独确认原型和交互」，侧栏对应导航项带「即将开放」徽章。
这是切片 04 主动留下的缺口——当时 §1 决策 1 明确否决了「外壳 + 设备/Zone 管理」，理由是「存储
后端尚未实现，设备页只能摆假数据，违反 AGENTS.md §4 的垂直切片原则」。本切片把这个占位换成
真实功能，第一次让 ZoneVault 的 Go 后端读操作系统、认出真实的 HM-SMR 设备。

交付后，管理员能在 Web 上回答三个现在回答不了的问题：**这台机器上有哪些块设备、哪些是
Host-Managed SMR、ZoneVault 认不认这块盘**；对已登记的设备，**它现在挂在哪、zonefs 布局对不
对、ZoneVault 的运行身份能不能写它的 sequential zone**。

**验收环境。** 本机确有一块真实 HM-SMR 盘可供黑盒验收：`/dev/sda`，`HSH721414ALN6M0`，
12.7T，52156 个 256 MiB zone（523 conventional + 51632 sequential），逻辑块 4096 字节，
`max_open_zones=128`；已用 `mkzonefs` 格式化并由 `/etc/fstab`（按
`/dev/disk/by-id/wwn-0x5000cca274c1e7e1`）挂在 `/mnt/smr/sda`，zone 文件属主
`kongshan:smr-storage`、权限 `660`。这块盘同时是本地参考项目 `smr-manager` 的验证盘，本切片
及后续验证全程只读探测，不碰这块盘的挂载状态和数据（第 6 节展开）。

**项目边界。** ZoneVault 定位为面向 Host-Managed SMR/ZBD 和 `zonefs` 的本地 Web 存储管理系统
（AGENTS.md §1），设备发现与登记是这个定位下最基础的能力，不引入新的元数据后端、不新增管理
入口、不改变核心技术选型。视觉方向延续切片 04 §1 决策 2 已确认的原则：只借鉴本地参考项目
`smr-manager`（`/home/kongshan/compat/Documents/project/java/smr-manager/web-ui`）的**布局
骨架**，颜色、字体沿用 ZoneVault 现有 `designs/zonevault/styles.css` token，不换视觉语言。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 存储访问路线 | **zonefs，挂载由运维预先完成**。ZoneVault 只读写已挂载的 `<mount>/seq/N` 文件，不执行 `mount`/`umount` | **裸设备直写**：绕开 zonefs，用 `BLKREPORTZONE`/`BLKRESETZONE` 等 ioctl 直接操作块设备。权限模型确实更干净（一条 udev 规则收敛到位），但要在 ZoneVault 里从零实现 zone 分配器、write pointer 与 MySQL 的一致性对账、崩溃恢复；且必须卸载现有 zonefs，参考验证盘会因此失去 Java 项目的挂载状态。收益（省掉一层文件系统）不足以覆盖这个代价，本轮不做 |
| 2 | 运行时权限 | **不新增任何权限**。发现阶段只读 `/sys/class/block` 与 `/proc/mounts`，二者全局可读；读写走已挂载的 zonefs 路径，服务运行身份只要在设备文件的属组内即可（本机已如此：`kongshan:smr-storage`） | **udev 规则改设备节点属组 + fstab `group` 选项**：曾评估用于支持 ZoneVault 自己执行 mount/umount，但决策 1 排除了这个需求，改属组、改 fstab 都成了不必要的真实环境变更。**sudoers 白名单 `/usr/bin/mount`**：`sudo` 规则无法安全约束 `mount` 的任意参数（`-o`、bind、源/目标都可控），实践上接近于把 root 交出去，本来就该排除 |
| 3 | 格式化（`mkzonefs`）归属 | **留给切片 07**，本切片不做 | **本轮一起做**：`mkzonefs` 本身确实不需要额外提权（只要设备节点写权，`disk` 组已经给了），且已挂载的盘会因 `O_EXCL` 打开失败而天然拒绝格式化，不会误伤参考验证盘。但它是本项目第一个不可逆的真实写入动作（覆盖设备上原有的一切），理应有独立的 dry-run 预览和二次确认设计，且天然依赖本切片先建出的设备表——不应该挤进发现/登记这一步 |
| 4 | 扫描范围 | **列出全部非分区整盘**（`sda`/`sdb`/`nvme0n1`/`nvme1n1` 这类），标出类型（`hm-smr`/`nvme`/`sata`/`other`/`unknown`），HM-SMR 排最前，非 HM-SMR 标为不可登记但仍展示 | **只列 host-managed 设备**：列表更干净，但设备接错、控制器固件不是 HM 模式、或内核未识别出 `zoned` 属性时，管理员面对的是一片空白，无法自行判断"是真的没有这种盘"还是"哪里配错了"。展示全部整盘并标类型，管理员能自己对照 `lsblk` 分辨，参考项目 `smr-manager` 的 `DeviceScanList` 也是这个做法 |

**本切片不做**（明确排除，供后续切片按需引入）：

- 格式化、挂载/卸载（决策 1、3，见上）。
- Zone 使用量统计、Zone 回收、可疑 Zone 隔离——这些服务于真实的数据写入路径，ZoneVault
  目前还没有任何写入功能，现在引入就是为填版面造概念，参考项目 `smr-manager` 的这部分功能
  暂不跟进。
- 设备状态机（`ACTIVE`/`DISABLED`/`REMOVED`）与"系统只允许一个可写设备"的约束——这类约束
  服务于"设备被写入路径实际使用"这件事，本切片的设备表只是身份登记，尚不存在需要保护的写入
  活动。
- 审计日志——ZoneVault 目前没有审计日志基础设施（对照用户管理切片 04/05，管理员的增删改
  操作至今也没有落审计表），不在本切片单独引入。

**连带影响：`docs/DEPLOYMENT.md` 首次创建。** 决策 1 把"挂载"划给了运维，意味着运维必须知道
具体怎么做：`/etc/fstab` 条目怎么写、`mkzonefs` 的 `-o uid=,gid=,perm=` 必须匹配 ZoneVault
的运行身份、`zonevaultd` 该用哪个系统账号和组。这是本条技术路线离不开的配套文档，按 AGENTS.md
§3"每份文档在第一个需要它的切片验收时创建"，本切片验收时建立 `docs/DEPLOYMENT.md`（初版只写
设备相关的这部分内容，不预先覆盖安装、TLS 等尚未涉及的主题）。

**结论：做。** 本轮走到 AGENTS.md §4 的第 1 步（可行性），确认后进入原型设计。

## 2. 原型

新增原型页面 `designs/zonevault/pages/device-console.html`，延续 `designs/zonevault/` 已有的
纯 HTML/CSS/原生 JS 原型形式，复用 `admin-console.html`（切片 04）已确认的外壳骨架（分组
侧栏、定高顶栏、用户下拉）和几乎全部组件类（`.page-header`/`.panel-card`/`.data-table`/
`.tag`/`.dialog-*`），不重新设计后台外壳，只新增本页特有的三类组件：设备身份两行展示
（路径 + WWN）、详情页信息网格 `.desc-grid`、实时校验清单 `.check-list`。侧栏「设备与
Zone」导航项去掉了切片 04 原型里的「即将开放」徽章——历史原型 `admin-console.html` 不回改
（AGENTS.md §3：验收通过的记录留作决策记录），本页是它的下一个状态。

**页面结构：**

```
外壳沿用 admin-console.html（侧栏"用户管理"链到 admin-console.html，"设备与 Zone"为当前页）

设备列表视图（默认）
  页头「设备与 Zone」+ 副标题 + 右上「扫描设备」主按钮
  一张卡片：设备表格（设备[路径+WWN]/型号厂商/容量/Zone 布局/状态/登记时间/操作）
  脚注：说明扫描只读、挂载归运维、格式化留给后续切片、状态列是实时探测不是存储字段
  空态：未登记任何设备，引导去扫描
  加载中 / 加载失败（复用 admin-console.html 已确认的 table-loading/table-error 样式）

设备详情视图（点击列表"详情"进入）
  页头「设备详情」+ 路径副标题 + 右上「返回列表」「重新探测」「取消登记」
  顶部按结果显示 alert：success（正常）/ warning（未挂载）/ danger（布局异常等）
  卡片一「设备信息」：desc-grid 展示身份字段（路径/WWN/序列号/型号/厂商/容量/Zone 大小/
    数量/Max Open Zones/逻辑块大小/登记时间）
  卡片二「运行状态校验」：check-list 五项，逐项 ✓/✕/—（上一项未过时后续项显示"不适用"）：
    挂载状态 → 挂载来源匹配 → 文件系统是否 zonefs → zonefs 布局 → 写入权限
    校验结果不落库，每次进入详情页或点「重新探测」都是新的一次探测

扫描弹窗（模内主从视图，借鉴参考项目 smr-manager 的 DeviceList 扫描交互）
  列表态：全部非分区整盘 + 类型（host-managed 绿色高亮，其余灰底）+ 登记状态
  点「查看」进入选中详情态：
    HM-SMR 且未登记 → 展示完整探测结果 + 「登记此设备」按钮
    非 HM-SMR → 展示基础信息 + 警示"不是 Host-Managed SMR，暂不支持登记"，不出现登记按钮
  空态：未发现块设备
  加载中：扫描中

登记确认弹窗（点"登记此设备"后的二次确认，非表单——身份字段全部来自探测，不需要手填）
取消登记确认弹窗（危险操作，说明"只删数据库记录，不影响设备本身数据"）
```

**场景切换条覆盖的状态（14 个）：** 正常态·设备列表、空态·未登记设备、加载中、错误·加载
失败、弹窗·扫描结果、弹窗·扫描中、弹窗·未发现块设备、弹窗·详情可登记、弹窗·详情不可登记、
弹窗·登记确认、弹窗·取消登记确认、详情·校验通过、详情·未挂载、详情·布局异常。数量比切片 04
的 10 个多，是本切片"实时校验"这个核心价值决定的——挂载/文件系统/布局/权限四项校验会独立
失败，每一种组合都值得在原型阶段过一遍，原型阶段返工成本最低（AGENTS.md §4）。

**设计取舍：**

| 决策点 | 选定方案 | 理由 |
| :--- | :--- | :--- |
| 设备身份的两行展示 | 表格和详情页都是"路径（主，mono）+ WWN（副，muted、更小字号）" | 直接把可行性阶段的"身份锚点用 WWN，不用 `/dev/sdX`"这条技术决策变成用户能看见的界面事实——路径会因插拔顺序变，WWN 不会，两者都露出，管理员才知道系统认的是哪个 |
| 校验清单用固定五项 checklist，不用参考项目的 `warnings: string[]` | 挂载状态/挂载来源/文件系统/布局/权限,五项固定,失败即时停止判断下游 | 本切片校验项是封闭且已知的集合（第 1 节范围已定），做成清单比自由格式的警告列表更直观，且能表达"级联依赖"——未挂载时,后面几项本来就无法判断,不是"也失败了" |
| 登记不用表单 | 点「登记此设备」直接二次确认,不需要手填任何字段 | 参考项目 smr-manager 的登记表单要填挂载点、Zone geometry 等,是因为它把这些当业务字段收；本切片决定"不存挂载状态、身份字段全部来自实时探测"，登记动作就只剩"要不要把这份探测结果存进去"，做成表单反而是无意义的确认步骤 |
| 表格不做筛选栏和分页 | 设备表直接展示全部已登记行 | 物理设备数量受硬件数量硬约束，不会出现类似用户表那样的百级增长，筛选/分页在当前范围内没有真实价值,先不做,需要时再加 |
| 扫描弹窗保留"列表→选中详情"的模内主从结构 | 沿用参考项目 smr-manager `DeviceList` 的扫描交互 | 一次扫描往往有好几块盘,列表让管理员先看全貌、按类型识别哪块能用,点进详情才看到完整探测信息,避免表格塞进太多列 |

**原型确认结论（2026-08-29，用户确认）：** 用户走查全部 14 个场景后回复「原型没有问题」，
外壳结构、列表/详情两视图、扫描弹窗的主从交互、三个弹窗均按本节设计确定，进入下一步
（字段与状态）。

## 3. 字段与状态

设计字段时核实了两处原型阶段没有深究、但会直接影响接口/数据设计的技术细节，在本节一并
定下来，不留到实现阶段再发现。

### 3.1 稳定身份锚点：字段来源与总线差异

可行性阶段定的"锚点用 WWN、不用 `/dev/sdX`"，具体怎么取，本机实测两种总线路径不同：

| 总线 | sysfs 路径 | 本机实测值 |
| :--- | :--- | :--- |
| SCSI/ATA（`sda`） | `device/wwid` | `naa.5000cca274c1e7e1` |
| NVMe（`nvme1n1`） | `wwid`（**顶层**，不在 `device/` 下） | `nvme.1f40-4141...` |

两条路径格式差异很大（`naa.`/`t10.`/`eui.`/`nvme.` 等前缀），`udevadm` 会把它们转换成
`wwn-0x...` 这种统一好看的展示形式，但那是 `udevadm` 自己的转换规则——本切片不调用任何外部
命令（第 1 节决策 2），不重新实现这套转换逻辑，避免转换算法本身出错。**决定：字段
`deviceId` 存原始 sysfs 值，原样展示，不做 `wwn-0x` 风格的美化。**

（原型 `device-console.html` 里展示的 `wwn-0x5000cca274c1e7e1` 是设计阶段的示意值，真实
实现会显示 `naa.5000cca274c1e7e1`。这只是字符串外观的差异，不影响原型已确认的布局和交互
结构，不需要为此重新走查原型。）

`deviceId` 取值规则：优先读 `wwid`（按总线取对应路径），为空或不存在时回退读
`device/serial`（为空时再按已有的 VPD page 0x80 解析规则兜底，见第 1 节技术设计）。
**两者都取不到时拒绝登记**——见 3.4 节。

### 3.2 已登记设备：登记时写入的身份字段

登记时把探测到的身份一次性写入，此后不再变化（要变更须取消登记后重新登记）：

| 字段 | 说明 |
| :--- | :--- |
| `id` | 登记记录的主键，登记时分配 |
| `deviceId` | 稳定锚点，见 3.1 |
| `devicePath` | 登记时刻探测到的路径（如 `/dev/sda`），**只是这一列在数据库里存的初始值**，不作身份判定 |
| `serial` | 序列号 |
| `model` / `vendor` | 型号 / 厂商 |
| `capacityBytes` | 容量（`size` × 512） |
| `zoneSizeBytes` | Zone 大小（`chunk_sectors` × 512） |
| `nrZones` | Zone 数量 |
| `maxOpenZones` | 最大同时打开 Zone 数 |
| `logicalBlockSize` | 逻辑块大小 |
| `registeredAt` | 登记时间 |

**API/UI 展示的 `devicePath` 不等于数据库这一列的值，是它和 3.3 节实时探测结果的合成**：
设备当前还能定位到（`status != missing`）时，展示实时解析出的当前路径（可能和登记时不同——
插拔顺序变化，同一块盘换了盘符，`deviceId` 不变但 `/dev/sdX` 变了）；只有 `status ==
missing`（设备彻底找不到了）时才展示数据库里存的这个登记时旧值，作为"至少还能告诉你它曾经
叫什么"的兜底。这条规则的落脚点是"这一列什么时候该被当真"，不是"这一列存什么"——数据库
永远只存登记时的值，变的是接口返回哪一个。

### 3.3 派生状态：设备整体状态（每次请求实时计算，不是存储字段）

原型详情页的校验清单原本设计了五项，其中「挂载来源匹配」核实的是"反过来按挂载点查，源
设备是不是这一块"——这个检查在参考项目 `smr-manager` 里有意义，因为它的挂载点是用户手填
的字段，需要反向核实用户填得对不对。**本切片没有这个字段**（第 1 节决策：不存挂载状态），
探测流程从来都是"按设备正着查 `/proc/mounts`"，不存在方向不一致的可能，这一项检查是多余
的。**决定：校验清单从五项精简为四项**，不影响已确认的原型交互结构（清单本来就是逐项
渲染，减一项不改变布局和组件）。

设备整体状态按下列顺序逐级判定，某一级不通过则状态确定、后续级别在 UI 上显示"不适用"：

| 顺序 | 检查 | 不通过时的状态 |
| :-- | :--- | :--- |
| 0 | 按 `deviceId` 能否在 `/sys/class/block` 下重新定位到某个设备节点 | `missing`（设备缺失：可能被拔出，或路径变了但 `deviceId` 也变了——理论上不该发生，除非硬件本身被更换） |
| 1 | 该设备当前路径是否作为某一行的挂载源出现在 `/proc/mounts` | `unmounted`（未挂载） |
| 2 | 挂载点的文件系统类型是否是 `zonefs` | `not-zonefs`（不是 zonefs） |
| 3 | `<mount>/seq` 是否存在且为目录；`<mount>/cnv` 若存在必须是目录 | `bad-layout`（zonefs 布局异常） |
| 4 | `<mount>/seq` 下是否存在至少一个服务运行身份可写（`access(2)`）的常规文件 | `not-writable`（不可写） |
| — | 以上全部通过 | `ok`（正常） |

第 4 项不排除 zone 0——参考项目排除 zone 0 是它自己"zone 0 不在业务分配范围"的业务规则，
ZoneVault 目前没有任何 zone 分配逻辑，不该照搬这条假设。

`missing` 状态下，`devicePath` 展示登记时保存的最后已知路径并加"当前无法定位"提示，其余
四项检查全部显示"不适用"（不是又失败一次，是根本无法探测）。原型未演示这个状态（三个示例
设备都能定位到），但清单的渲染逻辑是通用的（不适用态已经在"未挂载"场景里出现过一次），
不需要为此新增原型场景或重新走查。

### 3.4 扫描结果字段

沿用第 1 节已定的宽松扫描逻辑，遍历 `/sys/class/block` 时顺带读 `deviceId`（3.1 的来源，
读取本身代价很小，不违反"任一项读失败就整体降级"的宽松原则——`deviceId` 读失败时该行
`registered` 直接判 `false`，不影响其它字段展示）：

| 字段 | 说明 |
| :--- | :--- |
| `devicePath` | 当前路径 |
| `type` | `hm-smr` / `nvme` / `sata` / `other` / `unknown`（判定规则见第 1 节决策 4） |
| `model` | 型号，读取失败时空字符串 |
| `capacityBytes` | 容量，读取失败时 `0` |
| `registered` | 按 `deviceId` 和已登记表比对得出，不按 `devicePath`（路径会变，`deviceId` 不会） |

### 3.5 探测详情字段（扫描弹窗"查看"某一行后展示的严格探测结果）

在 3.4 的基础上，对选中设备额外读取 `serial`、`vendor`、`zoneSizeBytes`、`nrZones`、
`maxOpenZones`、`logicalBlockSize`，以及当前挂载点（探测得到，供管理员核对，不是要填的
字段）。

**新边界情况（原型未覆盖，本节补充）：** 若 `type != "hm-smr"`，或 `deviceId` 和
`serial` 都取不到（3.1 兜底失败），「登记此设备」按钮均不出现/禁用，原因文案分别是
"此设备不是 Host-Managed SMR，ZoneVault 暂不支持登记"（原型已有）和"无法获取该设备的
稳定标识，暂不能登记"（原型未演示，实现时补齐即可，属于禁用态文案的自然扩展，不改变
弹窗的交互结构，不需要回原型阶段重新走查）。

### 3.6 登记

写入 3.2 的全部字段。判重规则：按 `deviceId` 而不是 `devicePath` 判断是否已登记过（同一块
盘换了盘符不应该能重复登记）。

**登记请求同时携带 `devicePath` 和管理员在探测详情里看到的 `deviceId`**（用户确认，
2026-08-29）：服务端登记时按 `devicePath` 重新探测，但同时要求这次探测得到的 `deviceId`
必须等于请求里携带的值，不等则拒绝——这防的是"扫描/探测和点击登记之间，这个盘符对应的
物理设备变了"（例如管理员在看探测详情的当口，热插拔换了一块盘，两者恰好用了同一个盘符）。
不这样做的话，服务端重新探测本身只能保证"读到的是当下这个盘符的最新数据"，保证不了"这
和管理员刚才在弹窗里确认的是同一块物理盘"。详见第 4 节接口设计。

### 3.7 取消登记

物理删除该条记录，不做软删除——本切片没有产生任何依赖这条记录的下游数据（Zone 使用记录、
审计日志等都不在本切片范围，见第 1 节"本切片不做"），没有需要保留删除痕迹的理由。取消登记
后可以用同一块盘的 `deviceId` 重新扫描登记。

## 4. 接口

新增一组接口，前缀 `/api/v1/admin/devices`，复用 [HTTP_API.md §5](../HTTP_API.md) 已确认
的通用约定（JSON、统一错误信封、`zv_session` Cookie 鉴权）和这组接口共有的
`requireAdmin` 鉴权（401 `NOT_AUTHENTICATED` / 403 `FORBIDDEN`，以下各节不再重复列出）。

**倒推接口时补了一个原计划没有的端点。** 原计划只有一个"扫描"端点，但扫描弹窗的"查看"
动作（3.5 节"探测详情字段"）需要对单个设备做严格探测（读 `serial`/`zoneSizeBytes`/
`nrZones` 等一整套字段），这些字段没有必要在扫描全部设备时就都读一遍——这正是第 1 节
决策 4 定下的"宽松扫描 + 严格探测"两层架构，两层就该是两个端点，不该揉进一个。补的是
`GET .../devices/probe`。

设备资源用 `id`（`BIGINT`）定位，和用户管理组的既定约定一致（[04-admin-console.md
§5](04-admin-console.md)）。

### `GET /api/v1/admin/devices/scan`

宽松扫描，无查询参数。遍历一次 `/sys/class/block`，不落库。

成功响应 `200`：

```json
{
  "items": [
    { "devicePath": "/dev/sda", "type": "hm-smr", "model": "HSH721414ALN6M0",
      "capacityBytes": 14000000000000, "registered": true },
    { "devicePath": "/dev/sdb", "type": "sata", "model": "SSD",
      "capacityBytes": 64023257088, "registered": false }
  ]
}
```

`/sys/class/block` 本身不存在或无法列出时，返回 `200 { "items": [] }` 而不是错误——参考
[3.4 节](#34-扫描结果字段)"任一项读失败降级，不整体报错"的同一条原则，向上收敛到目录级别；
UI 上呈现为"未发现块设备"这个已有的空态，不是新错误态。无其它失败响应。

### `GET /api/v1/admin/devices/probe`

严格探测单个路径，查询参数 `devicePath`（必填），不落库。

成功响应 `200`：

```json
{
  "devicePath": "/dev/sde", "type": "hm-smr", "deviceId": "naa.5000cca274c1e7e2",
  "serial": "VFG45YYD", "model": "HSH721414ALN6M0", "vendor": "ATA",
  "capacityBytes": 14000000000000, "zoneSizeBytes": 268435456,
  "nrZones": 52156, "maxOpenZones": 128, "logicalBlockSize": 4096,
  "mountPoint": null, "registered": false
}
```

`type != "hm-smr"` 或 `deviceId`/`serial` 均取不到时**不算错误**，正常返回探测到的字段
（`hm-smr` 判定失败时 `zoneSizeBytes` 等 Zone 相关字段为 `0`）——前端据此禁用"登记此设备"
按钮（3.5 节两条禁用原因），真正的拒绝在登记接口做（见下）。

失败响应：

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `devicePath` 为空 |
| 404 | `DEVICE_NOT_FOUND` | `devicePath` 在 `/sys/class/block` 下找不到对应设备（扫描后设备被拔出的竞态） |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### `GET /api/v1/admin/devices`

已登记列表，无查询参数（第 2 节原型决策：物理设备数量小，不做筛选/分页）。每一行的
`status` 都是本次请求实时判定的结果（3.3 节六值）。

成功响应 `200`：

```json
{
  "items": [
    { "id": 1, "deviceId": "naa.5000cca274c1e7e1", "devicePath": "/dev/sda",
      "serial": "VFG45YYC", "model": "HSH721414ALN6M0", "vendor": "ATA",
      "capacityBytes": 14000000000000, "zoneSizeBytes": 268435456,
      "nrZones": 52156, "maxOpenZones": 128, "logicalBlockSize": 4096,
      "registeredAt": "2026-08-29T10:52:00Z", "status": "ok" }
  ]
}
```

失败响应：仅 `500 INTERNAL_ERROR`（数据库错误）。

### `POST /api/v1/admin/devices`（登记）

请求：`{ "devicePath": "/dev/sde", "deviceId": "naa.5000cca274c1e7e2" }`——除路径外只多带
一个 `deviceId`，其余身份字段（型号、容量、Zone 数量等）都不传，服务端重新探测得到（3.6
节：登记不是表单，避免信任客户端在扫描时读到的旧值）。`deviceId` 是探测详情响应里已经带的
字段（`GET .../devices/probe`），前端不需要额外请求就能拿到，只是原样带回来。

服务端处理顺序：按 `devicePath` 重新探测 → 校验 `queue/zoned == host-managed` → 校验能
取到 `deviceId`（3.1 节回退规则）→ **核对这次探测到的 `deviceId` 是否等于请求携带的值**
（3.6 节：防止扫描/探测之后设备被换过）→ 按 `deviceId` 查重 → 写入。

成功响应：`201`，响应体形状同 `GET /devices` 的 `items[]` 元素（含新分配的 `id` 和登记
瞬间的 `status`）。

失败响应：

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | `devicePath` 或 `deviceId` 为空，或请求体不是合法 JSON |
| 404 | `DEVICE_NOT_FOUND` | 重新探测时 `devicePath` 找不到对应设备 |
| 400 | `NOT_HOST_MANAGED` | 重新探测得到 `queue/zoned != host-managed` |
| 400 | `DEVICE_ID_UNAVAILABLE` | 重新探测的 `deviceId`（3.1 节）和 `serial` 均取不到，没有可用于登记的稳定标识 |
| 409 | `DEVICE_IDENTITY_MISMATCH` | 重新探测得到的 `deviceId` 与请求携带的不一致——这个盘符现在对应的物理设备变了，不是管理员在探测详情里确认的那一块 |
| 409 | `DEVICE_ALREADY_REGISTERED` | 该 `deviceId` 已登记过（3.6 节：判重按 `deviceId`，不按路径） |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### `GET /api/v1/admin/devices/{id}`

详情，实时判定 3.3 节六值状态和四项校验清单。

成功响应 `200`（在列表项形状基础上追加 `mountPoint` 和 `checks`）：

```json
{
  "id": 1, "deviceId": "naa.5000cca274c1e7e1", "devicePath": "/dev/sda",
  "serial": "VFG45YYC", "model": "HSH721414ALN6M0", "vendor": "ATA",
  "capacityBytes": 14000000000000, "zoneSizeBytes": 268435456,
  "nrZones": 52156, "maxOpenZones": 128, "logicalBlockSize": 4096,
  "registeredAt": "2026-08-29T10:52:00Z", "status": "ok",
  "mountPoint": "/mnt/smr/sda",
  "checks": {
    "mounted":  { "ok": true, "detail": "已挂载于 /mnt/smr/sda" },
    "zonefs":   { "ok": true, "detail": "文件系统为 zonefs" },
    "layout":   { "ok": true, "detail": "seq/ 目录正常，cnv/ 目录正常" },
    "writable": { "ok": true, "detail": "seq/ 下至少一个 zone 文件对当前服务身份可写" }
  }
}
```

`checks` 四项对应 3.3 节判定顺序；某一项 `ok: null` 表示"上一项未通过，不适用"（对应原型
的"—"图标），`detail` 固定文案"上一项未通过，暂无法判断"。`status = "missing"` 时
`devicePath` 回退展示登记时的最后已知路径，`mountPoint` 为 `null`，`checks` 四项全部
`ok: null`。

失败响应：

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `DEVICE_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

### `DELETE /api/v1/admin/devices/{id}`（取消登记）

无请求体。成功 `200 {}`。物理删除（3.7 节），不做软删除。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `DEVICE_NOT_FOUND` | `{id}` 不存在 |
| 500 | `INTERNAL_ERROR` | 数据库或其它服务端内部错误 |

## 5. 数据

新增 `internal/migrate/sql/0005_devices.up.sql`（下一个连续编号，一张表一个文件，遵循
[SCHEMA.md §2](../SCHEMA.md) 已确认的变更方式）。只存 3.2 节定的登记身份字段——不存挂载
点、不存文件系统类型、不存任何校验结果，那些全部实时探测（第 1 节决策：不存挂载状态）。
没有 `updated_at`：登记后这些字段永不更新，要变更只能取消登记重新登记（3.6/3.7 节），
不存在"这一行被改过"的场景。

```sql
CREATE TABLE IF NOT EXISTS `devices` (
  `id`                  BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '设备主键',
  `device_id`           VARCHAR(255)    NOT NULL COMMENT '稳定身份锚点:优先取 sysfs wwid 原始值(总线不同格式不同,不做归一化),取不到时回退设备序列号;登记后不再变化',
  `device_path`         VARCHAR(255)    NOT NULL COMMENT '登记时刻探测到的设备路径,如 /dev/sda;仅供人读,不作身份判定,设备当前定位不到时用作兜底展示',
  `serial`              VARCHAR(255)    NULL COMMENT '序列号,探测不到时为 NULL',
  `model`               VARCHAR(255)    NULL COMMENT '型号,探测不到时为 NULL',
  `vendor`              VARCHAR(255)    NULL COMMENT '厂商,探测不到时为 NULL',
  `capacity_bytes`      BIGINT UNSIGNED NOT NULL COMMENT '容量(字节),来自 size × 512',
  `zone_size_bytes`     BIGINT UNSIGNED NOT NULL COMMENT 'Zone 大小(字节),来自 chunk_sectors × 512',
  `nr_zones`            INT UNSIGNED    NOT NULL COMMENT 'Zone 数量',
  `max_open_zones`      INT UNSIGNED    NOT NULL COMMENT '最大同时打开 Zone 数',
  `logical_block_size`  INT UNSIGNED    NOT NULL COMMENT '逻辑块大小(字节)',
  `registered_at`       DATETIME(3)     NOT NULL COMMENT '登记时间(UTC)',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_devices_device_id` (`device_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='已登记的存储设备:仅记录身份,不记录挂载状态——挂载点/文件系统/写入权限等均为实时探测,不落库';
```

**字段取舍：**

| 决策 | 理由 |
| :--- | :--- |
| `device_id` 用 `UNIQUE KEY`，不是普通索引 | 3.6 节判重规则（按 `deviceId` 而非路径）需要数据库兜底，不能只靠应用层查重——和 `users.uq_users_username` 同一个思路 |
| `serial`/`model`/`vendor` 允许 `NULL`，不用空字符串占位 | 这三个字段代表"探测不到"，`NULL` 比空字符串语义更准确，和 `users.locked_until`/`last_login_at` 用 `NULL` 表示"没有这回事"是同一种约定，不新发明一套 |
| `device_id` 不做归一化处理，原样存 sysfs 值 | 3.1 节已确认：不重新实现 `udevadm` 的 `wwn-0x...` 转换算法，直接存 `naa.5000cca274c1e7e1` 这类原始值 |
| 无 `CHECK` 约束 | `users.state` 的 `CHECK` 约束了枚举值；本表没有枚举字段，数值字段的合法性由服务端在写入前的探测校验保证（第 4 节：`NOT_HOST_MANAGED`/`DEVICE_ID_UNAVAILABLE` 已经在写入前拦掉不合法的探测结果），不重复加数据库层数值校验 |
| 无软删除标记 | 3.7 节：取消登记物理删除，没有下游数据依赖这条记录的历史 |

**列表/详情查询**（`status` 和 `checks` 不来自这张表，是 Go 代码拿到 `device_path` 后
现场探测出来的，见第 1 节 `internal/storage` 包设计）：

```sql
SELECT id, device_id, device_path, serial, model, vendor,
       capacity_bytes, zone_size_bytes, nr_zones, max_open_zones,
       logical_block_size, registered_at
FROM devices
ORDER BY registered_at ASC, id ASC
```

**登记**：

```sql
INSERT INTO devices
  (device_id, device_path, serial, model, vendor,
   capacity_bytes, zone_size_bytes, nr_zones, max_open_zones,
   logical_block_size, registered_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
```

唯一键冲突（`uq_devices_device_id`）映射为 `409 DEVICE_ALREADY_REGISTERED`（第 4 节）。

**取消登记**：`DELETE FROM devices WHERE id = ?`。

## 6. 实现与自验证记录

**实现范围。** 按第 4/5 节接口和数据设计原样实现，未偏离：

- `internal/migrate/sql/0005_devices.up.sql`：第 5 节 DDL 原样落地。
- 新包 `internal/storage`：`Scanner`（`SysBlockRoot`/`ProcMountsPath` 可注入）实现
  `Scan`（宽松扫描）、`Probe`（严格探测，含 3.1 节总线相关的 `deviceId` 取值规则和
  VPD page 0x80 兜底解析）、`CheckDeviceStatus`（3.3 节六值状态与四项校验清单）。
  只用 `os`/`path/filepath`/`bufio`/`strconv`/`strings` 标准库和一个新增直接依赖
  `golang.org/x/sys/unix`（`Faccessat`，用于 3.3 节第 4 级写权限检查的
  `access(2)` 语义，不用 `os.OpenFile`）；零 `os/exec`。
- 新包 `internal/devices`：`Service{DB, DevicesTable, Storage, Now}`，shape 对齐
  `auth.Service`，实现 `ScanDevices`/`ProbeDevice`/`ListDevices`/`GetDevice`/
  `RegisterDevice`/`UnregisterDevice`，登记流程严格按第 4 节"重新探测 → 校验
  host-managed → 校验 deviceId 可用 → 核对身份一致 → 按 deviceId 查重 → 写入"的
  顺序实现。
- `internal/httpapi/device_handlers.go` + `server.go` 路由注册：六个接口全部
  `requireAdmin`；`NewMux` 签名新增 `devicesService *devices.Service` 参数，
  `cmd/zonevaultd/main.go` 相应更新。
- 前端：`web-ui/src/DeviceManagementPage.tsx` 替换 `DevicesComingSoon.tsx`（已删除，
  连带清理其专属且不再被引用的 `.coming-soon*` CSS），`App.tsx` 路由切换，
  `AdminLayout.tsx` 去掉设备与 Zone 导航项的"即将开放"徽章；`web-ui/src/api.ts`
  新增 `scanDevices`/`probeDevice`/`listDevices`/`registerDevice`/
  `getDeviceDetail`/`unregisterDevice` 六个类型化函数；`web-ui/src/styles.css`
  按原型 `device-console.html` 补齐 `.id-stack`/`.desc-grid`/`.check-list`/
  `.dialog-wide`/`.scan-detail-grid`/`.type-hm-smr`/`.target-path` 等本页专属
  类，以及原来缺失的 `.alert.success`（原型所在的 `designs/zonevault/styles.css`
  已有，`web-ui/src/styles.css` 之前没跟进）。

**Go 测试（三档，均通过）：**

1. `internal/storage`：21 个用例，全部用 `t.TempDir()` 搭建的合成
   `/sys/class/block`/`/proc/mounts` 目录树，零真实设备——覆盖扫描的类型判定
   与降级、`deviceId` 三种取值来源（`device/wwid` 优先、顶层 `wwid` 次之、
   `device/serial` 兜底）、VPD page 0x80 解析的正常/异常输入、六值状态机的每一级
   短路（`missing`/`unmounted`/`not-zonefs`/`bad-layout`/`not-writable`/`ok`）、
   `cnv/` 缺失时不算异常、`seq/` 下子目录不计入可写文件判断。
2. `internal/devices`：18 个用例，针对 `config.json` 配置的真实 MySQL、
   `zvtest_<pid>_<n>_` 前缀的 `devices` 表运行，`Storage` 注入指向
   `t.TempDir()` 合成树（同样零真实设备）——覆盖登记成功、四种拒绝分支
   （非 host-managed、`deviceId` 两者皆取不到、身份不一致、路径找不到）、
   数据库唯一键冲突映射、扫描/探测的 `registered` 派生、列表状态实时计算
   （含"设备被拔出后状态变 `missing`，但 `devicePath` 仍展示登记时的值"和
   "设备换了盘符但仍找得到时，展示的是实时解析出的当前路径，不是登记时的
   旧值"这两条 3.2/3.3 节的关键行为——后一条是实现完成后复核时补的用例，
   见下方"实现后复核"）、详情校验清单、取消登记后可重新登记同一
   `deviceId`。
3. `internal/httpapi`：新增 16 个用例（`device_handlers_test.go`），同样对
   `zvtest_` 前缀表运行，覆盖鉴权（未登录 401、非管理员 403）、六个接口的
   成功路径和全部失败分支、以及一个专门针对真实 `NewMux` 返回的 mux
   （不是直接调用 handler）的用例，验证 `GET .../devices/scan` 与
   `GET .../devices/probe` 这两个字面量路径不会被
   `GET .../devices/{id}` 的通配符抢先匹配——Go 1.22+ ServeMux
   的"同位置字面量优先于通配符"规则在这组新路由上按预期生效。
4. `env GOCACHE=/tmp/zonevault-go-build-cache go test ./...` 全量通过，无回归。
5. `npm --prefix web-ui run build`、`npm --prefix web-ui run lint` 均通过，
   零警告。
6. `go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd` 通过。
7. `go mod tidy` 后 `golang.org/x/sys` 从间接依赖变为直接依赖（顶部
   `require` 块新增一行），符合本节实现前置说明"这属于预先批准的依赖，
   构建/测试过程中更新 `go.mod`/`go.sum` 是预期行为"。

**实现后复核，修了一处偏离设计的行为。** 实现完成后复核代码时发现
`internal/devices.ListDevices`/`GetDevice` 把 `RegisteredDevice.DevicePath`
固定成了数据库存的登记时旧值，任何状态下都不用 `storage.CheckDeviceStatus`
已经算出的实时路径——这和 3.2 节"设备找不到时用作兜底展示"的字面意思矛盾
（"兜底"只应该在找不到时生效，找得到时应该展示真实当前路径），也和这个切片
反复强调的"状态是实时探测，不是数据库字段"这条原则不一致：一块盘换了盘符后
依然能被正确追踪（这正是用 `deviceId` 当身份锚点要解决的场景），但列表和
详情页会一直显示它登记时的旧路径，管理员拿这个路径去核对 `lsblk` 时会看到
错误信息。实现该注意到这处矛盾但没有解决，在自己的报告里作为"设计文档未
明确讨论的边缘情况"提了出来——已按 3.2 节字面意思修正：设备能定位到时展示
`CheckDeviceStatus` 返回的当前路径，只有 `missing` 时才落回数据库里的旧值
（`CheckDeviceStatus` 本身在 `missing` 分支返回的就是这个旧值，两个分支
其实是同一段代码，改动只是"调用方不再丢弃这个返回值"）。已把 3.2 节的表述
改得更明确，并在 `internal/devices/registry_test.go` 补了
`TestListDevicesShowsCurrentPathWhenDeviceRelocated` 覆盖这个具体场景，修复
后全量 `go test ./...`、`go vet ./...` 重新跑过，无回归。

**真实环境黑盒走查（2026-08-29）。** 没有用未连接任何服务的静态截图代替，
而是像切片 04 一样起了一个真实绑定 `internal/httpapi` + `internal/webui`
（含 SPA fallback）的临时服务：`config.json` 配置的真实 MySQL、
`zvtest_e2e_<pid>_` 前缀的 `users`/`sessions`/`devices` 三张表（用嵌入的
0001/0004/0003/0005 迁移原样建出，和生产 schema 一致），表里插入一个这次验证
专用的管理员账号 `e2e_admin`（本次验证生成的密码，不是任何真实账号）；服务
的 `internal/storage.Scanner` 未做任何注入，走的是真实的
`/sys/class/block`、`/proc/mounts`。用无头 Chrome（系统 `google-chrome`
二进制 + Playwright 驱动，`http://127.0.0.1:18080`）走了一遍完整交互并逐屏
截图：

登录页 → 登录成功进首页 → 后台设备与 Zone（真实空态：这台机器当时还没登记
任何设备）→ 点「扫描设备」（真实结果：`/dev/sda` 判定为 `host-managed`、
12.7 TiB，`/dev/sdb` 判定为 `sata`，`/dev/nvme0n1`/`/dev/nvme1n1` 判定为
`nvme`，和第 1 节记录的本机真实硬件一致）→ 点 `/dev/sda` 一行「查看」进入扫描
详情（真实探测值：`naa.5000cca274c1e7e1`、`HSH721414ALN6M0`、`ATA`、
`VFG45YYC`、52,156 × 256 MiB、Max Open Zones 128、当前挂载点
`/mnt/smr/sda`——3.1 节确认过的"不做 `wwn-0x` 美化，原样显示 sysfs 值"在这里
是真实生效的，不是文档描述）→ 点「登记此设备」→ 登记确认弹窗 → 确认登记
（真实写入 `zvtest_e2e_` 前缀的 `devices` 表，返回 `201`，列表显示"正常"）→
点「详情」进入设备详情页（顶部 success alert，运行状态校验四项全部
✓：已挂载于 `/mnt/smr/sda`、文件系统为 zonefs、`seq/`/`cnv/` 目录均正常、
`seq/` 下至少一个 zone 文件对当前服务身份可写——这四项全部是对这块真实
HM-SMR 盘、真实 zonefs 挂载点的实时探测结果，不是预置数据）→ 点「取消登记」→
取消登记确认弹窗 → 确认取消登记（真实从 `devices` 表删除该行，列表回到空态）。
10 张截图逐屏核对，UI 结构、文案、状态展示均和 `designs/zonevault/pages/
device-console.html` 已确认的原型一致（唯一差异是 §3.1 节已经预告过的
`naa.5000cca274c1e7e1` 替代示意用的 `wwn-0x...`，不算偏差）。

验证过程中还用 `curl` 直接打过一遍全部六个接口作为 UI 走查之外的独立交叉检查
（登录、`scan`、`probe`、`POST` 登记、`GET {id}`、`DELETE {id}`），行为和上面
UI 走查完全一致。

**清理与真实数据核对。** 走查结束后删除了 `zvtest_e2e_<pid>_` 前缀的
`users`/`sessions`/`devices` 三张表；核对 `config.json` 配置的真实
`users` 表 4 行、`sessions` 表 3 行、`schema_migrations` 表 5 行
（`0000`–`0004`）——这次验证全程没有对不带前缀的真实业务表做任何写入，
真实 `devices` 表也确认尚不存在（0005 迁移只在 `zvtest_` 前缀表上跑过，没有
对真实数据库执行过，属于用户自己运行 `zonevaultd` 时才会应用的正式变更，
符合 AGENTS.md §6）。验证用的临时服务进程（`cmd/e2etmp`）、清理脚本
（`cmd/e2ecleanup`）和构建出的临时二进制在提交前已经整个删除，不出现在这次
提交里。

**真实环境边界（AGENTS.md §6，精确说明）：**

- 只读过：本机真实 `/sys/class/block`（含 `/dev/sda` 的 `queue/*`、
  `device/*`、`size`、`wwid`）、真实 `/proc/mounts`、已挂载的真实 zonefs 目录
  `/mnt/smr/sda`（含 `seq/`/`cnv/` 目录列表，以及对 `seq/0` 等文件的
  `access(2) W_OK` 检查——这个检查本身不打开、不写入文件）。
- 写过的东西全部限定在 `zvtest_e2e_<pid>_` 前缀的 MySQL 表（本次验证自建、
  验证完已删除),以及本地 `build/` 目录下的可执行文件（已加入
  `.gitignore`，且本次的临时验证二进制已额外手动删除）。
- 没有对任何真实块设备执行过写入、挂载、卸载、`mkzonefs`、`blkzone reset`、
  格式化、`/etc/fstab` 修改;没有碰过真实 `users`/`sessions`/
  `schema_migrations` 表的任何一行;没有对 `config.json` 指向的正式数据库
  执行过 0005 迁移。

**未覆盖：**

- 黑盒验收标准本身仍需要用户从普通管理员视角亲自操作确认——本节的走查用的
  是这次验证专门创建的 `e2e_admin` 临时账号，不是用户自己的账号，也没有
  在用户真正会用的生产配置或已有数据上跑过。
- `missing`（设备被拔出）和"挂载了但布局异常"这类需要真的改变一块物理设备
  状态才能触发的场景，黑盒走查没有覆盖——`internal/storage`/`internal/devices`
  的单元测试用合成目录树覆盖了这些分支，真实黑盒环境下没有再制造一次硬件层面
  的异常去验证。
- `docs/DEPLOYMENT.md` 按 AGENTS.md §3 和第 1 节"连带影响"的既定安排，留给
  用户黑盒验收通过之后的回写步骤一起创建，本轮不创建；`docs/HTTP_API.md`、
  `docs/SCHEMA.md` 同样留到那一步再同步。
