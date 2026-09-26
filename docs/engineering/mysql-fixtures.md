# MySQL fixture 的隔离与性能

测试连接根 `config.json` 指向的 MySQL，只允许操作 `zvtest_` 前缀表。
安全边界与命令见 [AGENTS.md §6–§7](../../AGENTS.md#6-真实环境安全)；功能入口见
[切片 48](../slices/48-test-fixture-speedup.md)。

## 共用表的前提

每个相关包按真实 SQL 迁移建立一次测试表，每个测试的 setup 清空行。表名清单在首次建表后从
`information_schema` 回读；新增 fixture 表必须走同一建表入口，否则清单会漏表。
代表实现为 [HTTP fixture](../../internal/httpapi/auth_handlers_test.go) 的
`ensureSharedTables`、`truncateSharedTables`、`listPrefixed`。

包内测试保持串行，后台工作必须在下个测试前收尾。改表结构的测试独占 fixture，迁移测试仍逐
测试隔离，S3 同步保留两个槽位。MySQL CHECK 约束名也按前缀改写，避免同库不同测试表相互冲突。

| 使用范围 | 前缀形状 | 源码 |
| :--- | :--- | :--- |
| 多数包共用表 | `zvtest_<pid>_` | [auth](../../internal/auth/auth_test.go) |
| S3 同步两个槽位 | `zvtest_<pid>_a_`、`zvtest_<pid>_b_` | [同步 fixture](../../internal/s3sync/fixture_test.go) |
| S3 改表结构测试 | `zvtest_iso<pid>_<n>_` | [S3 fixture](../../internal/s3/s3_test.go) |
| 迁移测试 | `zvtest_<pid>_<序号>_` | [迁移 fixture](../../internal/migrate/migrate_test.go) |

## 为什么这样做

逐测试重放全套 DDL 会把时间耗在 MySQL 建表与网络往返；共用表将隔离责任转移到完整清行。
手写清行表名容易漏掉新增表，teardown 清理失败会污染下一测试，所以采用“建表后回读清单 +
每个 setup 清行”。首次建表成功后才置 `sharedReady`，避免 `sync.Once` 消耗失败尝试后无法重试。

保持包内独立 fixture，没有为提速抽跨包公共框架。[Makefile](../../Makefile) 的 `-p 1`
控制包间 DDL 争用；`GOCACHE`、`GOTMPDIR` 固定在 `/srv/cache`，避免本机 `/tmp` 内存盘
承载大批测试临时数据。合成 zone 文件的目录还须支持真实写入代码所需的 `O_DIRECT`。

## 清理与验证

测试正常结束自行删表；中断残表使用 `make test-clean`，只能在没有测试运行时执行，因为它会
删除所有 `zvtest_` 表，包括其它测试正在使用的表。

改 fixture 后先跑受影响包，再按根契约跑全量；重点检查乱序/重复运行隔离、后台协程结束、
新增表进入清行清单、改表测试保持独占。不能据历史耗时承诺当前性能或省略门禁。

[返回工程约束](README.md)
