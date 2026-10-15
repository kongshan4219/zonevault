# 全局搜索原型

状态：**方案与原型已确认；原型仍为纯前端模拟**。需求跟踪 [Issue #30](https://github.com/kongshan4219/zonevault/issues/30)，
产品取舍见[设计依据](../design/global-search-navigation.md)，实现与验收见[功能说明](../features/global-search.md)。

[打开完整结果原型](../../designs/zonevault/pages/front/index.html?scenario=search-results) ·
[从快速搜索开始](../../designs/zonevault/pages/front/index.html?scenario=search-quick)

## 视觉与入口

沿用 `pages/front/index.html` 的侧栏、`all-files.html` 文件页及共享 `styles.css` 的颜色、字体、按钮与列表。
搜索是文件页内独立状态；`global-search.css` 和 `js/global-search.js` 只承载这组原型行为。
不存在新页面外壳或新运行依赖，现有打包下载等场景仍从原入口访问。
专项入口隐藏外壳的失败消息场景条，搜索场景条可用“隐藏场景”收起；此条仅供审阅，不属于产品界面。

## 交互检查顺序

1. 选择“快速搜索”：展示前 8 项与“查看全部 127 项结果”；鼠标点底部，或在顶部输入框按 Enter。
2. 完整结果默认 50 条/页，翻到第 2、3 页，改变每页条数；检查名称、所在目录、计数与页码。
3. 点击“架构总览.png”：进入 `/项目文档/2026-Q3/存储设计/图稿`，逐级点击祖先；用“返回搜索结果”回原页。
4. 在第 2 页点任一文件再返回，确认保留关键词、页码及每页条数；退出搜索回到原来的目录浏览。
5. 在顶部改词，检查快速面板与已提交结果各自的状态；Enter 才提交新词。Escape/点外部收起面板。
6. 切换异常场景，使用重试或刷新继续操作。所有内容、延迟、移动/改名与删除反馈都是内存模拟。

## 场景

均以 `pages/front/index.html?scenario=<key>` 打开。

| key | 核对内容 |
| :--- | :--- |
| `search-quick` | 快速 8 项、总数与查看全部入口 |
| `search-results` / `search-page-two` | 127 项完整结果，首页与第二页 |
| `search-deep` | 文件进入所在目录，完整祖先、返回搜索入口 |
| `search-loading` | 隐藏旧数据与总数，显示加载提示与占位 |
| `search-blank` / `search-empty` | 空查询与 0 项结果分别表达 |
| `search-error` | 保留查询的失败态与可继续操作的重试 |
| `search-moved` | 同 ID 移动并改名后进入最新位置，说明变更 |
| `search-missing` | 目标不可用，留在结果；刷新后模拟移除该命中 |
| `search-network` | 位置查询暂时失败，可重试，不能冒充已删除 |
| `search-quick-loading` / `search-quick-error` | 快速面板加载/失败，仍可 Enter 查看全部 |

原型历史在内容 iframe 内模拟，并在共享外壳的当前历史项中保存刷新恢复信息；产品的 URL 和浏览器历史承诺见设计说明。
原型不模拟真实登录、权限、HTTP、SQLite、并发变更事务或设备写入，不能据此认定 Issue 功能验收通过。

## 自检状态

2026-10-15 本机浏览器原型自检通过：127 项按 50/50/27 遍历，ID 去重后仍为 127；快速面板 8 项及
查看全部、Enter、Escape、草稿清空不改变已提交结果、改页长、第二页进入目录再返回、浏览器后退/刷新、
四层祖先导航、空查询/无结果/加载/错误与重试、移动/改名、目标不可用后刷新均已检查。
使用真实鼠标与焦点交互，`elementFromPoint` 确认快速面板位于内容上方；默认桌面与 720 px 窄屏已截图，
窄屏结果和完整路径未产生横向溢出。脚本语法与本地资源/文档链接检查通过，浏览器未记录 JS 错误。

截图保存在忽略目录 `build/search-prototype-evidence/`，仅为这版原型的本地审阅证据。
原型模拟不证明真实服务端排序/分页、账号隔离或请求乱序已经修复；产品的独立 SQLite、真实构建浏览器、
全量门禁及用户验收状态统一见[功能说明](../features/global-search.md#验证与验收)，不由原型自检替代。

[返回原型说明](README.md) · [返回设计说明](../design/global-search-navigation.md)
