# 切片 01：登录

状态：实现完成，待用户黑盒验收
分支：`feature/slice-01-login`

## 1. 可行性

**解决的问题。** ZoneVault 的 Web UI 是唯一的日常使用和管理入口（AGENTS.md §1），当前没有任何
身份校验机制。登录是所有后续业务切片的前提。

**项目边界。** 后端 Go、MySQL 8.4 元数据存储，未引入新的技术栈、元数据后端或管理入口，符合 §1。

**会话维持方案对比：**

| 方案 | 说明 | 结论 |
| :--- | :--- | :--- |
| 单一 Session Cookie | 一个不透明随机 token,`HttpOnly; Secure; SameSite=Lax` Cookie 承载;`sessions` 表只存 token 的 SHA-256 哈希和固定过期时间;不做刷新端点,过期即要求重新登录。 | **采用**(用户已确认)。单一 Origin 部署(Go 二进制内嵌前端)下没有跨域场景;本切片没有其它功能依赖长会话,不引入 access/refresh 双令牌轮换的复杂度。 |
| Access + Refresh 双令牌 | 短期 access token + 长期 refresh token,到期自动刷新。 | 否决:需要额外的刷新端点、轮换逻辑和更多字段,对第一个登录切片是不必要的复杂度。 |
| 前端存储 + Authorization Header | Token 存 localStorage/sessionStorage,请求头携带。 | 否决:单一 Origin 部署没有跨域收益,且 token 对页面 JS 可见,XSS 风险下更容易被窃取。 |

**结论:做。**

## 2. 原型

沿用已发布的原型 Artifact——上一轮实现被清空前已经用 `/design` 做出并经用户确认过,发布产物
独立托管在 claude.ai,不受仓库清空影响:
<https://claude.ai/code/artifact/c076beec-b770-400b-96bc-6ebfaaaa3c00>

本地画布源文件(原 `designs/zonevault-console/`)已随仓库清空丢失,只保留这份已发布的渲染产物。
本切片不重新走原型设计和确认,直接复用(用户已确认,2026-08-28)。

覆盖的状态:空态、正常态(可提交/提交中)、错误·凭据不正确、错误·账号锁定(含倒计时)、
错误·账号停用、错误·需本机改密(原型原文案,本切片改为经命令行设置密码,文案调整见 §4)、
错误·服务不可用。

## 3. 已确认的决策

| # | 决策 | 选定 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 会话维持 | 单一 Session Cookie,固定 12 小时过期,无刷新 | 见 §1 会话方案对比表 |
| 2 | 初始管理员账号引导 | Migration 直接插入 `admin` 行,密码固定为 `admininit` 的 bcrypt 哈希,允许直接用它登录 Web(`must_change_password=false`,2026-08-28 修订,见决策 9);`zonevaultd set-admin-password` CLI 仍可用于随时改密,但不再是登录前的强制前置步骤 | **运行时检测空表自动生成随机密码并打印日志**:用户明确要求改为迁移文件里的固定种子数据 + 独立 CLI 命令,不做运行时自动生成。 |
| 3 | Web 修改密码功能范围 | 拆到下一个独立切片,本切片只做登录 + CLI 引导改密 | **并入本切片**:Web 修改密码是新页面/新交互,需要独立的原型确认(正常态/空态/错误态),且需要旧密码校验这条独立规则,与"每次只做一个切片"的范围不符(AGENTS.md §4)。 |
| 4 | 密码哈希算法 | `golang.org/x/crypto/bcrypt`(新增运行时依赖,已获用户同意,2026-08-28,AGENTS.md §1) | **标准库自制哈希方案**:标准库没有专门的密码哈希算法(PBKDF2/bcrypt/argon2 均不在 stdlib),自制方案安全风险高于引入一个经过审计的标准库扩展包。 |
| 5 | 登出 | 本切片一并实现 `POST /api/v1/auth/logout` | 若不做登出,会话只能等 12 小时自然过期,可用性太差;登出只是清 Cookie + 删 `sessions` 行,没有独立 UI 状态,不需要单独原型确认。 |
| 6 | 用户名字符集 | 允许任意 Unicode(含中文) | — |
| 7 | 用户名唯一性与查找 | 不设 `normalized_username`;`username` 直接建 `UNIQUE KEY`,按原样字节精确匹配(沿用表级 `utf8mb4_bin`,大小写/全半角敏感)。登录 `SELECT` 用 `username` 定位到行取得 `id` 后,后续所有写操作(`failed_login_count`/`locked_until`/`last_login_at` 更新、`sessions.user_id`、CLI 改密)一律以 `id` 为键 | **trim+NFKC+大小写折叠归一化到独立列**:用户明确要求去掉这条流水线,改用 `id` 承担查找/引用职责;副作用是撤销上一轮待批准的 `golang.org/x/text/unicode/norm` 依赖,登录改为大小写/全半角敏感的精确匹配。 |
| 8 | 登录成功后的落地页 | 用户明确要求先用临时占位页面顶上,不做真实主页设计。前端不引入路由库(未新增依赖),登录成功后由根组件本地状态把视图从登录表单切到占位内容;刷新页面会因没有会话状态检测接口而回到登录页,这是临时状态,不是 bug | **等主页设计出来再实现登录跳转**:登出/登录闭环需要能跑通才能验收(§7),不能无限期搁置;真实主页留给后续切片按 AGENTS.md §4 走完整的原型确认流程,现在只搭一个不承载任何产品设计意图的占位视图。 |
| 9 | 初始管理员账号是否需先改密才能登录(修订决策 2) | 不需要:`admin`/`admininit` 允许直接登录 Web,不强制先跑 CLI。`0002_users_seed_admin.up.sql` 直接播种 `must_change_password=FALSE`(本切片分支尚未合并,视为可修订的中间状态,不套用"已执行文件不可改"的规则;原先短暂加过一个 `0004` 补丁迁移,分支未合并期间已直接并回 0002 并删除该文件,见下方"已知影响") | **保留决策 2 原状(登录前强制 CLI 改密)**:用户在验收自测时明确要求改为允许直接登录(2026-08-28,"需要允许初始密码直接登录")。**权衡**:已知弱点是 `admininit` 是公开写在本文档里的固定密码,允许它直接登录意味着任何拿到 Web 入口地址的人都能登录,不再有"先接触服务器本机"这层门槛;是否接受这个安全取舍由用户拍板决定,登录后应尽快用 CLI 或未来的 Web 改密功能换掉。`must_change_password` 字段和 `403 PASSWORD_RESET_REQUIRED` 分支代码保留不删——它是通用的"该账号需要改密才能登录"机制,只是现在没有任何代码会把它设为 `TRUE`,留给后续切片(例如管理员强制重置他人密码)复用。**已知影响**:任何已经在本机跑过旧版 0002(`must_change_password=TRUE`)或旧版 0004 的真实数据库,`schema_migrations` 记录的校验和会跟改过的 0002 对不上,下次启动会被 `ErrChecksumMismatch` 拒绝;需要在重新构建前手工清空该库(删表或整库重建),这是分支未合并期间的一次性代价,不是常规升级路径。 |

## 4. 字段与状态

**表单字段**:`username`(文本,必填)、`password`(密码,必填)。

**用户名字符集**:允许任意 Unicode 字符(含中文),不限制为 ASCII(见 §3 决策 6)。长度按字符数
1–64,首尾空白去除后为空视为空态处理。不做大小写折叠或 Unicode 规范化,`username` 本身就是唯一
键和登录查找键,按原样字节精确匹配(见 §3 决策 7)——同一用户名的不同大小写或全/半角形式视为不同
账号。登录 `SELECT` 命中行后,后续操作一律用该行的 `id` 引用,不再用 `username` 做 WHERE 条件。

**客户端状态机:**

| 状态 | 触发条件 | 表现 |
| :--- | :--- | :--- |
| 空态 | 用户名或密码任一为空 | 提交按钮禁用,无提示 |
| 就绪态 | 两字段均非空 | 提交按钮启用 |
| 提交中 | 表单已提交,等待响应 | 输入框禁用,按钮显示 spinner |
| 错误·凭据不正确 | 响应 `INVALID_CREDENTIALS` | 通用提示,密码框清空并标红 |
| 错误·账号锁定 | 响应 `ACCOUNT_LOCKED`(带 `lockedUntil`) | 倒计时提示,锁定期间提交按钮禁用 |
| 错误·账号停用 | 响应 `ACCOUNT_DISABLED` | 提示联系管理员,按钮保持可用 |
| 错误·需命令行设置密码 | 响应 `PASSWORD_RESET_REQUIRED` | 提示走服务器本机 CLI,按钮保持可用 |
| 错误·服务不可用 | 网络错误 / 未知 5xx | 通用兜底提示 |
| 已登录(占位) | 响应 `200`(登录成功) | 视图切到临时占位主页(见 §3 决策 8),无真实内容,只放一句提示文案和"登出"按钮 |

**"需本机改密"文案调整**:原型原文案是"该账号首次登录需要先设置密码,且只能在服务器本机
完成。请从本机浏览器访问后重试",隐含"本机浏览器也能改密"。本切片改密不走浏览器(见 §3 决策 2/3),
文案改为"该账号需要先在服务器本机执行命令行设置密码",`error.code` 定为 `PASSWORD_RESET_REQUIRED`。

**锁定策略**:连续 5 次失败锁定 15 分钟。第 5 次失败(触发锁定的这一次)直接返回
`ACCOUNT_LOCKED`,不返回 `INVALID_CREDENTIALS`。锁定期内的任何尝试(无论密码对错)一律拒绝并
返回原有 `lockedUntil`,不顺延锁定时间、不继续累加 `failed_login_count`。`locked_until` 自然
过期后,下一次登录尝试处理前先重置 `failed_login_count=0`、`locked_until=NULL`,再按正常流程
判断,相当于重新获得完整 5 次机会。登录成功同样清零 `failed_login_count`(§7 验收标准 1)。

**服务端空值校验**:`username`、`password` 去首尾空白后为空,服务端一律返回
`400 INVALID_REQUEST`,不只依赖前端空态禁用提交(前端校验可被绕过,直接调 API 时仍需服务端
兜底)。

## 5. 接口

第一个 HTTP 接口,定下后面切片沿用的基础约定:路径前缀 `/api/v1/`,请求/响应体一律 JSON,
错误统一走下面这个信封(`code` 是稳定 ASCII 值,前端按 `code` 分支,`message` 仅作兜底展示):

```json
{ "error": { "code": "INVALID_CREDENTIALS", "message": "用户名或密码不正确" } }
```

### `POST /api/v1/auth/login`

请求:

```json
{ "username": "admin", "password": "••••••••" }
```

成功响应:`200`,空 JSON 对象 `{}`;同时下发:

| Cookie | 属性 |
| :--- | :--- |
| `zv_session` | `HttpOnly; Secure; SameSite=Lax; Path=/; Max-Age=43200`(12 小时) |

失败响应:

| HTTP 状态 | `error.code` | 触发条件 | 响应体附加字段 |
| :--- | :--- | :--- | :--- |
| 400 | `INVALID_REQUEST` | 用户名或密码去首尾空白后为空 | — |
| 401 | `INVALID_CREDENTIALS` | 用户不存在,或密码不匹配(且未触发本次锁定) | — |
| 401 | `ACCOUNT_LOCKED` | `locked_until` 未过期,或本次失败恰好使 `failed_login_count` 达到 5 | `lockedUntil`(ISO 8601) |
| 403 | `ACCOUNT_DISABLED` | `state=DISABLED` | — |
| 403 | `PASSWORD_RESET_REQUIRED` | 凭据正确但 `must_change_password=true` | — |

不存在的用户名和密码错误都返回同一个 `INVALID_CREDENTIALS`,不区分,防止用户名枚举。
`PASSWORD_RESET_REQUIRED` 在密码校验通过之后才判断,避免向不知道正确密码的调用方泄露
"该账号处于待改密状态"这一信息。

### `POST /api/v1/auth/logout`

无请求体。清除对应 `sessions` 行并下发已过期的 `zv_session` Cookie。成功统一返回 `200 {}`,
不区分"本来就没登录"和"正常登出"。

### CLI:`zonevaultd set-admin-password`

交互式提示输入新密码(不接受命令行参数明文传密码,避免留在 shell 历史/进程列表里)。
先 `SELECT id FROM users WHERE username='admin'` 取得 `id`,不存在则报错退出非 0;计算 bcrypt
哈希后 `UPDATE users SET password_hash=?, must_change_password=FALSE, updated_at=NOW()
WHERE id=?`。

**已知依赖,不在本切片范围**:Web 端修改密码页面/接口(需要旧密码校验),留给下一个切片
(见 §3 决策 3)。

## 6. 数据

只确认登录直接读写的字段。

```sql
CREATE TABLE users (
  id                   BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '用户主键,登录成功后所有关联/更新都以此为键',
  username             VARCHAR(64)  NOT NULL COMMENT '登录用户名,允许任意 Unicode(含中文);唯一键,原样字节精确匹配,不做大小写折叠或规范化',
  password_hash        VARCHAR(255) NOT NULL COMMENT 'bcrypt 哈希,不落明文密码',
  state                VARCHAR(16)  NOT NULL DEFAULT 'ACTIVE' COMMENT '账号状态,ACTIVE 或 DISABLED',
  must_change_password BOOLEAN      NOT NULL DEFAULT FALSE COMMENT '为 TRUE 时登录返回 403 PASSWORD_RESET_REQUIRED',
  failed_login_count   INT UNSIGNED NOT NULL DEFAULT 0 COMMENT '连续登录失败次数,登录成功后清零',
  locked_until         DATETIME(3)  NULL COMMENT '锁定截止时间(UTC),NULL 表示未锁定',
  last_login_at        DATETIME(3)  NULL COMMENT '最近一次登录成功时间(UTC)',
  created_at           DATETIME(3)  NOT NULL COMMENT '行创建时间(UTC)',
  updated_at           DATETIME(3)  NOT NULL COMMENT '行最近更新时间(UTC)',
  PRIMARY KEY (id),
  UNIQUE KEY uq_users_username (username),
  CONSTRAINT chk_users_state CHECK (state IN ('ACTIVE','DISABLED'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin COMMENT='系统用户账号';

CREATE TABLE sessions (
  token_hash  CHAR(64)        NOT NULL COMMENT '会话 token 的小写十六进制 SHA-256,原始 token 只出现在 Cookie 里',
  user_id     BIGINT UNSIGNED NOT NULL COMMENT '所属用户 id,对应 users.id,应用层维护,无外键约束',
  expires_at  DATETIME(3)     NOT NULL COMMENT '会话过期时间(UTC),登录后固定 12 小时,不支持刷新',
  created_at  DATETIME(3)     NOT NULL COMMENT '会话创建时间(UTC)',
  PRIMARY KEY (token_hash),
  KEY idx_sessions_user_id (user_id),
  KEY idx_sessions_expires_at (expires_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin COMMENT='登录会话:token 哈希到用户的映射';
```

会话 token 本身是随机字节,只出现在 Cookie 里;库里只存它的 SHA-256 十六进制字符串(`token_hash`,
`CHAR(64)`,与 `schema_migrations.checksum` 同规格),不落明文,也不使用 `VARBINARY`(见
`docs/SCHEMA.md` §1)。

**Migration 文件**(接续切片 00 的 `0000_schema_migrations`,编号连续):

- `0001_users.up.sql`——建 `users` 表。
- `0002_users_seed_admin.up.sql`——插入 `admin` 行,`password_hash` 是 `admininit` 的
  bcrypt 哈希(迁移脚本里是预计算的固定值,不在库里出现明文),`must_change_password=FALSE`,
  允许直接登录(见 §3 决策 9)。
- `0003_sessions.up.sql`——建 `sessions` 表,`user_id` 不建外键约束,一致性由应用层保证。

`docs/SCHEMA.md` 里超出以上字段的草稿(配额、用量等列)不在本切片范围,留给后续切片。

## 7. 验收标准(已确认,2026-08-28;实现完成后逐条核对)

1. 正常登录成功:`200`,下发 `zv_session` Cookie(属性符合 §5);重置 `failed_login_count=0`、
   `locked_until=NULL`,写入 `last_login_at`。
2. 用户名或密码去首尾空白后为空 → `400 INVALID_REQUEST`(服务端独立校验,不依赖前端空态)。
3. 用户名不存在、或用户名存在但密码错误(且不是第 5 次失败)→ `401 INVALID_CREDENTIALS`,两种
   情况响应完全一致;`username` 精确匹配大小写和全/半角(见 §3 决策 7),大小写不同判定为
   "用户不存在"。每次失败 `failed_login_count += 1`。
4. 失败计数达到 5(即触发本次锁定的这次请求)→ 直接返回 `401 ACCOUNT_LOCKED` 附
   `lockedUntil = now + 15min`(不返回 `INVALID_CREDENTIALS`),`locked_until` 写入该值。
5. `locked_until` 未过期期间的任何尝试(无论密码对错)→ `401 ACCOUNT_LOCKED` 附原有
   `lockedUntil`;不顺延锁定时间,`failed_login_count` 不再累加。
6. `locked_until` 已过期后的下一次尝试 → 处理前先重置 `failed_login_count=0`、
   `locked_until=NULL`,再按正常流程判断(即解锁后重新拥有完整 5 次机会,不会因历史计数立即
   再次锁定)。
7. `state=DISABLED` → `403 ACCOUNT_DISABLED`。
8. `must_change_password=TRUE` → `403 PASSWORD_RESET_REQUIRED`(通用机制;见 §3 决策 9,种子
   `admin` 行不再处于这个状态,需要手工把某行的 `must_change_password` 置 `TRUE` 才能触发)。
9. 登出:`200`,清 Cookie,对应 `sessions` 行删除;用旧 Cookie 再请求受保护资源视为未登录。
10. `zonevaultd set-admin-password` 交互式设置新密码后,`admin` 的 `must_change_password=FALSE`,
    可用新密码登录。
11. 迁移执行后 `users` 表只有 `admin` 一行,`password_hash` 是 `admininit` 的哈希而非明文,
    `must_change_password=FALSE`(见 §3 决策 9),可直接用 `admin`/`admininit` 登录 Web。
12. 前端登录页在真实构建产物下渲染正确,黑盒验收覆盖:用 `admin`/`admininit` 直接登录成功、
    凭据错误提示、锁定倒计时、登录成功后切到占位主页并能用占位页上的按钮登出回到登录页。
    "需改密提示"态不在默认种子数据下可触发,已在自验证中用手工构造的账号状态截图确认(见交付
    记录),不要求黑盒验收覆盖。
13. Go 测试覆盖:第 5 次失败返回 `ACCOUNT_LOCKED`、锁定期内不顺延且不累加计数、锁定过期后计数
    自动重置、`DISABLED`、`PASSWORD_RESET_REQUIRED`、用户名大小写敏感不匹配、空白用户名/密码
    的服务端校验、Cookie 属性、Session 创建与登出、CLI 命令。
