# 交互原型

原型产物在 `designs/zonevault/`，是设计阶段与用户确认交互的纯 HTML/CSS/JavaScript，
独立于 `web-ui/` React 源码，不参与应用构建。

- [原型首页](../../designs/zonevault/index.html)：按页面和组件选择入口。
- [组织与维护](structure.md)：共享外壳、页面/组件分类和场景覆盖。
- [字体来源](font-notices.md)：原型随包字体说明。
- [切片目录](../slices/README.md)：当前功能状态和设计依据。

当前已确认原型：[切片 53 · 打包下载](../slices/53-web-archive-download.md)，
[打开交互原型](../../designs/zonevault/pages/front/index.html?scenario=archive-browse)。
使用现有文件页，顶部场景条覆盖目录、多选、空态、准备、交接和启动失败；均为模拟反馈，
原型不实际下载 ZIP；产品实现及验收状态以切片入口为准。

## 本地查看

在仓库根目录运行：

```sh
python3 -m http.server 8000 --directory designs/zonevault
```

也可直接打开 HTML。`pages/front/`、`pages/admin/` 的内容片段应通过各自 `index.html`
外壳打开，否则看不到导航与侧栏。确认入口和产物以仓库为准。

## 与实现的关系

原型用于确认视觉和交互，正常态、空态、错误态都须覆盖。确认后，字段与状态、接口、数据按
[AGENTS.md §4](../../AGENTS.md#4-功能开发顺序)推进。实现使用 React，不照搬原型 DOM/JS。

已确认的原型保留作为设计参考，不代表应用每次代码变更后的实时截图；当前接口和字段以
[HTTP API](../HTTP_API.md)及[数据库结构](../SCHEMA.md)为准。原型说明和入口随实际组织方式更新。

[返回文档目录](../README.md)
