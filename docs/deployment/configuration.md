# 基础配置与启动

根目录 `config.json` 不纳入版本控制。后端读取这份配置，元数据库使用本地 SQLite 文件。
下面仅是配置形状；路径、地址和凭据由部署环境提供。

```json
{
  "listen_addr": ":28282",
  "cookie_secure": false,
  "sqlite": {
    "path": "/var/lib/zonevault/metadata/zonevault.db"
  },
  "upload_cache": {
    "dir": "/var/lib/zonevault/upload-cache",
    "max_bytes": "10g"
  }
}
```

`sqlite.path` 必须是独立于上传缓存的绝对路径，置于可靠的本地普通文件系统；不能放在
zonefs、NFS/SMB 等网络文件系统。新建数据库权限为 0600，包含明文 S3 密钥；已有文件和
目录权限须由部署者核对。WAL 辅助文件不能独立删除，详见[运行约束](../engineering/sqlite.md)。

缓存目录、配额和启动对账见[上传缓存](upload-cache.md)；设备准备见[设备部署](devices.md)。
启用 S3 时补充[S3 配置](s3.md)，同步拉取大小另见[同步配置](s3-sync.md)。

## 构建与运行

`make build` 生成 `build/zonevaultd`，内嵌最新 React 产物；开发环境的 `make dev` 同样先重建
前端再启动服务。运行目录须能找到所需 `config.json`。详见[开发指南](../development.md)。

初始超级管理员由迁移播种。首次使用应尽快设置新密码；引导命令使用交互输入，不接收密码参数：

```sh
go run ./cmd/zonevaultd set-admin-password
go run ./cmd/zonevaultd -check
```

`-check` 不创建缺失文件，只校验 schema 是否最新，不执行迁移或启动对账。
`set-admin-password` 也要求数据库已经初始化，不创建空库。逐行读取仅去掉行结束符，
保存密码时保留首尾空格/制表符，登录须输入相同字节。沿用 CLI 的历史校验：拒绝空字符串及
纯空白，不新增 Web 的 8 字节最小长度限制；bcrypt 超过 72 字节的错误仍拒绝写入。
日常管理使用 Web UI。
更改已有账号和真实环境操作仍须遵守 [AGENTS.md §6](../../AGENTS.md#6-真实环境安全)。

HTTP/HTTPS 与 Cookie 安全策略见[网络部署](http-https.md)。
升级前核对[迁移规则](../schema/changes.md)和各部署章节的兼容边界，已执行 SQL 不可修改，
没有自动降级/回滚机制。

## 从开发期 MySQL 切换

切片 54 只支持新库重建；带有 `mysql` 配置段会明确报错，不自动导入或回退。切换配置时
使用新 SQLite 路径与新的空上传缓存，重新初始化账号、桶、分享和同步配置。空元数据库
没有旧设备的内容位置映射；设备重新登记和旧 zone/缓存处理按
[AGENTS.md §6](../../AGENTS.md#6-真实环境安全)的设备授权与真实环境边界执行。
不要把空库与旧缓存直接组合后启动对账，也不要删除旧 MySQL 数据来作为启动前置步骤。
新库产生写入后不能通过切回旧 MySQL 配置恢复一致性。切换过程不得擅自停止或替换活动实例。

[返回部署目录](../DEPLOYMENT.md)
