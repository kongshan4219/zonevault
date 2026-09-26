# 开发与构建

技术栈与依赖准入见 [AGENTS.md §1](../AGENTS.md#1-项目边界)，模块分工见[架构概览](architecture.md)。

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

Go 测试连接 `config.json` 指向的 MySQL，只操作 `zvtest_` 前缀表；普通设备测试使用合成标识
与临时目录。清理残表只能在没有测试运行时执行 `make test-clean`。
详细隔离规则见 [MySQL fixture](engineering/mysql-fixtures.md)，UI 证据要求见
[浏览器验证](engineering/browser-verification.md)。

改动类型对应的门禁以 [AGENTS.md §7](../AGENTS.md#7-验证门禁) 为准。文档修改同批执行
[文档巡检](maintenance/review.md)。

[返回文档目录](README.md)
