# 切片 35：文件预览

状态：验收通过，已合并 `main`。

对允许的文件类型提供图片、视频、音频、PDF 和文本预览。

## 1. 设计依据

- §1.1：[用途](35-file-preview/design.md#11-解决的问题)
- §1.2：[范围](35-file-preview/design.md#12-项目边界)
- §1.3：[原生预览与安全取舍](35-file-preview/design.md#13-技术方案对比)
- §1.4：[当前决策](35-file-preview/design.md#14-决策点)

## 2. 原型

设计入口：[交互原型](../../designs/zonevault/pages/front/index.html)。原型与真实实现的关系、正常/空/错误态约定见[原型说明](../prototypes/README.md)。


## 3. 字段与状态

- §3.1：[请求时判断](35-file-preview/state.md#31-不新增持久化字段)
- §3.2：[前后端白名单](35-file-preview/state.md#32-预览白名单前后端各自维护一份必须保持一致)
- §3.3：[前端状态](35-file-preview/state.md#33-前端交互状态homeshelltsx)
- §3.4：[错误提示](35-file-preview/state.md#34-错误文案映射)

## 4. 接口

当前接口契约：[7. 文件管理接口(`/api/v1/files/*`)](../http-api/07-files.md)。

原章节编号对应的内容统一在以上契约中维护：

- §4.1：`GET /api/v1/files/{id}/content` 新增 `disposition` 查询参数
- §4.2：前端调用方"下载"行为不变


## 5. 数据

当前表结构：[`files`](../schema/files.md)。迁移约定见[结构变更](../schema/changes.md)。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
