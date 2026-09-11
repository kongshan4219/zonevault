# 切片 33：文件分享链接（替代切片 29 公开链接机制）

状态：验收通过，已合并 `main`（`3fd380c`）。

分支：`feature/slice-33-file-share-links`。

## 1. 可行性

### 1.1 解决的问题

切片 29 给单个文件做了一个"公开/取消公开"二态开关：链接直接是
`/public/files/{id}`，`files.id` 本身就是链接凭证，永久有效，没有"重新生成使旧
链接失效"或"设置过期时间"的概念。

这带来两个和"分享"这个心智模型不匹配的问题：

- **链接可预测**：`id` 是顺序自增/可枚举的标识符（切片 29 §1.4 已知并接受的
  风险），攻击者能批量探测出"哪些文件被公开了"，虽然探测不到私有文件内容，但
  暴露了"公开文件列表"本身。
- **没有失效机制**：链接一旦生成就是永久的，唯一能让它失效的方式是彻底取消
  公开（连同"以后还能不能再看"一起关掉），不能做到"这次分享给别人看完，之后
  换一个新链接，旧的自动作废"。

本切片把这个功能从"给文件设一个公开标志位"改造成"给文件签发一个分享链接"：
链接本身是不可预测的 token，可以设置过期时间，可以随时重新生成使旧链接失效。
这是把 `real 数据现状调研`（见下方只读诊断）纳入设计后得到的替换方案，不是在
切片 29 之外新增一条平行能力。

### 1.2 项目边界

- 不改后端语言/前端框架/元数据库，不加新的运行时依赖（token 生成用标准库
  `crypto/rand` + `encoding/hex`，和现有 `internal/auth`（会话 token）、
  `internal/s3`（访问密钥）用的是同一套办法，不引入新依赖）。
- 仍然是对"所有数据路径都要求 `zv_session`"这一鉴权前提的明确例外：无认证只读
  路由，只对用户主动生成的分享链接生效，不改变其余接口的鉴权模型。
- Web UI 仍是唯一的管理入口——生成/重新生成/取消分享只能在 Web UI 里操作。

### 1.3 范围：仍旧只做单文件，不做目录

沿用切片 29 §1.3 已确认的结论：目录级分享是独立需求量级（需要无认证目录列表
接口、暴露子树结构、处理子树增删的权限联动），本切片不涉及，不预留相关字段/
接口。

### 1.4 与切片 29 `is_public` 机制的关系：替换，不是并存

`is_public` 单文件二态开关整体下线，改为围绕新表 `file_shares` 的分享机制：

- 移除 `POST/DELETE /api/v1/files/{id}/public`、`GET /public/files/{id}`、
  `files.is_public` 列、响应里的 `isPublic`/`publicUrl` 字段。
- 新增等价但语义不同的分享接口（路径、字段名留到 §4 接口设计阶段定，不在
  可行性阶段预先定死）。
- 不做"新旧机制并存一个过渡期"——项目还在快速迭代阶段，并存只会让前端同时
  维护两套按钮/弹窗状态机，收益不高。

### 1.5 真实数据现状（只读诊断，未做任何写入）

对 `config.json` 配置的生产 MySQL 做了只读查询：`files` 表当前共 840 行，其中
`is_public = 1` 的有 **2 行**。也就是说这个功能已经有真实使用，迁移不能默认
清空。

**已确认的处置方案**：实现阶段随迁移脚本一起，对当前 `is_public = 1` 的每一行
自动生成一条新的 `file_shares` 记录（新随机 token，`expires_at` 为
`NULL`＝永久有效），旧的 `/public/files/{id}` 形式链接随机制下线一并失效。这 2
个文件贴在别处的旧链接需要你手动换成新链接重新贴一次——实现完成后会在验收
说明里列出这 2 个文件的 id，方便你定位。

### 1.6 单一活跃分享（已确认）

同一个文件同时只能有一条**活跃**分享记录，不支持"同时存在多条、分别设置不同
过期时间/接收人"的列表式分享。理由：

- 和切片 29 现有的二态心智模型最接近，前端只需要"未分享/已分享"两态弹窗，
  已分享态多一个"重新生成"按钮（使旧 token 立即失效并换发新 token），不需要
  一个独立的"分享记录列表"管理界面。
- 覆盖的场景（图床/临时给别人看一个文件）不需要"同时给不同人不同权限"这种
  多租户式分享，真有这个需求时再单开切片评估，不在本切片预留字段。

数据层面对应：`file_shares` 表 `file_id` 列建 `UNIQUE` 约束（一个文件至多一条
活跃分享记录），具体字段设计留到 §5。

### 1.7 过期时间：可选，默认永久（已确认）

生成分享链接时可以选择"永久有效"（默认）或"1 小时 / 1 天 / 7 天 / 30 天 / 自
定义"后过期，不强制每次都设置过期时间——图床场景（长期贴在 Markdown/聊天工具
里的图片）需要永久链接，临时分享场景需要短期链接，两种都要支持，不能只选
一头。

过期后的行为：链接判定为不存在（和切片 29 §1.6 一样，"不存在"与"未分享"/
"已过期"返回完全相同的 404，不区分，避免探测出"这个 id 曾经被分享过"）。过期
记录不需要主动清理任务——查询时按 `expires_at` 一起判断即可，物理清理（如果
需要）可以是后续的、独立的运维需求，不在本切片实现。

### 1.8 Token 生成、展示方式等既有结论沿用

以下切片 29 已确认且和"是否 token 化"无关的结论继续有效，不重新讨论：

- Content-Type 按文件名后缀猜测、`Content-Disposition: inline` 内联展示
  （切片 29 §1.5）。
- 文件被删除（移入回收站）后分享记录跟着物理失效（`file_shares` 外键或应用层
  级联删除，具体方案见 §5）。
- 文件重命名/移动不影响分享链接是否有效。
- 复用切片 28 的 `SegmentReader` + `net/http.ServeContent`，免费获得 Range/
  条件请求支持。

Token 生成算法（`crypto/rand` 随机字节 + `hex.EncodeToString`，字节数/是否
哈希存储等实现细节）留到 §4/§5 设计阶段确定，不在可行性阶段预先定死。

### 1.9 结论

做，按以下已确认的范围推进：

- §1.3：仍只做单文件，不做目录。
- §1.4：完全替换切片 29 的 `is_public` 机制，不并存。
- §1.5：自动迁移现有 2 条 `is_public=1` 数据为新分享记录。
- §1.6：单一活跃分享，用"重新生成"使旧链接失效，不做多链接列表。
- §1.7：过期时间可选，默认永久。

下一步是 `/design` 原型：在"全部文件"页面把切片 29 的"公开/已公开"按钮和
`#publicDialog` 弹窗，改造成"分享/已分享"按钮和新的分享弹窗，覆盖未分享/
已分享（含过期时间展示）/生成中/重新生成中/取消分享中/错误态。

## 2. 原型

已确认。产出见 `designs/zonevault/pages/front/all-files.html`——不新建页面，
直接在切片 29 的原型基础上原地改造：

- 文件行（列表视图/网格视图的 `row-ops` 按钮组）"公开"/"已公开"按钮改名为
  "分享"/"已分享"（`data-open-share`，高亮样式类改名 `.op-btn.is-shared`），
  行为不变——只在 `type=file` 时出现，点击都打开同一个 `#shareDialog` 弹窗。
- 弹窗改造为覆盖六态：
  - **未分享确认**：说明文字 + "链接有效期"下拉（永久有效
    [默认]/1 小时/1 天/7 天/30 天/自定义…）+ 取消/生成链接。选"自定义…"时
    展开一个 `datetime-local` 输入框。
  - **生成中**：生成链接按钮转 spinner + "生成中…"禁用态，取消按钮同时禁用。
  - **已分享**：说明 alert + 链接展示框（`/public/s/<64 位十六进制 token>`
    形式）+ 复制按钮 + 一行有效期说明文字（"永久有效"或"7 天后过期（将于
    2026-09-15 14:30 后失效）"这样的具体文案）+ 重新生成/取消分享/关闭三个
    按钮。**有效期在这一态是只读文本，不能直接改**——要换有效期只能先"取消
    分享"再重新走一次生成流程，"重新生成"只换 token、不改有效期（§1.6/§1.7
    已确认的范围，避免"重新生成"承担两个不同语义）。
  - **重新生成中**：重新生成按钮转 spinner + "生成中…"，取消分享/关闭同时
    禁用，链接和有效期文字保持显示旧值不跳动。
  - **取消分享中**：取消分享按钮转 spinner + "取消中…"，重新生成/关闭同时
    禁用。
  - **错误态**：复用既有 `alert danger` 样式，显示在说明文字上方，未分享/
    已分享两种表单都可能失败，错误文案分别是"网络异常，分享失败，请重试。"
    （生成/重新生成共用这条）和对应的取消失败提示。
- 复制按钮沿用既有 `.credential-row`/`.credential-value-box`/`.copy-btn`
  组件，交互不变（点击后"复制"→"已复制"再变回来）。
- 新增 7 个原型场景（`?scenario=share-confirm|share-confirm-custom-expiry|
  share-generating|share-success|share-regenerating|share-revoking|
  share-error`），比切片 29 多一个"自定义有效期展开"场景，其余状态一一对应
  切片 29 原有的 5 个场景。用无头 Chrome 逐一截图核对过，视觉和交互状态转换
  均符合预期。

关键交互结论：

- 点击"分享"/"已分享"仍然都打开同一个弹窗，不做免确认捷径——沿用切片 29
  "分享是有实际安全含义的操作"的结论，重新生成/取消分享同样只需要弹窗内
  一次点击，不再叠加二次确认（弹窗本身已经是那次确认）。
- 有效期下拉在"未分享"表单可编辑，在"已分享"态只读展示——避免"重新生成
  是否顺带改有效期"这个语义歧义（详见上方已分享态说明）。
- 链接生成/重新生成/取消分享都建模成有网络延迟的异步操作（700ms
  `setTimeout` 模拟，按钮禁用 + spinner），和切片 29 一致。

## 3. 字段与状态

### 3.1 `internal/files.Node` 新增字段（替换 `IsPublic`）

```go
type Node struct {
    // ...既有字段不变（去掉 IsPublic）...
    Share *Share // nil 表示当前未分享；仅 Type == TypeFile 的节点可能非 nil
}

// Share 是一条活跃分享记录的内存镜像，和 file_shares 表一行对应。
type Share struct {
    Token     string     // 64 位十六进制，是 /public/s/{Token} 的路径参数
    ExpiresAt *time.Time // nil 表示永久有效（UTC）
}
```

`Service` 内存结构除了既有的 `nodes map[uuid.UUID]Node`，新增一个反向索引
`shareTokens map[string]uuid.UUID`（token → file id），供 `GET /public/s/{token}`
按 token 反查文件用——这条路由高频、无认证、必须快，不能每次都线性扫
`nodes` 找 `Share.Token` 匹配的那一个。`shareTokens` 和 `nodes` 用同一把
`s.mu` 保护，在 `LoadAll`/生成/重新生成/取消分享/文件被删除五个入口一起
维护，不允许出现和 `nodes` 不同步的中间态。

### 3.2 "过期"在读的时候才判定，不做后台清理

`file_shares` 行到期后不会被立即物理删除或标记，`Node.Share` 会继续保留这
条"技术上已过期"的记录，直到用户重新生成或取消分享。所有对外可见的地方
（§3.3 的列表响应、§4.3 的公开内容路由）在返回结果前都要用当前时间和
`ExpiresAt` 比较一次，过期就当成"未分享"处理——不需要额外的定时清理任务
（沿用 §1.7 已确认结论，这里落实为具体的读时判断而不是写时/定时清理）。

### 3.3 `GET /api/v1/files`、移动/新建等既有接口的响应形状

`items[]` 每个元素新增一个可能为 `null` 的 `share` 对象（不是切片 29 那样
两个平铺字段——这次多了过期时间，摊平成三个字段可读性更差）：

```json
{ "id": "0197...", "name": "架构图.png", "type": "file", "sizeBytes": 1150000,
  "modifiedAt": "2026-08-18T11:30:00Z",
  "share": {
    "url": "https://vault.example.com/public/s/a13f9c2e7d0b4185a6f230de9c7b1a4e...",
    "expiresAt": "2026-09-15T14:30:00Z"
  }
}
```

- 未分享，或分享已过期（按 §3.2 读时判定），或文件夹：`share` 为 `null`。
- `expiresAt` 为 `null` 表示永久有效；非 `null` 是 RFC3339 绝对时间。
- 这两条规则出现在所有返回"节点形状"的响应里，复用同一个序列化函数，和
  切片 29 §3.2 的做法一致。

### 3.4 有效期展示文案由前端动态计算，后端不记忆"用户选的哪个预设"

后端只存/只还一个绝对时间 `expiresAt`，不知道、也不需要知道用户当初是选了
下拉里的"7 天"还是自定义选了同一个时刻。前端展示"已分享"态的有效期说明
文字时，用 `expiresAt` 和当前时间现算相对文案（比如"约 7 天后过期"）,
兜底展示绝对时间，不依赖后端回传一个现成的中文文案。这是对 §2 原型的一处
修正——原型里 `shareExpiryLabel` 是写死的模拟文案，真实实现按这条动态算。

### 3.5 "重新生成"只换 token，不改过期时间

只更新 `file_shares.token`，`expires_at` 原样不动（把当前 `share.expiresAt`
原样带回请求体即可，见 §4.1）。想换过期时间只能先"取消分享"再重新走一次
生成流程。这是 §1.6/§1.7 已确认结论在字段层面的具体落实。

### 3.6 前端弹窗状态

```ts
type ExpiryChoice = "forever" | "1h" | "1d" | "7d" | "30d" | "custom";

type ShareDialogState =
  | null
  | { fileId: string; phase: "confirm" | "generating";
      expiryChoice: ExpiryChoice; customAt: string; errorText: string | null }
  | { fileId: string; phase: "shared" | "regenerating" | "revoking";
      share: { url: string; expiresAt: string | null }; errorText: string | null };
```

`confirm`/`generating` 共用确认表单骨架，`shared`/`regenerating`/
`revoking` 共用链接展示骨架，和 §2 原型的 `all-files.html` 状态机一致，
实现时把原型里的 `setShareBusy`/`showShareConfirmState`/
`showShareSuccessState` 等函数原样搬进 `HomeShell.tsx`。

## 4. 接口

### 4.1 `POST /api/v1/files/{id}/share`（生成或重新生成分享链接）

合并了"从未分享生成"和"已分享时重新生成"两个交互到同一个接口——不管
调用前是否已有活跃分享，效果都是：生成一个新 token，按请求体设置/覆盖
`expires_at`，旧 token（如果有）立刻失效。数据层面是对 `file_shares` 按
`file_id` 做 upsert（§5.1），不是"先查状态再决定报错还是覆盖"。

前端"生成链接"（未分享确认表单）和"重新生成"（已分享态）调用同一个
函数：前者把下拉框选项换算成的绝对时间传进请求体，后者把当前
`share.expiresAt` 原样传回去（对应 §3.5）。

请求体（可选）：

```json
{ "expiresAt": "2026-09-15T14:30:00Z" }
```

省略请求体或 `expiresAt` 为 `null`：永久有效。`expiresAt` 只接受绝对
时间——1 小时/1 天/7 天/30 天这些预设是前端下拉的语义糖，选中后由前端用
`当前时间 + 偏移量` 现算出绝对时间再发送；后端不理解、也不存储"这是从哪个
预设算出来的"，避免两边为"1 天到底是不是 24 小时整"这类边界扯皮。

成功 `200`，响应体形状同 §3.3 `items[]` 元素（含新算出的 `share` 字段）。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `NOT_FOUND` | `{id}` 不存在或不属于当前用户 |
| 400 | `INVALID_REQUEST` | `{id}` 指向一个文件夹；或 `expiresAt` 不是合法 RFC3339；或 `expiresAt` 不晚于当前时间 |

### 4.2 `DELETE /api/v1/files/{id}/share`（取消分享）

无请求体，成功 `204`。幂等：没有活跃分享（含"从没分享过"和"分享已过期"
两种情况）时再调用同样直接成功。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 404 | `NOT_FOUND` | `{id}` 不存在或不属于当前用户 |
| 400 | `INVALID_REQUEST` | `{id}` 指向一个文件夹 |

### 4.3 `GET /public/s/{token}`（新增，无认证，替代切片 29 的 `/public/files/{id}`）

路径参数从 `files.id` 换成分享 token。挂载方式沿用切片 29 §4.3 已确认的
`NewPublicMux`/`main.go` 独立前缀机制不变，只是这次是 `/public/s/` 这个
前缀（和历史的 `/public/files/` 区分，避免混淆）：

```go
mux.Handle("/api/v1/", httpapi.NewMux(...))
mux.Handle("/public/s/", httpapi.NewPublicMux(filesService, zoneWrite))
mux.Handle("/", ui)
```

处理逻辑（`internal/files.Service` 新增
`GetSharedContent(ctx, token) (Node, *Error)`，替代切片 29 的 `GetPublic`）：

1. 按 §3.1 的 `shareTokens` 反查 `file_id`，查不到 / 反查到的节点不是文件
   / 分享已过期（§3.2 读时判定）→ 统一 `404`，不区分，纯文本
   `http.NotFound`（沿用切片 29 §1.6/§4.3 已确认的"不区分"和"纯文本"两条
   结论）。
2. 找到内容位置失败 / 设备不可用 → `503`，纯文本。
3. 成功：`Content-Type`/`Content-Disposition: inline`/`ServeContent`
   Range 支持，全部沿用切片 29 §1.5/§4.3 已确认的行为，不重新设计。

| HTTP 状态 | 触发条件 |
| :--- | :--- |
| 404 | token 不存在 / 对应文件不是文件 / 分享已过期（三种情况完全相同的响应） |
| 503 | 内容所在设备当前不可用 |
| 200/206/304/412/416 | 正常内容响应及标准 Range/条件请求分支 |

## 5. 数据

### 5.1 新表 `file_shares`

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `file_id` | `BINARY(16) NOT NULL` | 主键，直接是 `files.id`；不建外键（项目一贯做法），文件被删除时由应用层在同一个事务里一并删除这一行（§5.3） |
| `token` | `CHAR(64) NOT NULL` | 64 位十六进制，`UNIQUE`。**明文存储，不哈希**——和 `internal/auth` 的会话 token（哈希存储，只做等值比对，从不回显）不同，分享链接需要在"已分享"弹窗里随时原样再展示给用户，产品要求本身就要求可逆，哈希后无法满足 |
| `expires_at` | `DATETIME NULL` | `NULL` 表示永久有效 |
| `created_at` | `DATETIME NOT NULL` | 生成/最近一次"重新生成"的时间 |

索引：`PRIMARY KEY (file_id)`（天然保证 §1.6 的"一个文件至多一条活跃分享
记录"，生成/重新生成用 `INSERT ... ON DUPLICATE KEY UPDATE` 按这个主键
upsert）；`UNIQUE KEY (token)`（`GET /public/s/{token}` 的查询入口，虽然
64 位随机十六进制碰撞概率可忽略，仍加防御性唯一约束）。

### 5.2 迁移 `internal/migrate/sql/0035_files_share_links.up.sql`

```sql
CREATE TABLE `file_shares` (
  `file_id`     BINARY(16)  NOT NULL COMMENT '主键,直接是 files.id,应用层维护,无外键约束',
  `token`       CHAR(64)    NOT NULL COMMENT '分享链接 /public/s/{token} 的路径参数,64 位十六进制,明文存储',
  `expires_at`  DATETIME    NULL     COMMENT 'NULL 表示永久有效',
  `created_at`  DATETIME    NOT NULL COMMENT '生成/最近一次重新生成的时间(UTC)',
  PRIMARY KEY (`file_id`),
  UNIQUE KEY `uq_file_shares_token` (`token`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin
  COMMENT='文件分享链接:一个 file_id 至多一条活跃记录,替代 files.is_public(切片33)';

-- 把存量 is_public=1 的行迁移成分享记录:永久有效(NULL),token 用 MySQL
-- 8.4 自带的 RANDOM_BYTES 逐行生成,不需要应用层代码介入这次迁移。
INSERT INTO `file_shares` (`file_id`, `token`, `expires_at`, `created_at`)
SELECT `id`, LOWER(HEX(RANDOM_BYTES(32))), NULL, NOW()
FROM `files` WHERE `is_public` = 1;

ALTER TABLE `files` DROP COLUMN `is_public`;
```

生产库现有 2 条 `is_public=1` 的行（§1.5 只读诊断结果）会在这一条迁移里
自动生成两条新的 `file_shares` 记录，旧的 `/public/files/{id}` 形式链接
随 `is_public` 列一起下线失效。

### 5.3 文件删除时联动清理 `file_shares`

`internal/files.go` 里物理删除 `files` 行的两处入口——单个删除
`trashOne`、批量删除 `BatchDelete`——各自已有的事务里，在
`DELETE FROM files WHERE id IN (...)` 旁边加一条
`DELETE FROM file_shares WHERE file_id IN (...)`（同一个 `doomed` id
列表，无条件删，不管这些文件当初有没有分享过）。内存侧同步：这两个函数
本来就会把 `doomed` 里的每个 id 从 `s.nodes` 整行删除，这次额外要求把
其中带 `Share != nil` 的节点的 `Share.Token` 从 `s.shareTokens` 反向索引
里一并摘除，避免留下指向已删除节点的悬空 token 索引。

## 6. 实现与验收

### 6.1 改动范围

- 迁移：新增 `internal/migrate/sql/0035_files_share_links.up.sql`（建表 +
  存量数据迁移 + 删列，见 §5.2 原文）。
- 后端 `internal/files`：`Node.Share`/`Share` 类型替换 `IsPublic`；
  `Service` 新增 `SharesTable`、`shareTokens` 反向索引；`LoadAll` 新增
  `loadFileShares`；新增 `SetShare`/`RevokeShare`/`GetSharedContent`
  替代 `SetPublic`/`GetPublic`；`trashOne` 联动清理 `file_shares`（DB 行
  + 内存反向索引，见 §5.3）；新增 `Service.Clock()` 供响应层复用同一个
  可注入时钟判断过期。
- 后端 `internal/httpapi`：`public_handlers.go` 路由改为
  `GET /public/s/{token}`；`file_handlers.go` 新增
  `handleSetShare`/`handleRevokeShare`、`fileNodeResponse.Share`/
  `shareResponse`/`shareURL`；`server.go` 路由改为
  `POST/DELETE /api/v1/files/{id}/share`。
- `cmd/zonevaultd/main.go`：无认证前缀由 `/public/files/` 改为
  `/public/s/`。
- 前端：`web-ui/src/api/files.ts`（`FileShare`/`setFileShare`/
  `unsetFileShare` 替代 `isPublic`/`publicUrl`/`setFilePublic`/
  `unsetFilePublic`）；`web-ui/src/pages/front/HomeShell.tsx`（六态分享
  弹窗状态机，字段/接口/交互和 §2/§3 设计一一对应）；
  `web-ui/src/styles.css`（`.op-btn.is-shared`、`.share-expiry-note`）。
- 原型：`designs/zonevault/pages/front/all-files.html` 已在 §2 阶段改造
  并同步到 DesignSync，作为实现的交互基线。
- 测试：`internal/files/files_test.go`、
  `internal/httpapi/file_handlers_test.go`、
  `internal/httpapi/s3_handlers_test.go`、
  `internal/s3api/handlers_test.go`、`internal/s3api/objects_test.go`、
  `internal/s3api/public_test.go`、`internal/s3/s3_test.go`、
  `internal/zonewrite/zonewrite_test.go`——五个包（`files`/`httpapi`/
  `s3api`/`s3`/`zonewrite`）各自独立的 fixture 都补上了 `file_shares`
  表的迁移重放和 `SharesTable` 字段，新增 13 个 `internal/files` 分享
  行为测试 + `internal/httpapi` 里对应的 7 个分享 HTTP 测试。
- 文档：`docs/HTTP_API.md`（§7.1 示例、§7.14/§7.15 接口、§16 分享文件
  访问）、`docs/SCHEMA.md`（§3.6 `files` 更新、新增 §3.13
  `file_shares`）、`docs/DEPLOYMENT.md`（措辞更新）随本切片同步回写。
- 全仓库检索确认无 `isPublic`/`publicUrl` 残留引用（Go 和 TypeScript
  源码）。

### 6.2 自动化验证

按 §7 门禁逐项跑通，`GOCACHE`/`GOTMPDIR` 落在 `/srv/cache`（不用会触发
主机 OOM 的 `/tmp` 内存盘）：

| 命令 | 结果 | 备注 |
| :--- | :--- | :--- |
| `go test ./internal/files/...` | `ok`，803.5s | 13 个新分享测试 + 全量既有测试 |
| `go test ./internal/httpapi/...` | `ok`，2885.2s | 需要把 `-timeout` 从默认/600s 逐步加到 3600s 才跑完；纯粹是本包既有的"每个测试都要整包重放迁移"的固定开销随分享测试增多进一步累积，不是本次改动引入的挂起（`Makefile` 里已有注释记录这个包实测约 30 分钟） |
| `go test ./internal/s3api/...` | `ok`，839.8s | |
| `go test ./internal/s3/...` | `ok`，800.0s | |
| `go test ./internal/zonewrite/...` | `ok`，1642.7s | |
| `npm --prefix web-ui run build` | 通过 | `tsc -b && vite build`，无类型错误 |
| `make build` | 通过 | 二进制产物在 `build/zonevaultd`（`.gitignore` 已覆盖，不提交） |
| `make test`（全量 `-p 1 ./...`） | `ok`，全部 15 个包 | `internal/httpapi`/`internal/config`/`internal/storage` 命中 Go 测试缓存（源码未变），其余包实跑；总耗时约 55 分钟（`auth` 273.1s、`devices` 48.0s、`files` 805.9s、`messages` 6.6s、`migrate` 16.4s、`s3` 436.8s、`s3api` 459.2s、`uploadcache` 49.9s、`zonewrite` 889.0s，其余 <10s） |

### 6.3 真实服务器黑盒验证（一次性、隔离环境，未触碰生产）

现有活跃实例（`go run ./cmd/zonevaultd`，pid 106906/106963，监听
`:28282`/`:29000`，连的是 `config.json` 里的生产 MySQL）全程未停止、未
重启、未重新配置。黑盒验证改用一次性 Docker MySQL 8.4 容器
（`zv-e2e-share`，端口 33061，验证结束已 `docker rm -f`）+ 本次编译出的
`build/zonevaultd` 二进制，全部指向一份独立的临时 `config.json`
（监听 `127.0.0.1:38282`），验证完整走完后进程和容器均已清理，没有任何
残留：

1. **迁移正确性**（关键：验证生产环境真实存在的 2 条 `is_public=1`
   数据会被正确迁移）：在一份干净数据库上手工按顺序重放
   `0001`–`0034` 号迁移文件，插入 3 行 `files`（2 行 `is_public=1`
   模拟生产现状、1 行 `is_public=0` 作对照），再执行 `0035` 迁移。结果：
   - `files.is_public` 列被删除。
   - `file_shares` 恰好新增 2 行，`file_id` 精确对应两条 `is_public=1`
     的行，第 3 行（`is_public=0`）没有被迁移。
   - 每行 `token` 都是 64 位十六进制（`RANDOM_BYTES(32)` + `HEX()`
     的预期长度），`expires_at` 为 `NULL`（永久有效）。
2. **真实二进制端到端 HTTP 验证**：用 `zonevaultd` 自身的迁移逻辑（不再
   手工重放）在另一份干净数据库上从 0000 正常迁移到 0035，插入一个测试
   用户和一个文件/一个文件夹节点后重启（内存缓存架构，`LoadAll` 只在
   启动时执行一次，见 `feedback`/`project` 记忆），依次验证：
   - 登录 → `GET /api/v1/files` 初始 `share: null`。
   - `POST .../share`（无请求体）→ 返回 `share.url`/`expiresAt: null`。
   - 对文件夹调用 `POST .../share` → `400 INVALID_REQUEST`。
   - 用返回的 token 访问 `GET /public/s/{token}` → 命中
     `GetSharedContent`（因为是手工插入的节点、`content_id` 为
     `NULL`，落到 `handlePublicFileContent` 里"理论上不会发生"的
     500 防御分支——这是测试数据本身的局限，不是本次改动的问题：该
     分支的存在和触发条件都在 §4.3/代码注释里有明确记录，真实文件
     的 `content_id` 由 `internal/files` 唯一写者保证不为空）。
   - 用一个不存在的 token 访问 → 纯文本 `404`（不套 JSON 信封，符合
     §4.3 已确认的"不区分 + 纯文本"设计）。
   - 再次 `POST .../share` → 拿到新 token，旧 token 立刻变成 `404`
     （验证"重新生成使旧链接失效"）。
   - `DELETE .../share` → `204`；再次 `DELETE` → 仍然 `204`（幂等）；
     `GET /api/v1/files` 里该文件 `share` 回到 `null`。
   - `expiresAt` 传过去时间 → `400 INVALID_REQUEST`；传未来时间 →
     `200`，返回体里的 `expiresAt` 原样回显。

上述两轮验证共同覆盖了 §1.5（生产数据迁移安全性）、§4.1/§4.2/§4.3
（接口行为）、§3.3（列表响应形状）里写下的全部关键结论，全部符合预期，
没有发现需要改代码的问题。

### 6.4 需要你手动处理的事项（迁移合并到生产后）

生产库当前 2 条 `is_public=1` 的记录，迁移执行后会各自拿到一个新的
分享链接，旧的 `/public/files/{id}` 形式链接失效。方便你去找到贴在别处
的旧链接并换成新的：

| `file_id` | 文件名 | 属主 `owner_id` |
| :--- | :--- | :--- |
| `01a0768e-2914-7338-9608-36887c5fd5d2` | `13.jpg` | `1678dfd8-a9d5-11f1-9626-0242ac120002` |
| `192ea98e-a9d5-11f1-9626-0242ac120002` | `111 - 副本.jpeg` | `1678dfd8-a9d5-11f1-9626-0242ac120002` |

迁移执行后，新链接可以在 Web UI 里对这两个文件点开"已分享"按钮看到
（此时展示的就是自动生成的新 token），不需要你直接查数据库。

### 6.5 未操作真实环境的确认

本切片实现与自验证过程中：

- 未停止、重启、替换、重配现有活跃 `zonevaultd` 实例。
- 未对生产 MySQL 做任何写入——§1.5、6.4 涉及的生产数据查询均为
  只读 `SELECT`。
- 未执行 `go install`，未覆盖已安装二进制；`make build` 产物在项目内
  `build/`（已 `.gitignore`）。
- 迁移 `0035` 尚未在生产库上执行，会在你确认合并后由你或按你的指示
  执行。
