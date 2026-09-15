# ZoneVault Web UI 原型项目

这是 ZoneVault 各切片"原型"步骤的持续演进原型，不是 `web-ui/` 的源码，也不会被编译进最终
二进制。用来在切片的原型阶段和用户对齐视觉与交互，确认后的结论回写到对应的
`docs/slices/<编号>-<名称>.md`，再进入"字段与状态"步骤。

## 怎么看

纯 HTML/CSS/原生 JS，没有构建步骤、没有外部网络依赖。直接用浏览器打开 `index.html`
（或任意 `pages/*.html`）即可，也可以起一个本地静态文件服务器。例外：`pages/front/`
和 `pages/admin/` 下除各自 `index.html` 外的其它文件（`all-files.html`、
`dashboard.html`/`users.html`/`devices.html`）是外壳内的内容片段，直接打开只会看到
内容、看不到侧栏，要通过对应的 `index.html`（或带 `?view=` 参数）才能看到完整外壳+
内容。

```sh
python3 -m http.server 8000 --directory designs/zonevault
```

## 结构

```
zonevault/
  index.html              原型索引（导航页），按路由/组件分组
  styles.css               共享设计 token 与组件样式，所有页面引用同一份
  js/prototype-kit.js      共享的"原型场景切换条"小工具
  _d_meta.json             baoyu-design 生成的资产元数据（见下文"用 baoyu-design 做原型"）
  assets/fonts/             随包分发的字体（见 NOTICE.md）
  pages/                   真实路由页面，一个文件对应一条真实路由的当前确认态
    login.html               /login
    front/
      index.html               "/" 下所有内容视图共用的外壳（品牌/上传/侧栏导航/
                                  存储用量/用户区域，对应真实实现的 HomeShell.tsx），
                                  内容区是一个 iframe，按 `?view=` 或侧栏点击加载
                                  下面的内容片段，默认 all-files；"最近使用"/"收藏"
                                  本项目不做，已从侧栏移除
      all-files.html           "/" 目前唯一实现的内容片段（我的文件，累计切片
                                  02·08·09·10·16·19·20·21），只在 index.html 的 iframe
                                  里加载，不含侧栏/用户区域
      trash.html                "/" 的"回收站"内容片段（切片 23），同上
      s3-credentials.html       "/" 的"访问密钥"内容片段（切片 25 已验收），同上
      s3-buckets.html           "/" 的"存储桶"内容片段（切片 25 已验收），同上
      s3-sync.html              "/" 的"S3 同步"内容片段（切片 36、37 已验收），同上
    admin/
      index.html               /admin、/admin/users、/admin/devices 三条路由共用的外壳
                                  （品牌/侧栏导航/返回我的文件/用户区域，对应真实实现的
                                  AdminLayout.tsx），内容区是一个 iframe，按 `?view=` 或
                                  侧栏点击加载下面三个内容片段之一，默认 dashboard
      dashboard.html           /admin 的内容片段（累计切片 11·13·14·17），只在
                                  index.html 的 iframe 里加载，不含侧栏/用户区域
      users.html               /admin/users 的内容片段（累计切片 04·05·12·15），同上
      devices.html             /admin/devices 的内容片段（切片 06·07），同上
  components/              非路由组件：叠加在页面之上，或路由挂载前/外单独渲染的全屏态
    upload-panel.html        悬浮上传面板（累计切片 09·10·16）
    session-check.html       会话校验全屏态（切片 03）
    forced-change-password.html  强制改密全屏态（切片 19）
```

**页面 vs 组件的判断标准：** 挂真实路由（在 `web-ui/src/App.tsx` 的 `<Routes>` 里能找到对应
`path`）的进 `pages/`，目录分段和 `App.tsx` 的路径分段对齐（`/admin/users` → `pages/admin/
users.html`）；不挂路由、由 `App.tsx` 在路由树之外单独渲染的全屏态，或是叠加在某个页面之上
的可复用片段，进 `components/`。新增文件前拿不准就去看 `App.tsx` 的路由表，不要凭直觉分类。

**外壳 vs 内容片段（`pages/front/`、`pages/admin/` 都适用）：** `/admin` 下三条路由、`/`
下未来会有的多个内容视图（全部文件/回收站），各自共享同一套侧栏（品牌/
导航/用户区域），真实实现里是 `AdminLayout.tsx`/`HomeShell.tsx` 一个组件 + 子视图。纯
HTML 原型没有组件复用机制，早期做法是每个文件各自整份复制一遍侧栏标记/样式/交互 JS，
容易改一个漏两个（侧栏用户菜单缺项、死链接、过时的"即将开放"占位视图都是这么产生的）。
现在改成 `index.html` 一个外壳文件 + iframe 加载内容片段，唯一一份侧栏定义，内容文件只
保留自己的内容区标记/样式/交互 JS。以后新增一条真实路由/一个真实内容视图，只在
`index.html` 里加一个 `<a data-view="...">`，新建一个只含内容的片段文件，不要再复制整份
外壳。

外壳上如果有需要触达内容层状态的交互（`front/index.html` 的"上传"按钮要知道当前在哪个
文件夹、"修改密码"要弹内容层的表单弹窗），内容片段在自己的 `<script>` 里往 `window` 上
暴露一个函数（如 `window.zvTriggerUpload`），外壳通过 `iframe.contentWindow.<函数名>()`
跨 iframe 调用；纯导航（后台管理入口、返回我的文件）和与内容无关的动作（登出）直接在
外壳里用真链接或外壳自己的状态搞定，不需要跨 iframe。

**只保留最终确认态，不留历史稿。** 一个真实路由/组件只对应一个文件；被后续切片推翻或取代
的旧设计不新建 `<新文件名>.html` 之后把旧文件留着并存——旧设计在 git 历史和对应的
`docs/slices/<编号>-<名称>.md` 里已经留痕，不需要在这个目录里再保留一份并存的旧版本，直接
在原文件上原地修订。只有当新旧确实是同一路由/组件里两个都要长期演示的不同侧面（比如场景
太多、拆开看更清楚）才新建文件，且理由要写进切片文档。

切片 31 的两份存储桶原型是已确认保留的历史例外，见下文“切片 31 · 桶级公开读”。
后续新增或修订原型继续遵守原地修订约定，不据此新增并行历史稿。

新增/修订原型页面或组件时：

1. 页面放 `pages/`（按上面的路径分段对齐命名），组件放 `components/`。`<link>` 引入
   `../styles.css`（`pages/front/`、`pages/admin/` 下的文件是 `../../styles.css`），复用已有的
   `.brand-row`、`.alert`、`.zone-rail`、`.proto-bar` 等共享组件类；专属样式写在自己的
   `<style>` 里。
2. 用页面顶部的"原型场景切换条"（`js/prototype-kit.js` 的 `initScenarioBar`）覆盖正常态、
   空态和错误态，不要只做一个静态状态。
3. 在 `index.html` 里按路由/组件分组加一行入口，"对应切片"标注这个条目由哪些切片累积
   修订而成。
4. 对应 `docs/slices/<编号>-<名称>.md` 的"原型"小节记录设计取舍和确认结论；这个项目本身
   只是可交互的产出物，不是决策记录。引用原型时写本地文件路径，不再贴线上镜像链接。

## 用 baoyu-design 做原型（Codex）

开发契约 §4 第 2 步在 Claude Code 下用 `/design`，在 Codex 下用 `~/.codex/skills/baoyu-design`
（从 `SKILL.md` 读起）。两者出自同一套设计方法论，切片需要的正常/空/错误态、多方案对比和
用户确认都能覆盖；切片 31 的公开读原型就是这样做出来的。

- 调用时要明确输出位置是现有的 `designs/zonevault/`，否则它默认另建一个
  `designs/<项目名>/`；同时交代遵守上面"新增/修订原型页面或组件时"的约定。
- 预览用上文"怎么看"的本地静态服务，在 Codex 应用内浏览器打开。
- 它的 Tweaks 面板（`starter-components/tweaks-panel.jsx`）要等宿主发来
  `__activate_edit_mode` 才会打开，Codex 应用内浏览器没有这个宿主，面板不会出现，不要依赖；
  多方案并排对比画布（`starter-components/design-canvas.jsx`）可以正常使用。
- 根目录的 `_d_meta.json` 由它的 `agents/record-asset.mjs` 生成，记录已确认的原型资产，
  保留即可。

## 在线浏览：claude.ai/design

这个目录的线上镜像位于 claude.ai/design 项目 **ZoneVault**：
<https://claude.ai/design/p/9bbd3324-a129-441f-bfeb-9faf911cece3>

线上镜像最后一次同步是 **2026-09-14**，之后不再更新，仅保留供历史浏览。
本仓库目录是唯一源码，后续原型以本地文件为准；本地浏览方式见上文“怎么看”。

## 和真实实现的关系

这里的页面是设计阶段的高保真示意，不代表最终前端实现的组件结构或状态管理方式；`web-ui/`
用 React + TypeScript 单独实现，接口、字段和状态以切片文档"接口"/"字段与状态"小节为准，
不是照抄这里的 DOM/JS。切片验收通过、真实实现完成后，这里的页面继续保留作为设计记录，不
删除、也不需要跟着实现同步更新——上面"只保留最终确认态"说的是原型内部不为同一路由/组件
并存多个历史快照，不是说确认过的文件会被清掉；已确认的文件本身长期保留，只是不再因为
后续代码改动回头修改。

## 切片 31 · 桶级公开读（原型已确认）

可行性到数据库设计均已确认，正式实现已获用户交付与合并批准，见 [切片文档](../../docs/slices/31-s3-bucket-public-read.md)。
用户于 2026-09-14 确认保持两份 HTML，作为“原地修订”约定的历史例外：切片文档 §2
已记录“原有已确认稿不覆盖”，本轮仅澄清入口用途，保留既有设计记录与交互。

- 原存储桶稿：[`pages/front/index.html?view=s3-buckets`](pages/front/index.html?view=s3-buckets)，
  加载 `pages/front/s3-buckets.html`，演示切片 25 的基础新建/解绑交互，不含公开读。
- 公开读确认稿：[`pages/front/index.html?view=s3-buckets&prototype=bucket-public-read`](pages/front/index.html?view=s3-buckets&prototype=bucket-public-read)，
  加载 `pages/front/s3-buckets-public-read.html`，沿用基础表格和操作，补充切片 31 的公开读
  开关、确认/失败场景及链接用法；查看公开读交互时使用此入口。

两份稿的操作均为内存模拟；新建桶的真实目录选择器以 React 的逐级选择为准。
