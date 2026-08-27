# 切片 01：登录

状态：字段/接口/数据设计中（原型已确认）。

## 1. 可行性

**解决的问题**：ZoneVault 的 Web UI 是唯一的管理入口和用户文件访问入口（AGENTS.md §1），未认证
不能访问任何管理功能或私有文件树。登录是所有后续切片的前提。

**项目边界**：符合 §1——后端 Go、前端 React+TS、MySQL 8.4 元数据；不引入新的技术栈或管理入口。
`docs/SCHEMA.md`（未确认草稿）里的 `users`/`sessions` 表已经隐含了会话模型（哈希存储的
access/refresh token 对、轮换、`auth_version` 立即失效），本切片会把这部分从草稿变成确认基线。

**统一身份**：ZoneVault 不区分管理员账号与文件用户账号，只有一套登录入口，不引入 RBAC/权限
目录（`docs/SCHEMA.md` §4.1 表级规则）。因此登录页不需要仿照参考项目
`smr-manager` 的"管理员登录/文件空间登录"双入口设计。

## 2. 技术方案

**决策点**：登录会话 token 向浏览器交付的方式。

| 方案 | 说明 | 结论 |
| :--- | :--- | :--- |
| HttpOnly Secure Cookie | Access/refresh token 放 HttpOnly Cookie，浏览器自动携带，前端 JS 读不到，天然防 XSS 窃取；单一 Origin 部署（Go 二进制内嵌前端）下 CSRF 用 `SameSite=Strict/Lax` 即可覆盖，不需要额外机制。 | **采用**（用户已确认） |
| 前端存储 + Bearer Header | Access token 存 localStorage/sessionStorage，请求头 `Authorization: Bearer` 携带。前端逻辑更直观，但 token 对页面 JS 可见，XSS 风险下更容易被窃取，且需要前端自行管理刷新时机。 | 否决：单一 Origin 部署下 Cookie 方案没有跨域场景的落地成本，安全收益更高，用户确认后选定 Cookie 方案。 |

## 3. 原型

高保真原型（HTML，覆盖正常态/空态/错误态），源码维护在持续演进的原型项目里：
`designs/zonevault-console/pages/login.html`（导航入口 `designs/zonevault-console/index.html`，
用法见该目录 `README.md`）。同一份内容同步到了 claude.ai/design 项目 "ZoneVault Console"
方便在线浏览，后续新切片的原型页面也会加进这个项目：
<https://claude.ai/design/p/38ac9aba-9466-46d8-afc0-3b95fb225cf0>

一次性预览链接（发布时的快照，不随后续修改更新）：
<https://claude.ai/code/artifact/c076beec-b770-400b-96bc-6ebfaaaa3c00>

参考了 `~/Documents/project/java/smr-manager` 的 `AdminLogin.tsx`（表单结构、alert 提示位、
禁用态提交按钮）与设计稿目录 `designs/smr-manager-console-v2`（卡片式布局、暗色调管理台风格），
但按 ZoneVault 的统一身份模型合并为单一登录入口，去掉了参考项目里"管理员登录/首次部署引导"双
Tab 与"文件空间"独立浅色登录页的拆分。

覆盖的状态：

- 空态：用户名/密码均未填写，提交按钮禁用。
- 正常态（可提交 / 提交中）：填写完整后按钮可点击；提交中禁用输入并显示加载态。
- 错误态·凭据不正确：通用提示"用户名或密码不正确"，不区分用户名是否存在（对应
  `docs/SCHEMA.md` §4.1"来源限速"表级规则——不存在账号走相同路径和通用响应）。
- 错误态·账号锁定：提示剩余锁定时间倒计时（对应 `failed_login_count`/`locked_until`）。
- 错误态·账号停用：提示联系管理员（对应 `state=DISABLED`）。
- 错误态·首次登录需本机改密：对应 `docs/SCHEMA.md` §4.1"首次引导"表级规则——固定 `admin`
  的 `must_change_password=true` 时只允许本机改密。
- 错误态·服务不可用：通用网络/服务异常兜底提示。

**确认结论**：按现有样子通过（用户已确认，2026-08-27）。

## 4. 字段与状态

客户端状态机（对应原型里的场景切换）：

| 状态 | 触发条件 | 表现 |
| :--- | :--- | :--- |
| 空态 | `username=="" \|\| password==""` | 提交按钮禁用，无提示 |
| 可提交 | 两个字段均非空 | 提交按钮可点击 |
| 提交中 | 表单已提交，等待响应 | 输入框禁用，按钮显示加载态 |
| 错误·凭据不正确 | 响应 `INVALID_CREDENTIALS` | 通用提示，密码框清空 |
| 错误·账号锁定 | 响应 `ACCOUNT_LOCKED`（带 `lockedUntil`） | 倒计时提示，锁定期间提交按钮禁用 |
| 错误·账号停用 | 响应 `ACCOUNT_DISABLED` | 提示联系管理员，可再次尝试 |
| 错误·需本机改密 | 响应 `BOOTSTRAP_LOCAL_ONLY` | 提示只能本机访问完成设置 |
| 错误·服务不可用 | 网络错误 / 非以上已知 4xx / 5xx | 通用兜底提示 |

**权限模型**：项目不引入 RBAC/权限目录（用户已确认，见 `docs/SCHEMA.md` §4.1）。登录端点只做
身份+账号状态校验，成功后对任意 `state=ACTIVE` 的 User 签发会话（`docs/SCHEMA.md` §4.2
sessions 表级规则"创建门禁"）。哪些账号能做管理类操作，留给第一个真正需要这个判断的功能切片
自己定义，不预先在 `users` 表上加字段。

**参数默认值（沿用原型的量级，可调）**：

| 参数 | 默认值 |
| :--- | :--- |
| 锁定阈值 | 连续 5 次失败 |
| 锁定时长 | 15 分钟 |
| access token 有效期 | 15 分钟 |
| refresh token 有效期 | 7 天（每次刷新轮换，绝对上限不延长） |

以上参数、监听地址和 MySQL 连接信息都可以通过启动配置覆盖，见下方"配置来源"。

**配置来源**：`zonevaultd` 启动时按优先级读取配置——硬编码默认值 → 配置文件 → 真实的
`ZONEVAULT_*` 环境变量（优先级最高，容器/CI 覆盖用；日常单机部署一般用不到，直接改
`config.json` 即可）。曾经加过一层 `.env` 文件用来单独存放密码，用户反馈"直接用配置文件
就好，不用 `.env`"，已去掉；现在敏感信息也直接写在 `config.json` 里。

"配置文件"这一层具体是哪个文件，按顺序判定：`-config` 指定路径（指定了就必须存在，不存在
直接报错退出，不静默降级——防止参数打错字却没提示）→ 探测工作目录下有没有 `config.json`
→ 都没有的话，用编译进二进制的占位配置（`internal/config/default.json`，`go:embed` 嵌入，
`host=127.0.0.1 user=zonevault database=zonevault password=""`，连不上真实数据库会在连接
阶段清楚报错，不会静默"看起来启动成功了"）。**这个内嵌占位配置只放安全的占位值，绝不嵌入
真实密码**——编译产物比 git 仓库更容易被复制、分发、上传到什么地方，把真实密码嵌进二进制
比放进一个被 git 忽略的文件风险更大。启动时会打日志说明用的是哪个来源。

**`auto_migrate` 控制启动时是否检查/更新数据库结构**：`zonevaultd` 每次启动都会拿
`internal/migrate/sql/NNNN_*.up.sql` 这组已知版本，和数据库 `schema_migrations` 里
`state='SUCCEEDED'` 的最大 `version` 比，落后就把缺的文件依次跑掉（`internal/migrate.Run`，
幂等，`GET_LOCK` 防并发）——这个检查/更新默认开启（`auto_migrate: true`），可以用
`config.json` 里的 `auto_migrate: false` 或环境变量 `ZONEVAULT_AUTO_MIGRATE=false` 关掉。
关掉之后启动只 `Ping` 一下确认连得上，完全不碰表结构，日志会提示"跳过了 schema 检查"；对应
AGENTS.md §6"真实块设备…数据库…默认只读"——个别真实环境可能想要"进程级别保证不碰 schema"，
不只是依赖"迁移语句本身是幂等的"这个事实。

**MySQL 连接信息是结构化字段，不是一整条 DSN 字符串**：`config.json` 里是
`mysql.{host,port,user,password,database,tls}` 这样一个对象，环境变量对应
`ZONEVAULT_MYSQL_{HOST,PORT,USER,PASSWORD,DATABASE,TLS}`。`internal/config.Config.MySQLDSN()`
在真正连接前才用 go-sql-driver/mysql 自己的 `Config.FormatDSN()` 拼出实际 DSN 字符串——
密码里有 `@`、`:`、`/` 这类特殊字符时，手工拼字符串容易拼错，交给驱动库自己转义更安全。
`port` 缺省 3306，`tls` 缺省 `preferred`；`host`/`user`/`database` 必填，三者任一缺失
启动直接失败退出。

`config.json` 在 `.gitignore` 里，不提交，也没有随包的字段模板文件——按上面这份字段说明
直接手写/编辑这一个文件即可。**没有模板文件本身就是防手滑的一部分**：之前维护过一份提交
到仓库里的 `config.example.json` 模板，结果真实密码被顺手填进了这个会被 git 跟踪的模板
文件里（好在改动还没提交就发现了）。去掉模板、只保留一份不进 git 的真实文件后，就不存在
"改模板时手滑带出真实密码"这条路径了。

**构建**：根目录 `Makefile`，`make build` 依次跑 `npm --prefix web-ui run build`（`web-ui`
的 `//go:embed all:dist` 要求这一步先产出 `dist/`）再 `go build`，出一个单独的二进制到
`/tmp/zonevault-dev-build`（AGENTS.md §6：开发构建只出 `/tmp`）；`make fmt`/`vet`/`test`
对应第 7 节的验证门禁，`test` 需要调用方自己提供 `ZONEVAULT_TEST_MYSQL_DSN`（指向隔离的
临时 MySQL），不在 Makefile 里自动拉起数据库容器。

## 5. 接口

这是项目第一个 HTTP 接口，顺带定下后面切片沿用的基础约定：路径前缀 `/api/v1/`，请求/响应
体一律 JSON，错误统一走下面这个信封（`code` 是稳定 ASCII 值，前端按 `code` 分支，`message`
仅作兜底展示）：

```json
{ "error": { "code": "INVALID_CREDENTIALS", "message": "用户名或密码不正确" } }
```

### `POST /api/v1/auth/login`

请求：

```json
{ "username": "admin", "password": "••••••••" }
```

成功响应：`200`，空 JSON 对象 `{}`；同时下发两个 Cookie：

| Cookie | 属性 | 说明 |
| :--- | :--- | :--- |
| `zv_at`（access） | `HttpOnly; Secure; SameSite=Lax; Path=/; Max-Age=900` | 每次请求携带 |
| `zv_rt`（refresh） | `HttpOnly; Secure; SameSite=Strict; Path=/api/v1/auth/refresh; Max-Age=604800` | 只在刷新端点携带，缩小暴露面 |

失败响应：

| HTTP 状态 | `error.code` | 触发条件 | 响应体附加字段 |
| :--- | :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | 用户名或密码为空 | — |
| 401 | `INVALID_CREDENTIALS` | 用户不存在，或密码不匹配 | — |
| 401 | `ACCOUNT_LOCKED` | `locked_until` 未过期 | `lockedUntil`（ISO 8601） |
| 403 | `ACCOUNT_DISABLED` | `state=DISABLED` | — |
| 403 | `BOOTSTRAP_LOCAL_ONLY` | 凭据正确但 `must_change_password=true` 且请求方不是本机回环地址 | — |

不存在的用户名和密码错误都返回同一个 `INVALID_CREDENTIALS`，不区分（对应 `docs/SCHEMA.md`
§4.1"来源限速"表级规则）。`BOOTSTRAP_LOCAL_ONLY` 在密码校验通过之后才判断，避免向不知道正确
密码的调用方泄露"该账号处于引导态"这一信息。

**已知依赖，不在本切片范围**：固定 `admin` 账号首次的 `password_hash`/`must_change_password`
初始值从哪来（首次部署引导流程）、本机改密的实际执行入口，都留给未来的引导类切片；本切片的
验收测试直接向数据库插入种子用户，不依赖引导流程存在。

## 6. 数据

只确认登录直接读写的字段；`docs/SCHEMA.md` 草稿里 `users` 表的配额/用量列（`quota_bytes`、
`logical_used_bytes`、`reserved_bytes`、`active_file_count`、`reserved_entry_count`）本切片
不建，留给文件树/配额切片自己的 migration 补。项目不做 RBAC，`roles`/`role_permissions`/
`user_role_bindings` 三张表已从 `docs/SCHEMA.md` 里整体删除，全项目只有 `users` 和 `sessions`
两张与身份相关的表。字符集/排序规则统一 `utf8mb4`/`utf8mb4_bin`（用户已确认，见
`docs/SCHEMA.md` §1.1），`normalized_username`/`state`/`revoke_category` 等列不再单独用
`ascii`/`ascii_bin`，跟着表级默认走，不必每列重复声明。数据库禁止使用固定长度的 `BINARY`
类型（用户已确认，见 `docs/SCHEMA.md` §1.1）：`id`/`user_id`/`database_uuid`/
`executor_instance_id` 等 UUIDv7 列和 `plan_sha256`/`access_token_hash`/`source_hash` 等
摘要列全部改成等长的 `VARBINARY`，应用层始终写入定长字节（16 或 32 字节），行为不变，只是
多 1 字节长度前缀。

```sql
CREATE TABLE users (
  id                    VARBINARY(16) NOT NULL,
  username              VARCHAR(64)  NOT NULL,
  normalized_username   VARCHAR(64)  NOT NULL,
  password_hash         VARBINARY(255) NOT NULL,
  state                 VARCHAR(16)  NOT NULL,
  auth_version          BIGINT UNSIGNED NOT NULL DEFAULT 1,
  must_change_password  BOOLEAN      NOT NULL DEFAULT FALSE,
  failed_login_count    BIGINT UNSIGNED NOT NULL DEFAULT 0,
  locked_until          DATETIME(6)  NULL,
  password_changed_at   DATETIME(6)  NULL,
  last_login_at         DATETIME(6)  NULL,
  created_at            DATETIME(6)  NOT NULL,
  updated_at            DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uq_users_normalized_username (normalized_username),
  KEY idx_users_locked_until (locked_until),
  CONSTRAINT chk_users_state CHECK (state IN ('ACTIVE','DISABLED')),
  CONSTRAINT chk_users_auth_version CHECK (auth_version > 0),
  CONSTRAINT chk_users_must_change_password CHECK (must_change_password IN (0,1))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE sessions (
  id                    VARBINARY(16) NOT NULL,
  user_id               VARBINARY(16) NOT NULL,
  auth_version          BIGINT UNSIGNED NOT NULL,
  access_token_hash     VARBINARY(32) NOT NULL,
  refresh_token_hash    VARBINARY(32) NOT NULL,
  refresh_generation    BIGINT UNSIGNED NOT NULL DEFAULT 1,
  access_expires_at     DATETIME(6)  NOT NULL,
  refresh_expires_at    DATETIME(6)  NOT NULL,
  last_activity_at      DATETIME(6)  NOT NULL,
  revoked_at            DATETIME(6)  NULL,
  revoke_category       VARCHAR(64)  NULL,
  source_hash           VARBINARY(32) NULL,
  created_at            DATETIME(6)  NOT NULL,
  updated_at            DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uq_sessions_access_token_hash (access_token_hash),
  UNIQUE KEY uq_sessions_refresh_token_hash (refresh_token_hash),
  KEY idx_sessions_user_id (user_id),
  KEY idx_sessions_access_expires_at (access_expires_at),
  KEY idx_sessions_refresh_expires_at (refresh_expires_at),
  CONSTRAINT fk_sessions_user FOREIGN KEY (user_id) REFERENCES users (id),
  CONSTRAINT chk_sessions_auth_version CHECK (auth_version > 0),
  CONSTRAINT chk_sessions_refresh_generation CHECK (refresh_generation > 0),
  CONSTRAINT chk_sessions_refresh_after_access CHECK (refresh_expires_at > access_expires_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
```

以上是给人读的摘录；实际执行的建表 SQL（含 `schema_migrations` 本身）逐条落在
`internal/migrate/sql/NNNN_*.up.sql`，一个文件对应 `schema_migrations` 里的一行、一个
`version`：`0001_schema_migrations.up.sql` → `0002_users.up.sql` → `0003_sessions.up.sql`，
文件名前缀既是版本号也是执行顺序（`0001` 必须先跑，因为后续每次迁移都要往这张表写记录；
`0002` 必须在 `0003` 之前，因为 `sessions.user_id` 有外键指向 `users`）。数据库当前执行到
哪个文件，直接查 `schema_migrations` 里 `state='SUCCEEDED'` 且 `version` 最大的那一行就知道，
不用再建一张单独的版本表。`internal/migrate/ddl.go` 用 `go:embed` 直接读取这些文件执行，不是
另存一份会漂移的副本。后续切片如需新建或修改表，在 `internal/migrate/sql/` 下按同一约定加一个
新版本号的 `NNNN_*.up.sql`（新建表或 `ALTER TABLE` 都行），不写 `.down.sql`——不做回滚脚本，
回退就是改代码重新推进。

表级规则（承接 `docs/SCHEMA.md` 草稿，本切片确认为基线）：

| 规则 | 定义 |
| :--- | :--- |
| 失败计数 | 密码校验失败：`failed_login_count += 1`；达到阈值（5 次）在同一事务内设置 `locked_until = now + 15min`。 |
| 成功重置 | 登录成功：`failed_login_count = 0`、`locked_until = NULL`、`last_login_at = now`，与 Session 创建同事务。 |
| 通用响应 | 用户不存在与密码错误必须返回相同的状态码、`error.code`、响应时延量级，防止用户名枚举。 |
| Session 创建 | 校验通过后在同一事务内插入一行 `sessions`；`auth_version` 取自当时的 `users.auth_version`。 |
| token 存储 | `access_token_hash`/`refresh_token_hash` 是 SHA-256(明文 token)；明文只出现在 Set-Cookie 响应头，不落库、不进日志。 |
| 乐观并发 | 更新 `users`/`sessions` 用 `WHERE id=? AND updated_at=?` 条件更新，不对客户端暴露并发细节。失败计数更新冲突时重新读取一次再重试（丢失会让锁定计数偏低，值得重试）；成功登录后重置计数冲突时不重试（Session 已经创建成功，计数没重置只是下次登录时自行归零，不是安全问题）。 |

## 7. 验收标准

**当前状态（2026-08-28）**：后端（`internal/`、`cmd/`）和前端（`web-ui/`）实现已应用户要求整体
删除，仓库只保留本文档和 `designs/zonevault-console/` 原型，回到"原型已确认、尚未实现"的状态。
删除前这份实现在隔离临时 MySQL 8.4 容器下自验证通过，覆盖下面全部标准，但那次验证连同实现一起
已经不在仓库里了，不构成任何有效凭证。下面列的是**重新实现时要满足的验收标准**，不是已完成
记录：

- 正常登录成功，签发 `zv_at`/`zv_rt` Cookie（HttpOnly、Secure、SameSite、Path、Max-Age 均按
  §5 校验），并重置失败计数、写入 `last_login_at`。
- 空态：用户名/密码任一为空时提交按钮禁用（前端）；服务端对空字段返回 `INVALID_REQUEST`。
- 凭据错误：不存在的用户名与密码错误返回相同的 `INVALID_CREDENTIALS`；失败次数计数累加。
- 连续失败达到阈值（默认 5 次）后锁定，返回 `ACCOUNT_LOCKED` 和 `lockedUntil`；锁定期间即使
  密码正确也拒绝；前端展示倒计时，倒计时结束后自动允许重新提交。
- 账号 `state=DISABLED` 返回 `ACCOUNT_DISABLED`。
- `must_change_password=true` 且非本机（回环地址）访问返回 `BOOTSTRAP_LOCAL_ONLY`；本机访问
  且凭据正确可正常登录成功（当前口径：`net.IP.IsLoopback()` 判断 TCP 对端地址，未来部署在
  反向代理后需要另外设计，已记在 §5"已知依赖"）。
- 前端路由 `/login` 由内嵌 Web UI 正确返回应用壳（SPA fallback），需要用真实构建产物 +
  headless Chrome 截图核对正常态与"凭据不正确"错误态的实际渲染效果。
- Go 测试：`internal/auth`（纯单元）、`internal/migrate`、`internal/store`、`internal/httpapi`
  均通过，覆盖失败计数、锁定、乐观并发冲突（含重试）、Session 创建与唯一约束、Cookie 属性、
  SPA 回退路由。

重新实现时不用重新走可行性/原型/字段/接口/数据这几步——本文档 §1-§6 的结论仍然有效，直接从
§6 的表结构和 §5 的接口契约开始写代码即可；实现完成后仍然要在隔离临时 MySQL 上自验证，再交
你从普通用户视角黑盒验收，验收通过这个切片才算完成。
