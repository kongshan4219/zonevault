# 7. 文件管理接口(`/api/v1/files/*`)

切片 [08-file-browser](../slices/08-file-browser.md)/[09-upload-cache](../slices/09-upload-cache.md)/
[10-zone-write](../slices/10-zone-write.md)/[16-defer-file-commit](../slices/16-defer-file-commit.md)。
目录树落在 SQLite `files` 表(节点表,`id` 跨重启稳定),不是进程内存重建;上传接口收到字节后
先落本地磁盘缓存目录(按内容+用户隔离命名)、只插一行 `upload_tasks` 排队,真正的 `files`
节点要等后台 worker 把字节写完 zone(或命中跨用户去重)之后才会创建——创建时内容已经确定,
不存在"还在写入中"的中间态,下载只要能查到节点就一定能读到真实字节。

鉴权是 `requireAuthenticated`:只要求 `zv_session` 会话有效,不要求 `is_admin`——是
ZoneVault 第一组任意登录用户都能用、不限管理员的接口。§1 的"请求体大小上限 4096 字节"
不适用于 §7.3 的上传接口（`multipart/form-data`）、§7.8/§7.9/§7.11/§7.12 的批量操作（1 MiB JSON）和 §7.18 的打包下载（1 MiB 表单体）。每个接口都可能返回
下面这些鉴权失败,以下各节不再重复列出:

| HTTP 状态 | `error.code` | 触发条件 |
| :--- | :--- | :--- |
| 401 | `NOT_AUTHENTICATED` | 未带 `zv_session` Cookie,或会话不存在/已过期 |
| 403 | `PASSWORD_RESET_REQUIRED` | 会话要求先修改密码 |
| 403 | `ACCOUNT_DISABLED` | 会话有效但账号 `state=DISABLED`(判断逻辑同 §3,切片 38) |

节点(文件或文件夹)用服务端生成的 UUID 字符串 `id` 定位,`parentId` 为 `null` 表示直属根目录;
根目录本身不作为一个节点存在或返回。

- [7.1 `GET /api/v1/files`](07-files/01.md)
- [7.2 `POST /api/v1/files/folders`(新建文件夹)](07-files/02.md)
- [7.3 `POST /api/v1/files/upload`(上传)](07-files/03.md)
- [7.4 `POST /api/v1/files/upload/commit`(免传快速路径)](07-files/04.md)
- [7.5 `GET /api/v1/files/{id}/content`(下载)](07-files/05.md)
- [7.6 `POST /api/v1/files/{id}/move`(移动 / 重命名)](07-files/06.md)
- [7.7 `DELETE /api/v1/files/{id}`(删除,移入回收站)](07-files/07.md)
- [7.8 `POST /api/v1/files/batch/move`(批量移动)](07-files/08.md)
- [7.9 `POST /api/v1/files/batch/delete`(批量删除,移入回收站)](07-files/09.md)
- [7.10 `GET /api/v1/files/trash`(回收站列表)](07-files/10.md)
- [7.11 `POST /api/v1/files/trash/restore`(还原)](07-files/11.md)
- [7.12 `POST /api/v1/files/trash/purge`(彻底删除)](07-files/12.md)
- [7.13 `POST /api/v1/files/trash/empty`(清空回收站)](07-files/13.md)
- [7.14 `POST /api/v1/files/{id}/share`(生成或重新生成分享链接,切片](07-files/14.md)
- [7.15 `DELETE /api/v1/files/{id}/share`(取消分享,替代切片 29 的](07-files/15.md)
- [7.16 `GET /api/v1/files/search`（全局名称搜索与分页）](07-files/16.md)
- [7.17 `GET /api/v1/files/stats`(当前用户的存储用量统计,切片](07-files/17.md)
- [7.18 `POST /api/v1/files/archive`（目录与多选文件打包下载）](07-files/18.md)

- [7.19 `GET /api/v1/files/{id}/location`（当前位置与完整路径）](07-files/19.md)

[返回 HTTP API 目录](../HTTP_API.md)
