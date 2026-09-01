# ZoneVault Web UI 原型项目

这是 ZoneVault 各切片"原型"步骤的持续演进原型，不是 `web-ui/` 的源码，也不会被编译进最终
二进制。用来在切片的原型阶段和用户对齐视觉与交互，确认后的结论回写到对应的
`docs/slices/<编号>-<名称>.md`，再进入"字段与状态"步骤。

## 怎么看

纯 HTML/CSS/原生 JS，没有构建步骤、没有外部网络依赖。直接用浏览器打开 `index.html`
（或任意 `pages/*.html`）即可，也可以起一个本地静态文件服务器。

```sh
python3 -m http.server 8000 --directory designs/zonevault
```

## 结构

```
zonevault/
  index.html              原型索引（导航页），按路由/组件分组
  styles.css               共享设计 token 与组件样式，所有页面引用同一份
  js/prototype-kit.js      共享的"原型场景切换条"小工具
  assets/fonts/             随包分发的字体（见 NOTICE.md）
  pages/                   真实路由页面，一个文件对应一条真实路由的当前确认态
    login.html               /login
    front.html                /（我的文件，累计切片 02·08·09·10·16·19）
    admin/
      dashboard.html          /admin（累计切片 11·13·14·17）
      users.html               /admin/users（累计切片 04·05·12·15）
      devices.html             /admin/devices（切片 06·07）
  components/              非路由组件：叠加在页面之上，或路由挂载前/外单独渲染的全屏态
    upload-panel.html        悬浮上传面板（累计切片 09·10·16）
    session-check.html       会话校验全屏态（切片 03）
    forced-change-password.html  强制改密全屏态（切片 19）
```

**页面 vs 组件的判断标准：** 挂真实路由（在 `web-ui/src/App.tsx` 的 `<Routes>` 里能找到对应
`path`）的进 `pages/`，目录分段和 `App.tsx` 的路径分段对齐（`/admin/users` → `pages/admin/
users.html`）；不挂路由、由 `App.tsx` 在路由树之外单独渲染的全屏态，或是叠加在某个页面之上
的可复用片段，进 `components/`。新增文件前拿不准就去看 `App.tsx` 的路由表，不要凭直觉分类。

**只保留最终确认态，不留历史稿。** 一个真实路由/组件只对应一个文件；被后续切片推翻或取代
的旧设计不新建 `<新文件名>.html` 之后把旧文件留着并存——旧设计在 git 历史和对应的
`docs/slices/<编号>-<名称>.md` 里已经留痕，不需要在这个目录里再保留一份并存的旧版本，直接
在原文件上原地修订。只有当新旧确实是同一路由/组件里两个都要长期演示的不同侧面（比如场景
太多、拆开看更清楚）才新建文件，且理由要写进切片文档。

新增/修订原型页面或组件时：

1. 页面放 `pages/`（按上面的路径分段对齐命名），组件放 `components/`。`<link>` 引入
   `../styles.css`（`pages/admin/` 下的文件是 `../../styles.css`），复用已有的
   `.brand-row`、`.alert`、`.zone-rail`、`.proto-bar` 等共享组件类；专属样式写在自己的
   `<style>` 里。
2. 用页面顶部的"原型场景切换条"（`js/prototype-kit.js` 的 `initScenarioBar`）覆盖正常态、
   空态和错误态，不要只做一个静态状态。
3. 在 `index.html` 里按路由/组件分组加一行入口，"对应切片"标注这个条目由哪些切片累积
   修订而成。
4. 对应 `docs/slices/<编号>-<名称>.md` 的"原型"小节记录设计取舍和确认结论；这个项目本身
   只是可交互的产出物，不是决策记录。

## 在线浏览：claude.ai/design

这个目录同步维护在 claude.ai/design 项目 **ZoneVault**：
<https://claude.ai/design/p/9bbd3324-a129-441f-bfeb-9faf911cece3>

这个仓库目录是唯一源码；claude.ai/design 项目是它的只读镜像，方便在线打开看，不在网页上直接
改。本地文件有增删改之后，需要让 Claude 用 `DesignSync` 工具重新推一次（list_files 对比 →
write_files 增量写 → 页面路径变化时 delete_files）；新增的原型页面额外调 `register_assets`
才会在 Design System 面板里出现预览卡片。

## 和真实实现的关系

这里的页面是设计阶段的高保真示意，不代表最终前端实现的组件结构或状态管理方式；`web-ui/`
用 React + TypeScript 单独实现，接口、字段和状态以切片文档"接口"/"字段与状态"小节为准，
不是照抄这里的 DOM/JS。切片验收通过、真实实现完成后，这里的页面继续保留作为设计记录，不
删除、也不需要跟着实现同步更新——上面"只保留最终确认态"说的是原型内部不为同一路由/组件
并存多个历史快照，不是说确认过的文件会被清掉；已确认的文件本身长期保留，只是不再因为
后续代码改动回头修改。
