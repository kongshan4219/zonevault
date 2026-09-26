# 局域网 HTTP 开发与 HTTPS 代理部署

对应 [切片 30](../slices/30-lan-http-support.md)，已验收通过。

- `cookie_secure` 是 JSON 布尔值，缺省为 `false`。个人开发阶段 HTTP 使用 `false`；
  密码、会话和上传内容明文传输，已由用户明确接受。
- 旧配置可能已经写有此前被忽略的 `"cookie_secure": true`，升级后会正式生效。
  继续 HTTP 开发时必须显式改为 `false`，否则仍不能保存登录状态。
- 以后由 Nginx 终结 HTTPS 时设为 `true`，浏览器只从受信任证书的 HTTPS 入口访问；
  Go 上游继续 HTTP。限制 Go 上游仅供代理访问。Cookie 策略不信任客户端转发头。
- 登录和退出共用同一策略，`HttpOnly`、`SameSite=Lax`、`Path=/`、12 小时有效期不变。
- `make dev` 仍构建内嵌前端并运行 Go，不增加代理或证书依赖。
- HTTP 上传使用分块 SHA-256 兼容实现，服务端仍独立复算；安全上下文的小文件使用
  原生 Web Crypto，大文件同样分块，以限制内存。分享链接和 S3 密钥复制支持 HTTP
  兼容路径，只有实际成功才显示“已复制”。

部署时由用户调整配置并重启所使用的实例；AI 操作真实环境须遵守根契约。

[返回部署目录](../DEPLOYMENT.md)
