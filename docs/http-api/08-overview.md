# 8. 后台看板接口(`/api/v1/admin/overview`)

切片 [11-admin-dashboard](../slices/11-admin-dashboard.md)。前缀延续 §5 的 `/api/v1/admin/`
分组,鉴权同组内其它接口(`requireAdmin`:401 `NOT_AUTHENTICATED`/403
`ACCOUNT_DISABLED`/403 `FORBIDDEN`),无查询参数。

### 8.1 `GET /api/v1/admin/overview`

成功响应 `200`:

```json
{
  "devices": { "total": 2, "ok": 1, "abnormal": 1 },
  "users": { "total": 5, "active": 3, "disabled": 1, "locked": 1 },
  "files": { "total": 120 },
  "storage": { "logicalBytes": 137904488550, "physicalBytes": 96959283200 },
  "uploadQueue": { "taskCount": 3, "pendingBytes": 134701056 },
  "trash": { "itemCount": 4, "bytes": 20971520 }
}
```

`devices.abnormal` 是除 `ok` 以外五种设备状态(`unmounted`/`not-zonefs`/`bad-layout`/
`not-writable`/`missing`,见 §6.3)合并的一个桶,不逐一区分。`users` 三态之和恒等于
`total`。`files.total` 只统计 `type=file` 且**未被软删除**的节点,文件夹不计入,回收站里
的文件也不计入——不再拆分 `committed`/`pending`([16-defer-file-commit](../slices/16-defer-file-commit.md):
`files` 表不再有非落地完成的中间态,拆分恒为"全部完成",没有信息量;"还有多少在途"由旁边的
`uploadQueue` 承担)。`storage.logicalBytes` 同样只统计存活文件的 `size_bytes` 求和(同一份
内容被多个文件引用会重复计入),`storage.physicalBytes` 是 `zone_contents` 表 `status=committed`
行 `size_bytes` 求和(去重后的真实占用,和软删除状态无关——被软删除的文件在彻底删除/清空
回收站之前仍然占用底层 zone 内容);去重比由前端用两者相除计算,后端不下发算好的比值。
`uploadQueue` 是 `upload_tasks` 表当前积压的任务数与字节数。`trash`([23-recycle-bin](../slices/23-recycle-bin.md))
是全部用户回收站的合计占用——`itemCount` 同时计入文件夹和文件,`bytes` 只有文件类型节点
贡献非零值,和上面 `files`/`storage` 的"只算存活"口径互斥,不重复计数。

每次请求都重新计算,不缓存,和 §6.3 `GET /admin/devices` 同一个"实时值,不落库"的路数。

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 500 | `INTERNAL_ERROR` | 数据库查询失败,或设备实时探测出错 |

[返回HTTP API 目录](../HTTP_API.md)
