# 1. 通用约定

- 所有接口路径以 `/api/v1/` 为前缀。
- 除上传、内容下载、打包下载等接口明确约定的格式外，请求体和响应体使用 JSON，
  `Content-Type: application/json; charset=utf-8`。
- 失败响应统一走同一个错误信封:

  ```json
  { "error": { "code": "INVALID_CREDENTIALS", "message": "用户名或密码不正确" } }
  ```

  `code` 是稳定的 ASCII 值,前端按 `code` 分支处理;`message` 是人类可读文案,仅作兜底展示。
  部分错误在 `error` 对象里附加额外字段(例如 `ACCOUNT_LOCKED` 附 `lockedUntil`)。
- 认证方式是单一 Session Cookie(`zv_session`),`HttpOnly; SameSite=Lax`（`Secure` 由下述传输策略决定）;`GET
  /api/v1/auth/session`(见 §3)可以校验这个 Cookie 当前是否能定位到未过期会话。
- JSON 请求体大小默认上限 4096 字节，超出的请求按格式错误处理。
  [打包下载](07-files/18.md)使用编码后最多 1 MiB 的表单请求体，两阶段均适用。

[返回HTTP API 目录](../HTTP_API.md)
