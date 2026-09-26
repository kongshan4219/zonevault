# 17. S3 桶双向同步接口(`/api/v1/s3-sync/targets*`)

切片 [36-s3-bucket-sync](../slices/36-s3-bucket-sync.md)/[37-s3-scheduled-sync](../slices/37-s3-scheduled-sync.md)。
让 `zonevaultd` 主动把已绑定的本地 S3 桶和一个外部 S3 兼容端点(AWS S3/MinIO/Ceph RGW
等)双向镜像同步,不依赖 `rclone`/`aws-cli`/`mc` 等外部程序,客户端角色用
`aws-sdk-go-v2`(ZoneVault 自己的第 15 节原生 S3 服务端角色不受影响,继续手写 SigV4)。

鉴权是 `requireAuthenticated`,和 §14 同一档:只要求会话有效,不要求 `is_admin`。每个
用户只能看到/操作自己的同步目标,不接受调用方指定别的用户;§7 开头列出的 `401
NOT_AUTHENTICATED`/`403 ACCOUNT_DISABLED` 同样适用,以下各节不再重复列出。

同步目标响应形状(列表/创建/编辑共用):

```json
{
  "id": "01926e43-15b3-74c1-92a6-a3b4c5d6e7f8",
  "bucketId": "01926e43-04a2-73b1-8195-92a3b4c5d6e7",
  "bucketName": "backup-nas",
  "endpoint": "https://s3.us-west-2.amazonaws.com",
  "remoteBucket": "my-remote-bucket",
  "region": "us-west-2",
  "scheduleEnabled": false,
  "scheduleIntervalMinutes": 120,
  "accessKeyId": "AKIAABCDEFGHIJKLMNOP",
  "lastSyncAt": "2026-09-09T10:33:00Z",
  "lastSyncFailed": false,
  "createdAt": "2026-09-04T02:32:00Z"
}
```

`secretAccessKey` 不在任何响应里回显(和 §14.1 `s3_credentials` 省略 secret 同一个
约定)。`lastSyncAt` 为 `null` 表示从未记录同步尝试，前端据此选择首次确认或常规预览路径，
不单独存一列状态。零删除并集由空基线决定，不能只看这个展示字段。执行失败
(含连接/认证/桶已解绑这类还没开始传输就失败的情况)同样刷新 `lastSyncAt` 并把
`lastSyncFailed` 置 `true`,见切片 [37：调度与失败计时](../slices/37-s3-scheduled-sync.md)。`region` 留空
按 `us-east-1` 处理,列表/详情接口总是回显实际生效的值,不回显空字符串。
`scheduleEnabled`/`scheduleIntervalMinutes`(切片 37)是定时同步开关和间隔分钟数,
默认 `false`/`120`,具体行为见 §17.10。

- [17.1 `GET /api/v1/s3-sync/targets`](17-s3-sync/01.md)
- [17.2 `POST /api/v1/s3-sync/targets`](17-s3-sync/02.md)
- [17.3 `PATCH /api/v1/s3-sync/targets/{id}`](17-s3-sync/03.md)
- [17.4 `DELETE /api/v1/s3-sync/targets/{id}`](17-s3-sync/04.md)
- [17.5 `POST /api/v1/s3-sync/targets/test-connection`](17-s3-sync/05.md)
- [17.6 `POST /api/v1/s3-sync/targets/{id}/test-connection`](17-s3-sync/06.md)
- [17.7 `GET /api/v1/s3-sync/targets/{id}/preview`](17-s3-sync/07.md)
- [17.8 `POST /api/v1/s3-sync/targets/{id}/run`](17-s3-sync/08.md)
- [17.9 错误码](17-s3-sync/09.md)
- [17.10 定时同步(后台行为,非 HTTP 接口)](17-s3-sync/10.md)

[返回 HTTP API 目录](../HTTP_API.md)
