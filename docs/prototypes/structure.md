# 原型组织与维护

## 目录职责

| 产物路径（相对 `designs/zonevault/`） | 职责 |
| :--- | :--- |
| `index.html` | 原型导航 |
| `styles.css` | 共享 token 与组件样式 |
| `js/prototype-kit.js` | 正常、空态、错误态的场景切换条 |
| `assets/fonts/` | 随包字体，见[来源说明](font-notices.md) |
| `pages/` | 真实路由页面，目录分段与 `App.tsx` 对齐 |
| `components/` | 无独立路由的浮层、全屏态与可复用片段 |
| `_d_meta.json` | 设计工具生成的产物元数据 |

`pages/front/index.html` 和 `pages/admin/index.html` 分别承载共享侧栏，通过 iframe 加载
内容片段。新增内容视图时在外壳加 `data-view` 入口，内容文件只保留自身内容区，避免复制整套
侧栏。涉及当前目录的上传等交互由内容片段向 `window` 暴露函数，外壳通过 `iframe.contentWindow`
调用；导航、登出由外壳处理。

## 修改约定

1. 根据 [App.tsx](../../web-ui/src/App.tsx) 判断放在页面还是组件目录。
2. 复用共享样式和 `initScenarioBar`，覆盖正常、空态、错误态。
3. 在原型首页增加或更新入口，注明关联功能或设计说明；设计结论与确认范围同步该说明。
4. 同一路由/组件一般原地修订，不保留并行历史稿。需要长期并存的不同侧面须说明用途。
5. 使用设计工具时明确输出到 `designs/zonevault/`，最终交付仍是本地可浏览产物。

## 存储桶的两个保留入口

[桶级公开读设计](../slices/31-s3-bucket-public-read.md)保留两份用途不同的确认稿：

- [基础新建/解绑](../../designs/zonevault/pages/front/index.html?view=s3-buckets)：[桶绑定设计](../slices/25-s3-endpoint-and-buckets.md)的基础交互。
- [桶级公开读](../../designs/zonevault/pages/front/index.html?view=s3-buckets&prototype=bucket-public-read)：
  公开读开关、确认/失败场景及链接用法。

这两份属于既有的明确例外，不据此扩展并行历史稿。数据操作均为内存模拟，真实目录选择器以
React 的逐级选择为准。线上历史镜像不再作为维护入口。

[返回原型说明](README.md)
