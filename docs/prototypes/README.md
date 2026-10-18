# 交互原型

原型产物在 `designs/zonevault/`，是设计阶段与用户确认交互的纯 HTML/CSS/JavaScript，
独立于 `web-ui/` React 源码，不参与应用构建。

- [原型首页](../../designs/zonevault/index.html)：按页面和组件选择入口。
- [组织与维护](structure.md)：共享外壳、页面/组件分类和场景覆盖。
- [字体来源](font-notices.md)：原型随包字体说明。
- [全局搜索与路径导航](global-search.md)：Issue #30 已确认原型，包含完整结果、分页、返回与目标变更。
- [功能目录](../features/README.md)：当前功能状态和设计依据。

打包下载的已确认原型：[设计与验收说明](../slices/53-web-archive-download.md)，
[打开交互原型](../../designs/zonevault/pages/front/index.html?scenario=archive-browse)。
使用现有文件页，顶部场景条覆盖目录、多选、空态、准备、交接和启动失败；均为模拟反馈，
原型不实际下载 ZIP；产品实现及验收状态以对应功能说明为准。

## 设计技能

项目级安装位于 [`.agents/skills/baoyu-design/`](../../.agents/skills/baoyu-design/SKILL.md)，
用于高保真设计、交互原型和线框图等设计工作。在以本仓库为工作目录的新 Codex 会话中可用
`$baoyu-design` 显式调用，例如：

> 使用 $baoyu-design 优化 ZoneVault 文件页原型，复用现有样式和外壳，输出到 designs/zonevault/。

安装来源为 [JimLiu/baoyu-design](https://github.com/JimLiu/baoyu-design)，版本 `1.3.0`，
固定提交 [`6530033592bf7fa58bc1a5a2a2ad278da45213a9`](https://github.com/JimLiu/baoyu-design/commit/6530033592bf7fa58bc1a5a2a2ad278da45213a9)。
采用手动项目级安装：完整复制该提交的 `skills/baoyu-design/`，并附带上游
[MIT 许可证](../../.agents/skills/baoyu-design/LICENSE)。未安装全局技能或修改应用运行时依赖。

更新时在独立分支核对上游变更，替换技能目录与许可证，同步版本和提交号，再检查入口及资源
完整性。技能附带 PPTX/视频等可选工具源码，其额外依赖未随本次安装；需要时另按项目依赖准入
约定处理。使用时遵守本项目的确认流程和[原型组织约定](structure.md)，继续复用
`designs/zonevault/`，不因技能通用模板改变已确认的目录、技术栈或交互。

## 本地查看

在仓库根目录运行：

```sh
python3 -m http.server 8000 --directory designs/zonevault
```

也可直接打开 HTML。`pages/front/`、`pages/admin/` 的内容片段应通过各自 `index.html`
外壳打开，否则看不到导航与侧栏。确认入口和产物以仓库为准。

## 与实现的关系

原型用于确认视觉和交互，正常态、空态、错误态都须覆盖。新页面、新流程和重要交互变化先做
原型并取得用户确认，再实现；明确的小调整可在同一任务中直接同步原型和 React 的适用部分。
无界面变化不制作原型，适用范围与确认要求见[开发流程](../development-workflow.md#按改动确定路径)。

字段、状态、接口和数据在同一需求的设计中一起考虑；原型打磨产生的调整同步设计说明，不将
原型中的模拟数据视为已实现的接口。实现使用 React，不照搬原型 DOM/JS。

已确认的原型保留作为设计参考，不代表应用每次代码变更后的实时截图；当前接口和字段以
[HTTP API](../HTTP_API.md)及[数据库结构](../SCHEMA.md)为准。原型说明和入口随实际组织方式更新。

### React 视觉对齐

前端沿用原型的冷灰背景、琥珀色强调色、232px 桌面侧栏及系统中文字体，
品牌与等宽数据使用随包的 [Source Code Pro](font-notices.md)。共享样式遵循以下边界：

- 前台文件、搜索、回收站和 S3 表格使用 8px 卡片内边距；后台表单及信息卡保持 20px，
  避免不同页面共用 `.panel-card` 时相互覆盖。
- 看板统计卡按可用宽度自动排列；逻辑与物理容量分别成行，数值和单位不拆开。
- 文件大小和日期不折行，窄屏保留表格内的横向滚动；侧栏顶部铺满可用宽度。
- 消息面板可覆盖内容顶栏；窄屏消息和快速搜索浮层保持在视口内。
  深色菜单和弹窗使用共享的抬高层背景色，原生表单控件跟随系统色彩方案。

视觉对齐复用已确认的页面和交互，用户已接受结果并批准合并。AI 构建与浏览器验证范围见
[浏览器验证](../engineering/browser-verification.md#前端视觉对齐)。

[返回文档目录](../README.md)
