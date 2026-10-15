# 开发与构建

技术栈与依赖准入见 [AGENTS.md §1](../AGENTS.md#1-项目边界)，模块分工见[架构概览](architecture.md)。

## 开发流程

以完整需求、问题或重构目标组织任务，按需设计和确认，在已确认范围内连续实现与自验证。
阶段、设计说明、原型适用范围与验收状态见[开发流程](development-workflow.md)，功能依据从
[功能目录](features/README.md)按主题进入。本页说明开发环境与执行命令。

## 开发环境

项目开发可使用本机环境或云端环境，按任务选择模拟测试或已授权设备的真机验证。
SQLite 切换后的真实 HM-SMR/ZBD 验收结论见
[SQLite 切换验收](slices/54-sqlite-metadata.md#3-测试与验收)。

未修改底层存储行为时，可在云端或本机使用模拟 zone 完成测试，不重复要求真机验收。
模拟验证使用独立测试配置、SQLite 文件、上传缓存和合成设备，按改动类型执行相应自动化、
构建及界面验证；接入真实后端的模拟 zone 测试可验证业务流程，静态页面或 mock 后端的
证明范围仍见[浏览器验证](engineering/browser-verification.md)。

底层存储行为包括设备探测与 zonefs I/O、顺序写入与对齐、zone 分配、Reset/GC、内容账本
持久化及崩溃对账等。涉及这些行为时，按具体改动确定模拟测试覆盖范围及是否需要补充真机
验证；真实设备操作继续遵守 [AGENTS.md §6](../AGENTS.md#6-真实环境安全)。
模拟结果按模拟环境记录，不写成新增真机验证，也不撤销已有用户真机验收结论。

### 本机真实设备

本机已授权设备的身份如下；操作权限及适用边界统一见
[AGENTS.md §6 的本机设备专项授权](../AGENTS.md#6-真实环境安全)。

| 项目 | 值 |
| :--- | :--- |
| 主机 | `fedora.lan` |
| 授权时设备路径 | `/dev/sda` |
| 型号 | `HSH721414ALN6M0` |
| 序列号 | `VFG45YYC` |
| WWN | `0x5000cca274c1e7e1` |

使用前只读核对 WWN/序列号，按稳定身份定位这块盘；路径或主机名不是可转移到另一块设备的
授权依据。真机验证可使用独立测试配置、SQLite 文件和上传缓存，自动化测试继续采用下文的
隔离 fixture 与合成设备。设备准备方法见[部署说明](deployment/devices.md)，实际验证结果归入
对应功能说明；设备授权本身不代表验收通过。

### 公网 S3 测试服务

当前使用 Cloudflare R2 的专用 `zonevault` 桶作为外部 S3 兼容服务测试环境；使用权限见
[AGENTS.md §6](../AGENTS.md#6-真实环境安全)。该配置用于经公网认证访问 S3 API，
不要求开启桶的匿名公开访问。

| 参数 | 值 |
| :--- | :--- |
| Endpoint | `https://11ce74d0f7d97df11edb7cd9b5f82eef.r2.cloudflarestorage.com` |
| Bucket | `zonevault` |
| Region | `auto`，在 ZoneVault 同步目标中显式填写 |
| 签名 | V4（`s3v4`） |
| 寻址 | Path-Style（`path`） |
| 请求校验和 | `request_checksum_calculation=when_required` |
| 本机参数与凭据文件 | 仓库根目录 `.s3-test.json`，权限 `0600`，不纳入 Git |

本机 JSON 文件保存连接参数及 S3 的 `accessKeyId`、`secretAccessKey`，不保存 Cloudflare
账户 API 令牌；客户端或验证脚本显式读取，`zonevaultd` 不自动加载此文件。更换机器需单独
配置凭据，不在文档中复制密钥。R2 的 region 约定见
[官方 S3 API 文档](https://developers.cloudflare.com/r2/api/s3/api/)。

AWS CLI 使用 `AWS_REQUEST_CHECKSUM_CALCULATION=when_required`，同时配置路径寻址
和 V4 签名；JSON 中的 `requestChecksumCalculation` 记录该取值，不代表客户端会自动应用。
ZoneVault 外部同步的客户端和分段上传器已有相同设置，保留 V4 签名及 SDK 默认响应校验，
见[同步部署说明](deployment/s3-sync.md)。公网测试只使用本轮唯一对象前缀，结束后清理本轮
对象和未完成分段会话；完整双向同步测试要求运行前桶为空。

当前服务的验证范围与结果见 [R2 兼容性验证](features/r2-s3-compatibility.md)。此前使用的
`s3.cstcloud.cn` / `zou` 已从当前测试配置替换，其不兼容结论保留在
[旧服务验证说明](features/public-s3-compatibility.md)，不能套用于 R2。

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

S3 客户端验证使用 AWS CLI 或独立 SDK。当前测试与验收不包含 `rclone` 及其挂载专项，
不将其安装或验证列为环境缺项；通用 S3 协议与 Range 行为仍按各功能契约验证。

改动类型对应的门禁以 [AGENTS.md §7](../AGENTS.md#7-验证门禁) 为准。文档修改同批执行
[文档巡检](maintenance/review.md)。

[返回文档目录](README.md)
