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

用户提供以下专用空桶作为外部 S3 兼容服务测试环境；使用权限见
[AGENTS.md §6](../AGENTS.md#6-真实环境安全)。

| 参数 | 值 |
| :--- | :--- |
| Endpoint | `https://s3.cstcloud.cn` |
| Bucket | `zou` |
| 签名 | V4（`s3v4`） |
| 寻址 | Path-Style（`path`） |
| 验证使用的 Region | `us-east-1`，与 ZoneVault 留空时的默认值一致 |
| 请求校验和 | `request_checksum_calculation=when_required` |
| 本机参数与凭据文件 | 仓库根目录 `.s3-test.json`，权限 `0600`，不纳入 Git |

本机 JSON 文件保存连接参数及 `accessKeyId`、`secretAccessKey`；客户端或验证脚本显式读取，
`zonevaultd` 不自动加载此文件。更换机器需单独配置凭据，不在文档中复制密钥。
该服务不能正确处理带可选校验和的 `aws-chunked` 请求体：可能拒绝请求，也可能将封装
字节存入分段上传对象并返回成功。使用 AWS CLI 验证时设置
`AWS_REQUEST_CHECKSUM_CALCULATION=when_required`，同时配置路径寻址和 V4 签名；
JSON 中的 `requestChecksumCalculation` 字段记录该取值，不代表客户端会自动应用。
ZoneVault 外部同步的 S3 客户端和分段上传器均显式设置 `when_required`，保留 V4 签名
及 SDK 默认响应校验；兼容策略见[同步部署说明](deployment/s3-sync.md)。

测试优先使用带随机标识的平面对象名。带 `/` 的对象名会在该服务上自动生成目录占位，
删除文件后目录仍可能出现在列表中，需在清理本次文件后再清理本次生成的空目录。

2026-10-15 已通过 AWS CLI 基础读写及 ZoneVault 双向 11 MiB 对象的完整字节数、SHA-256
校验，并修复请求校验和封装及目录占位的兼容问题。**完整双向同步兼容验收未通过**。
后续 [ETag 专项验证](features/public-s3-compatibility.md)明确了扩展名相关的缺失标签、
上传与列表标识不一致、分段完成标签不随内容变化，以及部分扩展名的原始字节回读异常。
此服务保留用于兼容性测试，不能作为已验证可靠的双向同步目标或任意字节存储。
同步工具与验收范围见[桶同步验证](slices/36-s3-bucket-sync.md#6-维护约束与验证边界)。
本轮使用独立 SQLite 与合成 zone，公网测试数据已清理；不代表真实硬盘端到端或用户验收，
也不涉及当前版本范围外的超过 5 GiB 对象验证。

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
