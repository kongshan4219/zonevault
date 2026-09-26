# 切片 30：局域网 HTTP 兼容修复

状态：验收通过，已合并 `main`。

局域网开发允许 HTTP，生产 HTTPS 由反向代理终结。

## 1. 设计依据

个人开发允许局域网 HTTP。`cookie_secure` 缺省/false 时允许 HTTP 会话，直接 TLS 请求仍加
Secure；HTTPS 代理部署设为 true。Cookie 判断不信任 `X-Forwarded-Proto`，避免任意请求头改变认证边界。
HTTP 会明文传输凭据和文件，HTTPS 由反向代理终结，见[网络部署](../deployment/http-https.md)。

## 2. 原型、字段与状态

不新增独立原型；沿用相关页面。设计产物与维护约定见[原型说明](../prototypes/README.md)。

## 3. 接口与数据

当前接口契约：[2. `POST /api/v1/auth/login`](../http-api/02-login.md)、[3. `GET /api/v1/auth/session`](../http-api/03-session.md)。

## 4. 验收标准

- 普通局域网 IP 的 HTTP 登录后文件列表正常，刷新仍保持登录，退出后旧会话失效。
- cookie_secure=true 时登录与清除 Cookie 都携带 Secure；伪造代理头不能改变策略。
- 空文件、SHA-256 填充边界、1 MiB 分块边界、多块、Unicode/二进制内容摘要与标准库一致。
- HTTP 下普通文件及目录上传共用正确哈希，原有免传和完整上传流程可用。
- HTTP 下复制公开链接/密钥实际生效，失败不会显示已复制。
- 真实硬件上传不作为自动化验证，最终由用户验收。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
