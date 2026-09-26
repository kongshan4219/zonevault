# 基础配置与启动

根目录 `config.json` 不纳入版本控制。后端读取这份配置，MySQL 运行时版本固定为 8.4。
下面仅是配置形状；路径、地址和凭据由部署环境提供。

```json
{
  "listen_addr": ":28282",
  "cookie_secure": false,
  "mysql": {
    "host": "...", "port": 3306,
    "user": "...", "password": "...",
    "database": "zonevault", "tls": "preferred"
  },
  "upload_cache": {
    "dir": "/var/lib/zonevault/upload-cache",
    "max_bytes": "10g"
  }
}
```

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

`-check` 只校验 schema 是否最新，不执行迁移或启动对账。日常管理使用 Web UI。
更改已有账号和真实环境操作仍须遵守 [AGENTS.md §6](../../AGENTS.md#6-真实环境安全)。

HTTP/HTTPS 与 Cookie 安全策略见[网络部署](http-https.md)。
升级前核对[迁移规则](../schema/changes.md)和各部署章节的兼容边界，已执行 SQL 不可修改，
没有自动降级/回滚机制。

[返回部署目录](../DEPLOYMENT.md)
