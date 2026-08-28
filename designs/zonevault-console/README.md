# ZoneVault Web UI 原型项目

这是 ZoneVault 各切片"原型"步骤的持续演进原型，不是 `web-ui/` 的源码，也不会被编译进最终
二进制。用来在切片的原型阶段和用户对齐视觉与交互，确认后的结论回写到对应的
`docs/slices/<编号>-<名称>.md`，再进入"字段与状态"步骤。

## 怎么看

纯 HTML/CSS/原生 JS，没有构建步骤、没有外部网络依赖。直接用浏览器打开 `index.html`
（或任意 `pages/*.html`）即可，也可以起一个本地静态文件服务器。

```sh
python3 -m http.server 8000 --directory designs/zonevault-console
```

## 结构

```
zonevault-console/
  index.html         切片原型索引（导航页）
  styles.css          共享设计 token 与组件样式，所有页面引用同一份
  js/prototype-kit.js 共享的"原型场景切换条"小工具
  assets/fonts/        随包分发的字体（见 NOTICE.md）
  pages/<slice>.html   每个切片一个原型页面
```

新增切片的原型页面时：

1. 在 `pages/` 下新建 `<slice>.html`，`<link>` 引入 `../styles.css`，复用已有的
   `.brand-row`、`.alert`、`.zone-rail`、`.proto-bar` 等共享组件类；页面专属样式写在页面自己
   的 `<style>` 里。
2. 用页面顶部的"原型场景切换条"（`js/prototype-kit.js` 的 `initScenarioBar`）覆盖正常态、
   空态和错误态，不要只做一个静态状态。
3. 在 `index.html` 的切片列表里加一行入口。
4. 对应 `docs/slices/<编号>-<名称>.md` 的"原型"小节记录设计取舍和确认结论；这个项目本身
   只是可交互的产出物，不是决策记录。

## 在线浏览：claude.ai/design

这个目录同步维护在 claude.ai/design 项目 **ZoneVault Console**：
<https://claude.ai/design/p/38ac9aba-9466-46d8-afc0-3b95fb225cf0>

这个仓库目录是唯一源码；claude.ai/design 项目是它的只读镜像，方便在线打开看，不在网页上直接
改。本地文件有增删改之后，需要让 Claude 用 `DesignSync` 工具重新推一次（list_files 对比 →
write_files 增量写 → 页面路径变化时 delete_files）；新增的原型页面额外调 `register_assets`
才会在 Design System 面板里出现预览卡片。

## 和真实实现的关系

这里的页面是设计阶段的高保真示意，不代表最终前端实现的组件结构或状态管理方式；`web-ui/`
用 React + TypeScript 单独实现，接口、字段和状态以切片文档"接口"/"字段与状态"小节为准，
不是照抄这里的 DOM/JS。切片验收通过、真实实现完成后，这里的页面继续保留作为设计记录，不
删除、也不需要跟着实现同步更新。
