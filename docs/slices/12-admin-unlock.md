# 切片 12：管理员解锁

状态：验收通过，已合并 `main`。

管理员手动清除登录失败锁定和失败次数，不更改密码或启用状态。

## 1. 设计依据

解锁同时清除 `locked_until` 和 `failed_login_count`，否则旧失败次数会让下次输错立即再次锁定。
沿用账号管辖权限；目标未锁定时幂等成功，不额外报错。按钮复用用户表格，无独立页面。

## 2. 交互

设计入口：[交互原型](../../designs/zonevault/pages/admin/users.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。

## 3. 字段与状态

不新增客户端状态。行级 `locked` 派生字段（[04-admin-console.md §4.2](04-admin-console.md)）
不变，解锁只是让下一次同一份数据刷新时这个派生值变为 `false`。

## 4. 接口

当前接口契约：[5. 后台管理接口(`/api/v1/admin/*`)](../http-api/05-admin-users.md)。

## 5. 数据

当前表结构：[`users`](../schema/users.md)。迁移约定见[结构变更](../schema/changes.md)。

## 6. 验收标准

1. `POST /api/v1/admin/users/{id}/unlock`：未带会话 → `401 NOT_AUTHENTICATED`；带会话但非
   管理员 → `403 FORBIDDEN`。
2. 正常解锁：目标账号 `locked_until` 变 `NULL`、`failed_login_count` 变 `0`；用该账号原本
   因锁定被拒的凭据（假设密码本身正确）随即能重新登录成功。
3. 目标是唯一超级管理员 `admin` 且发起者不是它自己 → `400 CANNOT_MODIFY_SUPER_ADMIN`；
   `admin` 对自己发起解锁 → 成功（不受限制）。
4. 目标是其它管理员账号且发起者既不是目标本人也不是 `admin` → `400 CANNOT_MODIFY_ADMIN`；
   `admin` 对其它管理员解锁 → 成功。
5. `{id}` 不存在 → `404 USER_NOT_FOUND`。
6. 目标账号当前未锁定时调用解锁接口 → 仍返回 `200`（幂等空操作），不报错。
7. 黑盒：用户管理页"锁定中"行出现「解锁」按钮，点击后无需二次确认直接生效，行状态实时变回
   "正常"；管辖权保护命中时按钮禁用态 + 提示文案，和"停用"/"重置密码"按钮一致。
8. `npm --prefix web-ui run build` 通过；真实构建产物截图确认解锁按钮的正常态/权限禁用态
   与本文档 §2 描述一致。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
