# 浏览器验证证据

UI 交付运行真实构建产物并截图，验证范围按实际执行的路径说明。
门禁见 [AGENTS.md §7](../../AGENTS.md#7-验证门禁)。

## 浮层与事件

浮层用 `document.elementFromPoint` 采样，确认最上层确实是面板自身的元素。子元素提高
`z-index` 不能越过父容器的层叠上下文；iframe 原型隔离了容器，也不能证明真实页面的层叠关系。
[失败消息面板](../slices/24-write-failure-notifications.md)的侧栏必须参与正确的层叠排序。

依赖 `mousedown` 或焦点的交互使用真实鼠标事件，获得焦点后再验证键盘行为。
`element.click()` 只派发 click，无法覆盖点击外部收起、焦点切换、Escape 等完整事件顺序。
[全局搜索](../features/global-search.md)是需要这种验证的例子。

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

当前安全修复的 AI 复验已完成（2026-10-15）：本机 `make build`、25 项前端单元测试和
46 项真实 Chrome 浏览器回归均通过，浏览器运行前后 HTML、CSS、JS 构建指纹一致。
已检查目录确认、批量目标、自定义分享校验、分享会话及浅/深 GC 未知态截图；确认浮层位于
最上层，断流后的用量查询失败时执行按钮保持禁用。

| 验证主题 | 已通过的行为 |
| :--- | :--- |
| 列表与异步刷新 | 目录、分页、搜索、排序及追加请求的迟到成功/失败不覆盖当前列表；旧上传回调不恢复旧查询，离开目录或卸载后不再刷新 |
| 批量目标 | 替换批次清空隐藏选择，追加保留可见选择；重开确认使用新目标，确认名称、数量与请求 ID 一致，双击只提交一次 |
| 分享有效期 | 文件与目录的空白、过去、清空及非法自定义值均不发请求；UTC 与 Asia/Shanghai 下正确转换绝对到期时间；旧会话响应不覆盖新弹窗 |
| GC 结果与保护 | 断流及提前 EOF 进入未知态；明确终止结果保持成功/失败；用量加载、失败及迟到空闲快照不能解除重复执行保护 |

用户已接受上述验证结果并批准合并。证据仍只涵盖构建产物与合成 HTTP API 的交互，
不代表新增了用户独立黑盒测试、真实后端或硬件验收证据。

## 全局搜索与路径导航

`web-ui/tests/global-search-browser.mjs` 复用真实前端构建，提供隔离的本机合成 HTTP API，
覆盖完整搜索、分页、目录来处与返回、权威祖先链、目标变化以及成功/失败响应乱序。
通过 `PLAYWRIGHT_MODULE` 和 `CHROMIUM` 使用验证环境驱动；截图及请求记录写入
`build/global-search-evidence/`，页面只允许访问该次测试来源。

设置 `ZV_SEARCH_PREVIEW=1` 可启动同一合成数据的本机审阅服务，终端显示随机端口 URL，
通过 SIGTERM 或 Ctrl-C 结束；它加载真实构建，但不能替代真实后端或硬件验收。
本功能最终验证结论与未验证事项统一见[全局搜索验收](../features/global-search.md#验证与验收)。

### 真实 Go 后端链路

`scripts/search-e2e.go` 使用 `internal/testdb.Open` 新建并持锁保护 `/srv/cache` 中的独立 fixture，
执行全部真实迁移，播种两个普通账号和合成文件元数据，随后关闭播种连接，启动 `build/zonevaultd`。
真实进程使用专属配置、SQLite、缓存和随机回环端口，提供嵌入页面及所有业务接口；不读取根目录
运行配置。完整进程需要正式表名，但这些表只存在于本次新建的独立文件库内。

配合 `web-ui/tests/global-search-e2e.mjs`，浏览器通过真实登录表单取得 Cookie，再检查：

- 两账号分别 127／17 项，50、10、200 页长下逐页 ID、稳定排序、完整父路径及总数一致；排除回收站。
- 文件打开父目录、文件夹打开自身、根文件、五层祖先及重复名称祖先按 ID 导航，返回页码与刷新/历史恢复。
- 双向越权目录/定位返回 404，伪造 ownerId 不改变归属，未登录返回 401，同一浏览器换账号不残留旧结果。
- 通过正常接口移动/删除目标后重新定位；真实后端响应仅延迟交付，覆盖快速改词、翻页及目录切换的迟到响应。
- 真实鼠标、焦点、Escape、外部收起、浮层 `elementFromPoint` 与桌面/窄屏截图。

先执行 `make build`，并按本机已有驱动设置 `PLAYWRIGHT_MODULE`、`CHROMIUM`，再运行：

```sh
env GOCACHE=/srv/cache/zonevault-go-build-cache GOTMPDIR=/srv/cache/zonevault-go-tmp \
  TMPDIR=/srv/cache/zonevault-go-tmp go run scripts/search-e2e.go
```

报告、请求响应记录、截图、二进制 SHA-256 与启动日志保存在忽略目录 `build/global-search-e2e/`；
不记录登录请求体或 Cookie。正常结束或向启动器发送 SIGTERM/Ctrl-C 时，只停止它启动的 Go 实例，
再删除本次 fixture。异常残留遵循 [SQLite 清理规则](sqlite-fixtures.md)，不在测试运行时清理。

在相同命令末尾追加 `-serve` 可新建一套供人工验收的环境，保持运行至 SIGTERM/Ctrl-C。
`build/global-search-acceptance/environment.json` 提供本机入口、启动器 PID 和 manifest 位置；
manifest 中的两个随机口令只供此次验收，权限为 0600，不提交或同步到 Issue。停止后 fixture 与口令删除。

此环境的设备、上传任务、内容账本和段表为空，文件只含合成元数据；可验证真实认证、查询与导航链路，
不能用于验证预览/下载字节、上传落地或真实设备行为。原生输入法仍须手工验证。

[返回工程约束](README.md)
