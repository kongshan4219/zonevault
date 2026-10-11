# 切片 01：登录

状态：验收通过，已合并 `main`。

使用用户名和密码登录，建立 Cookie 会话；认证失败不泄露账号是否存在。

## 1. 设计依据

认证采用服务端保存哈希的单一 Session Cookie。浏览器不持有可由脚本读取的会话秘密；
用户名和密码错误使用相同响应，降低账号枚举风险。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/login.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 已确认的决策

| 原决策号 | 当前约束 |
| :--- | :--- |
| 1 | `zv_session` 使用 `HttpOnly; SameSite=Lax`，固定 12 小时，不滑动续期 |
| 2–3 | 首次管理员密码可由本机交互命令引导；Web 自助改密和强制改密见[切片 19](19-web-change-password.md) |
| 4–6 | 密码使用 bcrypt；连续 5 次失败锁定 15 分钟，锁定期间不延长、不继续计数 |
| 7 | 用户名精确匹配，数据库使用二进制排序规则 |
| 8 | 登录落地、路由和刷新恢复已由[切片 02](02-home-shell.md)、[03](03-session-restore.md)、[04](04-admin-console.md)完善 |
| 9 | 种子管理员由 SQL 播种；上线前尽快设置新密码，见[启动配置](../deployment/configuration.md) |

Cookie 的 `Secure` 规则以[切片 30](30-lan-http-support.md)为准，账号禁用阻断会话见[切片 38](38-disabled-account-session-revocation.md)。

## 4. 字段与状态

登录表单包含空态、提交中、凭据错误、锁定倒计时、账号禁用和网络错误。服务端独立校验空值。
只裁剪用户名，密码原样比较；空字符串拒绝，纯空白按原值认证，以保持创建、改密与登录一致。
第 5 次失败直接报 `ACCOUNT_LOCKED`；锁定自然过期后先清零计数，再正常处理登录。
必须改密的已认证用户进入强制改密页面；不再沿用拒绝其建立会话的旧方案。

## 5. 接口

当前接口契约：[1. 通用约定](../http-api/01-conventions.md)、[2. `POST /api/v1/auth/login`](../http-api/02-login.md)。

## 6. 数据

当前表结构：[`users`](../schema/users.md)、[`sessions`](../schema/sessions.md)。迁移约定见[结构变更](../schema/changes.md)。

## 7. 验收标准

回归覆盖空值、账号枚举一致性、锁定边界、成功清零、Cookie 属性、登出失效和强制改密跳转。
CLI 引导密码同样按原始字节保存；保留 CLI 自身的纯空白拒绝及历史长度策略，见
[启动配置](../deployment/configuration.md)。回归经真实 CLI 分发、独立配置与迁移库重新登录。
当前请求字段与错误码只在[登录接口](../http-api/02-login.md)维护。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
