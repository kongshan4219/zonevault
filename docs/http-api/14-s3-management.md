# 14. S3 密钥与桶管理接口(`/api/v1/s3/*`)

切片 [25-s3-endpoint-and-buckets](../slices/25-s3-endpoint-and-buckets.md)。这一组接口和
第 1 节的通用约定完全一致(`/api/v1/` 前缀、JSON、同一个错误信封、`zv_session` Cookie 鉴权),
管理的是第 15 节原生 S3 协议端点要用到的访问密钥和桶绑定关系,两者是同一份数据的两个入口。

鉴权是 `requireAuthenticated`,和 §7/§13 同一档:只要求会话有效,不要求 `is_admin`。每个
用户只能看到/操作自己的密钥和桶,不接受调用方指定别的用户;§7 开头列出的 `401
NOT_AUTHENTICATED`/`403 ACCOUNT_DISABLED` 同样适用,以下各节不再重复列出。

### 14.1 `GET /api/v1/s3/credentials`

列出当前用户的全部密钥,按创建时间倒序。**响应体不含 `secretAccessKey` 字段**——secret
只在创建那一次的响应里出现一次,之后任何接口都不会再吐出它。

```json
{
  "items": [
    { "id": "01926e43-04a2-73b1-8195-92a3b4c5d6e7", "accessKeyId": "AKZV1A2B3C4D5E6F", "note": "备份服务器", "createdAt": "2026-09-04T02:32:00Z", "lastUsedAt": "2026-09-04T10:00:00Z" }
  ]
}
```

`lastUsedAt` 在从未被 SigV4 验签使用过之前是 `null`。

### 14.2 `POST /api/v1/s3/credentials`

生成一对新密钥,`note`(可选,≤64 字符)是备注。

```json
{ "note": "备份服务器" }
```

成功 `201`,响应体**唯一一次**包含明文 `secretAccessKey`:

```json
{ "id": "01926e43-04a2-73b1-8195-92a3b4c5d6e7", "accessKeyId": "AKZV1A2B3C4D5E6F", "secretAccessKey": "…64 位十六进制…", "note": "备份服务器", "createdAt": "2026-09-04T02:32:00Z" }
```

失败:`400 INVALID_REQUEST`(`note` 超过 64 字符)。

### 14.3 `DELETE /api/v1/s3/credentials/{id}`

撤销一个密钥,立即生效——第 15 节的独立监听器用这个密钥签名的后续请求会被拒绝。成功
`204`。失败:`404 NOT_FOUND`(`id` 不存在或不属于当前用户)。

### 14.4 `GET /api/v1/s3/buckets`

列出当前用户绑定的全部桶,按创建时间倒序。`rootPath` 是绑定目录**当前**的虚拟路径,实时
计算,不是建桶时的快照——绑定目录被改名/移动后(只要移动的不是目录本身,见 14.6 节的删除/
移动保护),这里会反映最新位置。

```json
{
  "items": [
    { "id": "01926e43-15b3-74c1-92a6-a3b4c5d6e7f8", "name": "backup-nas", "rootFileId": "01926e43-26c4-75d1-a3b7-b4c5d6e7f809", "rootPath": "/备份", "createdAt": "2026-09-04T02:32:00Z" }
  ]
}
```

### 14.5 `POST /api/v1/s3/buckets`

切片 31 为 §14.4 列表每项和本接口成功响应增加必填布尔字段
`publicRead`；创建响应固定为 `false`，列表返回当前值。其它字段保持不变。

把一个**已存在**的目录绑定成一个新桶。`rootFileId` 是该目录在"全部文件"里的 `files.id`。

```json
{ "name": "backup-nas", "rootFileId": "01926e43-26c4-75d1-a3b7-b4c5d6e7f809" }
```

成功 `201`:

```json
{ "id": "01926e43-15b3-74c1-92a6-a3b4c5d6e7f8", "name": "backup-nas", "rootFileId": "01926e43-26c4-75d1-a3b7-b4c5d6e7f809", "rootPath": "/备份", "createdAt": "2026-09-04T02:32:00Z" }
```

失败:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 400 | `INVALID_BUCKET_NAME` | 桶名不满足格式规则:3–63 位,仅小写字母/数字/`.`/`-`,不能以 `.`/`-` 开头或结尾,不能形如 IP 地址 |
| 404 | `FOLDER_NOT_FOUND` | `rootFileId` 不存在、不属于当前用户,或不是文件夹 |
| 409 | `BUCKET_NAME_TAKEN` | 桶名已被占用(全局唯一,不分用户——原生协议是路径风格寻址,没有用户前缀) |
| 409 | `FOLDER_ALREADY_BOUND` | 该目录已经绑定给了另一个桶(一个目录最多绑一个桶) |
| 409 | `FOLDER_NESTED_CONFLICT` | 该目录和当前用户名下另一个已绑定目录存在包含关系(互为祖先/子孙) |

### 14.6 `DELETE /api/v1/s3/buckets/{id}`

解绑一个桶——**只删除绑定关系,不删除目录或目录里的文件,不要求目录为空**。解绑后目录和
文件在"全部文件"里原样可见。成功 `204`。失败:`404 NOT_FOUND`(`id` 不存在或不属于当前
用户)。

这个桶如果配置了 S3 同步目标(§17),在删除绑定关系的**同一个事务里**连带删除这个同步目标
及其全部同步基线(切片 [50-bucket-unbind-sync-cascade](../slices/50-bucket-unbind-sync-cascade.md));
外部桶里的对象不受影响。连带删除失败时整个事务回滚、桶不会被解绑,按 `500 INTERNAL_ERROR`
返回。前端解绑弹窗打开时用 §17.1 按 `bucketId` 查出同步目标,在确认之前提示这一后果。

这条解绑接口和第 15 节原生协议的 `DeleteBucket` 是两个独立入口、语义刻意不同:原生协议
遵守 S3 规范,要求桶必须为空才能删除,非空返回标准错误码 `BucketNotEmpty`。

### 14.7 桶根目录的删除/移动保护

一个目录一旦被绑定成桶的根目录,`internal/files.Service` 就会拒绝任何会摧毁或移动这个
节点的操作:`POST /api/v1/files/{id}/move`、`POST /api/v1/files/batch/move`、
`DELETE /api/v1/files/{id}`、`POST /api/v1/files/batch/delete`(§7)对这个节点(或它的
祖先——递归删除会连带摧毁子树里的桶根目录)一律返回 `400 FOLDER_BOUND_AS_BUCKET`。必须
先用 14.6 节的接口解绑,才能删除或移动这个目录。移动操作只保护"被移动节点自己就是桶根"
这一种情况,不保护"移动一个桶根的祖先目录"这种更外层的场景(docs/slices/25 §3.4 已确认
的范围)。

切片 [34-folder-share-links](../slices/34-folder-share-links.md) 把同一条保护复用到
`POST`/`DELETE /api/v1/files/{id}/share`(§7.14/§7.15):对桶根目录调用生成/取消分享
同样返回 `400 FOLDER_BOUND_AS_BUCKET`——桶已经有专门的公开读机制(§14.8),不允许
目录分享和桶公开读同时作用于同一批数据。

Web UI"全部文件"页面对桶根目录的删除/移动按钮呈禁用态并带提示,避免用户先在界面上尝试
再看到这个错误码。

### 14.8 `PUT /api/v1/s3/buckets/{id}/public-read`

[切片 31](../slices/31-s3-bucket-public-read.md)。仅当前用户可设置自己桶的
公开读状态，沿用 Session Cookie 鉴权，不接受指定所有者。

请求：`{ "publicRead": true }`，关闭传 `false`。必须是单个 JSON 对象且仅含一个
`publicRead` 布尔字段；缺失、null、类型错误、未知/重复字段、尾随非空白内容、超出
4096 字节上限均返回 `400 INVALID_REQUEST`。

成功：`200 { "id": "<桶UUID>", "publicRead": true }`。明确设置目标值，重复设置幂等成功；
事务提交后才返回成功，不修改任何文件的单独公开标记。

失败：`401 NOT_AUTHENTICATED`（会话失效）、`404 NOT_FOUND`（ID 非法、桶不存在或不属于
当前用户）、`500 INTERNAL_ERROR`（内部错误），均使用 Web JSON 错误信封。网络失败或内部
错误时不能保证未保存，前端重新查询 §14.4 核对状态，重试仍提交同一目标。

[返回HTTP API 目录](../HTTP_API.md)
