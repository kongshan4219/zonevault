# 切片 03：会话恢复

状态：验收通过，已合并 `main`。

应用加载时校验已有会话，在确认身份前显示会话检查状态。

## 1. 设计依据

`HttpOnly` Cookie 不能由前端读取，应用启动调用服务端会话接口确认身份。
不取消 HttpOnly，也不以 localStorage 的“已登录”标记代替校验，避免伪造状态和页面闪现。

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/components/session-check.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 已确认的决策

校验期间显示全屏加载圆圈；401 进入登录空态，网络错误复用登录页错误态。
校验不滑动续期。账号禁用时阻断会话见[切片 38](38-disabled-account-session-revocation.md)，
过期行的后台清理见[切片 49](49-session-expiry-sweep.md)。

## 4. 字段与状态

初始为 `checking`；成功恢复用户名、管理员/超级管理员标志和强制改密状态，随后进入对应页面。
401 进入未登录状态，网络故障展示可重试的登录页错误。匿名分享页面使用独立入口，
不依赖当前用户会话。响应字段见[会话接口](../http-api/03-session.md)。

## 5. 接口

当前接口契约：[3. `GET /api/v1/auth/session`](../http-api/03-session.md)。

## 6. 数据

当前表结构：[`sessions`](../schema/sessions.md)。迁移约定见[结构变更](../schema/changes.md)。

## 7. 验收标准

覆盖无 Cookie、未知 token、过期 token、有效会话、网络失败和刷新恢复；固定过期时间不因校验延后。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
