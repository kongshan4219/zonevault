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
前缀的 `zvtest_` 层是根 [AGENTS.md](../../../../AGENTS.md) §6 的硬约束，后缀由各包定义：

| 使用范围 | 前缀形状 | 源码依据 |
| :--- | :--- | :--- |
| 多数包共用表 | `zvtest_<pid>_` | [auth fixture](../../../../internal/auth/auth_test.go) |
| S3 同步两个槽位 | `zvtest_<pid>_a_`、`zvtest_<pid>_b_` | [同步 fixture](../../../../internal/s3sync/fixture_test.go) |
| S3 改表结构测试 | `zvtest_iso<pid>_<n>_` | [独占 fixture](../../../../internal/s3/s3_test.go) |
| 迁移测试逐测试隔离 | `zvtest_<pid>_<序号>_` | [迁移 fixture](../../../../internal/migrate/migrate_test.go) |

### 测试运行环境

[Makefile](../../../../Makefile) 固定将 Go 构建缓存和测试临时文件放在 `/srv/cache` 的磁盘目录，
全量包顺序执行。其注释记录了两项前提：本机 `/tmp` 是内存盘，将 Go 缓存和临时文件放在那里
曾导致 OOM；多包并发 DDL 曾因真实 MySQL 的资源争用拖到超时。fixture 提速不自动取消这两项约束。
具体命令以根契约 §7 和 Makefile 为准。

## Alternatives considered

- **手写清行表名清单。** 容易看懂，少一次元数据查询；新增表漏登记会污染后续测试，原切片
  选择建表后回读实际表名。回读成本只发生一次。
- **在 teardown 清行。** 清理紧跟当前测试；清理未执行时会影响下一测试，因此选择 setup。
- **使用 `sync.Once` 包住建表。** 是常见的一次初始化工具，但首次建表失败仍会消耗 Once，
  之后测试无法重试；当前用仅在建表成功后置位的 `sharedReady`。
- **抽公共 fixture 包。** 可以集中维护重复逻辑，但会把提速变成跨包重写；用户在切片 48
  明确选择仅调整建表次数，公共抽象留待后续单独决策。
- **放开多包并发。** 可以重叠包执行时间，但原切片 §1.4 说明并发 DDL 会加重数据库争用，
  没有解决逐测试建表的根因；所选方案保留 `-p 1`。

## Consequences

切片 48 在 2026-09-16 的历史测量中，单条 `CREATE`/`ALTER TABLE` 约 0.2–1.2 秒，`DELETE`
约 1 毫秒，逐测试 DDL 占耗时约九成。全量从约 7526 秒降到 wall 435 秒，`internal/httpapi`
从约 2529 秒降到 115 秒；单包不再需要额外增加 `-timeout`。这些是原切片的环境与结果，
不是本次测量或持续性能保证。

代价是维护者必须保持串行、清行覆盖和独占 fixture 的边界，不能只看测试函数签名就认为每次
获得一套新表。测试正常跑完由各包清理；中断可能留下表，`make test-clean` 会清理全部
`zvtest_` 表，包含其它正在运行的测试所用的表，因此只能在没有测试运行时执行。

验证依据与乱序、重复运行、变更测试结果见原切片 §3–§4；[Makefile](../../../../Makefile) 保留
当前全量门禁及残表清理入口。本次只读核对 fixture 和来源文档，未连接数据库或重新执行测试。
