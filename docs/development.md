# 开发与构建

技术栈与依赖准入见 [AGENTS.md §1](../AGENTS.md#1-项目边界)，模块分工见[架构概览](architecture.md)。

## 开发流程

以完整需求、问题或重构目标组织任务，按需设计和确认，在已确认范围内连续实现与自验证。
阶段、设计说明、原型适用范围与验收状态见[开发流程](development-workflow.md)，功能依据从
[功能目录](features/README.md)按主题进入。本页说明开发环境与执行命令。

## 开发环境

日常项目开发默认在云端环境进行。SQLite 切换后的真实 HM-SMR/ZBD 验收结论见
[SQLite 切换验收](slices/54-sqlite-metadata.md#3-测试与验收)。

未修改底层存储行为时，直接在当前云端环境使用模拟 zone 完成测试，不重复要求真机验收。
模拟验证使用独立测试配置、SQLite 文件、上传缓存和合成设备，按改动类型执行相应自动化、
构建及界面验证；接入真实后端的模拟 zone 测试可验证业务流程，静态页面或 mock 后端的
证明范围仍见[浏览器验证](engineering/browser-verification.md)。

底层存储行为包括设备探测与 zonefs I/O、顺序写入与对齐、zone 分配、Reset/GC、内容账本
持久化及崩溃对账等。涉及这些行为时，按具体改动确定模拟测试覆盖范围及是否需要补充真机
验证；真实设备操作继续遵守 [AGENTS.md §6](../AGENTS.md#6-真实环境安全)。
模拟结果按模拟环境记录，不写成新增真机验证，也不撤销已有用户真机验收结论。

## 配置

仓库根目录的 `config.json` 不纳入版本控制。配置格式与启动边界见
[基础配置](deployment/configuration.md)，设备和 S3 等可选能力见[部署目录](DEPLOYMENT.md)。
开发与自验证使用真实配置时必须遵守 [AGENTS.md §6](../AGENTS.md#6-真实环境安全)。

## 常用命令

```sh
# 先重建前端，再启动 Go 服务，读取根 config.json
make dev

# 先构建前端，再把内嵌产物的 Go 二进制输出到 build/
make build

# 使用 /srv/cache 中的 Go 缓存，逐包运行测试
make test
```

`make dev` 会启动服务并执行启动对账，同一配置只能运行一个实例，不能用来替换用户的活动实例。
`make build` 不启动服务、不覆盖已安装的二进制。不要使用 `go install` 交付开发构建。

## 前端

源码位于 `web-ui/`，使用 React、TypeScript 与 Vite。`make dev` 和 `make build` 都先执行
`npm --prefix web-ui run build`，保证 Go 嵌入的是最新前端产物。
交互原型与真实 React 源码独立，见[原型说明](prototypes/README.md)。

## 测试

Go 测试使用 `/srv/cache` 中独立 SQLite 文件，不读取运行配置；设备测试使用合成标识与临时
目录。`make test-clean` 只清理带本项目标记且未持锁的残留 fixture，必须在没有测试运行时执行。
详细隔离规则见 [SQLite fixture](engineering/sqlite-fixtures.md)，UI 证据要求见
[浏览器验证](engineering/browser-verification.md)。

改动类型对应的门禁以 [AGENTS.md §7](../AGENTS.md#7-验证门禁) 为准。文档修改同批执行
[文档巡检](maintenance/review.md)。

[返回文档目录](README.md)
