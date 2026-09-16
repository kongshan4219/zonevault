# Agent Note: 共用 MySQL fixture 的隔离依靠完整清行

Status: implemented

关联：[切片 48](../../../../docs/slices/48-test-fixture-speedup.md) §1、§2、§4。
依据：原决定与本次补录均为 2026-09-16；实现提交 `2a28eb2`，验收和历史测量见原切片。

## Problem

逐测试重放建表、变表与删表占据了绝大部分测试耗时。共用表减少 DDL，却把隔离责任转移到
每次测试前的清行；以后新增表、引入并行或复用 fixture 时，容易无意破坏这项前提。

## Decision

每个相关包共用按真实迁移建立的 `zvtest_` 前缀表，在 fixture 的 setup 阶段清行。表名清单在
首次建表后从 `information_schema` 回读，新增 fixture 表必须进入同一个建表入口，否则首次
回读后的清单不会覆盖它。代表实现见 [HTTP 测试 fixture](../../../../internal/httpapi/auth_handlers_test.go)
中的 `ensureSharedTables`、`truncateSharedTables` 和 `listPrefixed`。

包内测试串行，后台工作必须在下一个测试开始前收尾；涉及这些前提的修改必须重新核对隔离。
[S3 改表结构测试](../../../../internal/s3/public_test.go) 使用独占 fixture，
[S3 同步测试](../../../../internal/s3sync/fixture_test.go) 保留两个槽位，迁移测试仍逐测试隔离。
前缀形状和安全边界以根 [AGENTS.md](../../../../AGENTS.md) §6 为准。

## Alternatives considered

- **手写清行表名清单。** 容易看懂，少一次元数据查询；新增表漏登记会污染后续测试，原切片
  选择建表后回读实际表名。回读成本只发生一次。
- **在 teardown 清行。** 清理紧跟当前测试；清理未执行时会影响下一测试，因此选择 setup。
- **使用 `sync.Once` 包住建表。** 是常见的一次初始化工具，但首次建表失败仍会消耗 Once，
  之后测试无法重试；当前用仅在建表成功后置位的 `sharedReady`。
- **抽公共 fixture 包。** 可以集中维护重复逻辑，但会把提速变成跨包重写；用户在切片 48
  明确选择仅调整建表次数，公共抽象留待后续单独决策。

## Consequences

切片 48 的历史记录为全量从 7526 秒降至 435 秒；这是当时环境的结果，不是本次测量或持续
性能保证。代价是维护者必须保持串行、清行覆盖和独占 fixture 的边界，不能只看测试函数签名
就认为每次获得一套新表。

验证依据与乱序、重复运行、变更测试结果见原切片 §3–§4；[Makefile](../../../../Makefile) 保留
当前全量门禁及残表清理入口。本次只读核对 fixture 和来源文档，未连接数据库或重新执行测试。
