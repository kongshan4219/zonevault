# 13. 失败消息通知接口(`/api/v1/messages/*`)

切片 [24-write-failure-notifications](../slices/24-write-failure-notifications.md)/
[37-s3-scheduled-sync](../slices/37-s3-scheduled-sync.md)。`zonevaultd` 在
`internal/zonewrite` 静默丢弃写入/落地失败(DEPLOYMENT.md §2.0)、或后台定时同步
(§17.10)失败时各插入一条消息,给触发失败的用户一个前台可见入口——之前只有服务器
日志能看到。

鉴权是 `requireAuthenticated`,和 §7 同一档:只要求会话有效,不要求 `is_admin`。每个用户
只能看到/操作自己的消息,不接受调用方指定别的用户;§7 开头列出的 `401 NOT_AUTHENTICATED`/
`403 ACCOUNT_DISABLED` 同样适用,以下各节不再重复列出。响应体不含原始系统错误文本——`kind="write_failure"`
只有路径和时间,前端固定拼"文件 `<path>` 上传失败，请重新上传"这句友好文案(第 1 节
决策);`kind="sync_failure"`(切片 37 新增)只有目标描述和时间,前端固定拼"同步目标
`<detail>` 自动同步失败，请前往"同步"页面查看详情"。两种 `kind` 的 `path`/`detail`
字段互斥出现(`omitempty`)。

### 13.1 `GET /api/v1/messages`

列出当前用户的全部消息(两种 `kind` 混在同一个列表里),按时间倒序,不分页(预期消息量
很小)。

```json
{
  "items": [
    { "id": "01926e43-37d5-76e1-b4c8-c5d6e7f8091a", "kind": "write_failure", "path": "/项目归档/2024Q3 季度报表.xlsx", "createdAt": "2026-09-04T02:32:00Z", "read": false },
    { "id": "01926e43-48e6-77f2-c5d9-d6e7f8091a2b", "kind": "sync_failure", "detail": "backup-nas ↔ my-offsite-backup", "createdAt": "2026-09-10T08:11:00Z", "read": false }
  ],
  "unreadCount": 2
}
```

### 13.2 `POST /api/v1/messages/read-all`

把当前用户全部未读消息标记已读,消息本身保留(不删除)。前端展开消息面板的瞬间调用。无
请求体,成功 `204`。

### 13.3 `DELETE /api/v1/messages`

删除当前用户的全部消息记录("清空"按钮)。当前没有任何消息也一样成功(幂等)。无请求体,
成功 `204`。

[返回HTTP API 目录](../HTTP_API.md)
