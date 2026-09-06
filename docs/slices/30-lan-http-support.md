# 切片 30：局域网 HTTP 兼容修复

状态：已选择方案，实现与相关自验证完成，待用户黑盒验收；未合并。
分支：`fix/lan-http-support`。

## 1. 可行性与选定方案

2026-09-06 用户明确选择“完整支持局域网 HTTP”，允许个人开发阶段明文传输，
正式部署以后使用 Nginx。修复既有切片 01/03 的登录和会话、09/21 的上传、
25/29 的密钥和公开链接复制，不引入新业务页面、API、数据库表或依赖。

之前登录 Cookie 固定 Secure，普通 LAN HTTP 浏览器不能携带它；前端登录响应
成功后直接进入首页，文件列表随即 401，刷新会话校验又返回登录页。
上传使用的 SubtleCrypto 也依赖安全上下文，复制按钮在 API 不可用时错误显示成功。

选定：显式 `cookie_secure` 配置，缺省 false 支持 HTTP；true 支持未来 Nginx HTTPS。
直接 TLS 请求始终设置 Secure，不信任客户端提供的 X-Forwarded-Proto 来决定 Cookie。
上传采用标准 SHA-256 的分块实现，安全上下文的小文件保留原生计算。

被否方案：本次不加 HTTPS 反向代理（用户明确选择 HTTP）；不全局永久移除 Secure
（需要保留正式 HTTPS 部署）；不新增哈希依赖（已有标准算法即可实现并用标准库交叉校验）。

## 2. 原型、字段与状态

沿用切片 01/03/09/21/25/29 已确认的页面和交互，不新增原型页面。登录、刷新、退出、
“校验中…”、上传进度及“已复制”交互不变；复制失败不再伪报成功，仍可从已有文本手动复制。
本次为运行环境兼容修复，用户确认的是 HTTP 路线；修复结果仍待用户验收。

新增运行配置 `cookie_secure: boolean`：缺省/false 为 HTTP 兼容模式，true 强制 Secure。
登录响应、会话字段、前端路由、文件列表及上传状态均不增加字段。

## 3. 接口与数据

不新增 HTTP 接口或表字段。登录和退出的 Set-Cookie 仅按配置/直接 TLS 决定 Secure，
其余属性及会话过期语义不变。上传的 sha256 字段仍为原始文件字节的 SHA-256 小写十六进制，
免传试探、CACHE_MISS 后字节上传、服务端独立校验和后台落地流程不变。

## 4. 验收标准

- 普通局域网 IP 的 HTTP 登录后文件列表正常，刷新仍保持登录，退出后旧会话失效。
- cookie_secure=true 时登录与清除 Cookie 都携带 Secure；伪造代理头不能改变策略。
- 空文件、SHA-256 填充边界、1 MiB 分块边界、多块、Unicode/二进制内容摘要与标准库一致。
- HTTP 下普通文件及目录上传共用正确哈希，原有免传和完整上传流程可用。
- HTTP 下复制公开链接/密钥实际生效，失败不会显示已复制。
- 前端构建、Go 构建、相关回归测试通过；全量 make test 按用户本次明确指示跳过。
- 真实硬件上传不作为自动化验证，最终由用户验收。

## 5. 验证记录

- 相关 Go 回归通过：配置解析、LAN CookieJar 登录/连续会话检查/退出、HTTP/直接 TLS/
  HTTPS 代理配置/伪造转发头策略、既有登录和退出 Handler 测试。
- `node --test web-ui/tests/http-compat.test.mjs` 通过：SHA-256 与 Node 标准库比较、
  原生计算路径、分块内存约束、复制兼容路径和失败清理，以及真实上传入口的
  免传与 multipart 字节上传模拟接口回归（共 5 项）。
- `npm --prefix web-ui run build`、使用 `/srv/cache` 的 `make build` 通过，二进制在
  `build/zonevaultd`，未运行该二进制。
- Chrome 普通 LAN HTTP 隔离页显示 `isSecureContext=false`、`SubtleCrypto=false`；
  abc/空文件摘要正确，兼容复制返回成功。浏览器工具虚拟剪贴板无法验证实际粘贴，
  此项保留用户人工验收。构建后的 React 文件页使用模拟数据渲染正常。
- 截图：`build/http-qa/http-compat.png`、`build/http-qa/file-page.png`（忽略产物）。
- `git diff --check` 通过。全量 `make test` 在执行前由用户明确要求跳过，未运行。
- 数据库测试仅创建和清理 `zvtest_` 隔离表；未读写真实业务表，未操作真实设备或活动服务。

真实配置里已有 cookie_secure=true；本次只读检查，需要用户改为 false 并启动更新后的
开发实例才能在 LAN HTTP 使用新行为。方案已确认；沿用原型；最终用户验收、合并待确认。
