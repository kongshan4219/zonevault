# 切片 25：S3 端点与桶绑定

状态：验收通过，已合并 `main`。

通过 Web 管理 S3 密钥和桶绑定，原生协议使用独立监听器。

## 0. 背景

S3 服务端监听与 Web 管理分离，Web 负责密钥和桶关系；协议端点供外部客户端读写。


## 1. 设计依据

桶绑定用户自己的目录，使 Web 与 S3 看到同一份文件；访问密钥属于用户而不是全局共享凭证。
服务端按既有 SigV4 实现验签，不为服务端引入客户端 SDK。同步作为出站客户端使用 SDK 的边界
见[切片 36](36-s3-bucket-sync.md)。对象与分段功能分别见[26](26-s3-object-read-write.md)、[39](39-s3-multipart-upload.md)。

### 1.3 桶与目录

桶绑定当前用户的目录；约束与移动/删除保护见[S3 管理接口](../http-api/14-s3-management.md)。

### 1.4 访问密钥

Secret 在创建响应中仅返回一次，列表不包含 Secret。数据库保存明文供 SigV4 重算 HMAC，
不能像登录密码那样做单向哈希；密钥存储边界见[凭据表](../schema/s3_credentials.md)。

### 1.5 配置与监听

S3 默认关闭，使用独立监听地址；配置与对外地址见[S3 部署](../deployment/s3.md)。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/front/s3-buckets.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。


## 3. 字段与状态

### 3.1 前端路由与组件

Web 管理路由保持扁平结构，与原型页面对应：

- `/s3-credentials` → `S3CredentialsPage.tsx`
- `/s3-buckets` → `S3BucketsPage.tsx`

侧栏通过共享 `FrontSidebar` 提供 S3 分组入口；原型与运行时组织差异见[原型说明](../prototypes/structure.md)。

### 3.2 访问密钥：字段与状态

列表项字段：`id`、`accessKeyId`（显示用，非敏感）、`note`（可为空）、
`createdAt`、`lastUsedAt`（可为空，从未使用时为 `null`）。**不含 secret 字段**——
列表接口的响应形状里没有这一列，不是"有值但前端不渲染"，是后端从不返回。

创建请求字段：`note`（可选，≤64 字符）。创建响应额外带 `secretAccessKey`，
仅这一次出现在任何接口响应里。

页面状态机：`loading` / `rows` / `empty` / `error` 四态（对应原型的四个场景），
弹窗状态：新建表单 → 创建成功一次性展示 → 关闭；撤销走独立的二次确认弹窗。

### 3.3 存储桶：字段与状态

列表项字段：`id`、`name`、`rootPath`（绑定目录的当前虚拟路径，实时计算，不是
创建时的快照——目录被重命名/移动后桶列表应显示最新路径）、`createdAt`。

创建请求字段：`name`、`rootFileId`（从目录选择器选出的 `files.id`）。

页面状态机同密钥页四态；建桶表单校验错误就近展示在对应字段下（不是弹窗级
的全局错误）；解绑走二次确认弹窗，非空目录多展示一行文件数提示。

### 3.4 缺口处理：桶根目录的删除/移动保护

桶根目录不能在文件浏览器内删除或移动，后端返回 `400 FOLDER_BOUND_AS_BUCKET`；批量请求
中任一项命中即整批失败。前端 `HomeShell.tsx` 禁用对应操作并提示先解绑。

解绑只删除桶绑定，不删除目录内容；关联同步目标和基线的级联清理见[切片 50](50-bucket-unbind-sync-cascade.md)。

## 4. 接口

当前接口契约：[14. S3 密钥与桶管理接口(`/api/v1/s3/*`)](../http-api/14-s3-management.md)、[15. S3 原生协议端点(独立监听器,非 `/api/v1/`)](../http-api/15-s3-protocol.md)。

原章节编号对应的内容统一在以上契约中维护：

- §4.1：Web 管理接口（JSON，走既有 `/api/v1/`，requireAuthenticated）
- §4.2：S3 协议端点（独立监听器 `s3.listen_addr`，SigV4 鉴权，S3 XML）


## 5. 数据

当前表结构：[`s3_credentials`](../schema/s3_credentials.md)、[`buckets`](../schema/buckets.md)。迁移约定见[结构变更](../schema/changes.md)。

原章节编号对应的内容统一在以上契约中维护：

- §5.1：新表：`s3_credentials`
- §5.2：新表：`buckets`
- §5.3：`internal/files.Service` 改动

### 5.3 启动装配

运行时装配 S3 监听器、凭据和桶服务；配置不新增管理入口，见[S3 部署](../deployment/s3.md)。

## 6. 验收标准

头签名回归使用已有 AWS SDK 独立签名器及固定服务端时钟，覆盖三种 payload 声明、
±15 分钟内/边界/边界外、跨 UTC 日期和 scope 日期不匹配；超时错误沿用 XML 签名错误。
具体时间与路径契约及官方来源见[协议说明](../http-api/15-s3-protocol.md)。

- Web 管理接口：`GET/POST /api/v1/s3/credentials`、`DELETE
  /api/v1/s3/credentials/{id}`、`GET/POST /api/v1/s3/buckets`、`DELETE
  /api/v1/s3/buckets/{id}` 行为、错误码与 §4.1 一致；密钥列表接口响应体不含
  `secretAccessKey` 字段。
- S3 协议端点：`aws --endpoint-url http://<host>:<s3端口> s3 mb/ls/rb` 和
  `aws s3 ls s3://<bucket>` 全套命令跑通；`rclone lsd`/`rclone ls` 同样跑通；
  三种 SigV4 payload 形态（`UNSIGNED-PAYLOAD`/直签/`aws-chunked`）都能验签通过，
  错误签名返回 `403 SignatureDoesNotMatch`。
- `ListObjectsV2` 的 `prefix`/`delimiter`/`max-keys`/`continuation-token` 行为
  符合 S3 语义，用真实 `aws-cli`/`rclone` 验证，不只是单元测试。
- `config.json` 不配置 `s3` 小节时，S3 协议端口完全不监听，现有 `:28282`
  行为不受影响。
- 桶根目录在 Web UI"全部文件"里删除/移动按钮呈禁用态并带提示；直接调用
  `DELETE /api/v1/files/{id}` 等底层接口对桶根目录返回 `400
  FOLDER_BOUND_AS_BUCKET`。
- 建桶表单四类校验（桶名格式/桶名冲突/目录已绑定/目录嵌套）在真实前端里
  都能触发对应的就近错误提示，与原型截图一致。
- 解绑桶不要求目录为空，解绑后目录和文件在"全部文件"里原样可见；原生 S3
  协议的 `DeleteBucket` 对非空桶返回 `BucketNotEmpty`，两条入口行为分别验证。
- 修改时覆盖 `internal/s3api`、`internal/files`、`internal/httpapi` 相关测试，并执行根契约门禁。
- 黑盒验收视角：普通登录用户能自助创建密钥、绑定一个已有目录成桶，然后用
  `aws-cli`/`rclone` 连上去看到和 Web UI 里一致的文件列表。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
