# 浏览器验证证据

UI 交付运行真实构建产物并截图，验证范围按实际执行的路径说明。
门禁见 [AGENTS.md §7](../../AGENTS.md#7-验证门禁)。

## 浮层与事件

浮层用 `document.elementFromPoint` 采样，确认最上层确实是面板自身的元素。子元素提高
`z-index` 不能越过父容器的层叠上下文；iframe 原型隔离了容器，也不能证明真实页面的层叠关系。
[失败消息面板](../slices/24-write-failure-notifications.md)的侧栏必须参与正确的层叠排序。

依赖 `mousedown` 或焦点的交互使用真实鼠标事件，获得焦点后再验证键盘行为。
`element.click()` 只派发 click，无法覆盖点击外部收起、焦点切换、Escape 等完整事件顺序。
[全局搜索](../slices/43-global-file-search.md)是需要这种验证的例子。

## mock 的范围

静态服务加载真实构建产物并 mock `fetch`，可验证正常、空态、错误和流式响应的前端处理。
它不能证明请求通过真实后端，也不能证明文件写进真实设备。
[GC 进度](../slices/45-gc-execution-progress.md)的 NDJSON 渲染和一次真实设备 GC 的全链路
证据是两个不同范围，报告时分别说明。

需要后端或硬件证据时遵守 [AGENTS.md §6](../../AGENTS.md#6-真实环境安全)。合成设备测试、
AI 自验证与用户黑盒验收分别描述，不能套用旧任务的环境授权。

## 文件列表、分享与 GC 回归

`web-ui/tests/frontend-browser.mjs` 使用真实构建产物、本机 HTTP 合成 API 和 Chromium，
记录请求方法、路径、参数、请求体与截图，并阻止访问其他来源。覆盖列表请求乱序、隐藏选择、
批量确认目标、自定义分享到期与浅/深 GC 断流；GC 用量加载、查询失败及旧空闲快照不能解除
执行保护。浏览器显式设置时区，文件与目录分享分别在 UTC、Asia/Shanghai 下验证自定义到期
时间正确转换为 RFC3339 绝对时刻，避免宿主时区造成误报。`ZV_BASELINE=1` 与 `ZV_DIST` 可对审查基线
产物运行四项负对照。`ZV_UPLOAD_NEGATIVE=1` 对修订前 PR 构建运行上传完成后
搜索、排序、每页条数三个负对照；正常运行还验证跨目录、卸载和上传失败不恢复旧查询。驱动由验证环境的 `PLAYWRIGHT_MODULE` 与 `CHROMIUM` 提供，不增加
项目依赖。证据输出在忽略目录 `build/frontend-evidence/`，不能解释为真实后端或硬件实测。

`node --test web-ui/tests/*.test.mjs` 包含 GC 读取异常、提前 EOF、损坏行、无末尾换行、
成功终止后断流及明确失败事件的单元回归。

当前安全修复的 AI 自验证已通过：本机 `make build`、25 项前端单元测试和 46 项真实 Chrome
浏览器回归；已人工检查目录确认、批量目标、分享会话及 GC 未知态截图。该结论只涵盖构建产物
与合成 HTTP API 的交互，仍待用户黑盒验收，不代表真实后端或硬件验收。

[返回工程约束](README.md)
