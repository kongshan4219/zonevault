# SQLite fixture 的隔离与清理

数据库测试使用 `/srv/cache` 下的独立 SQLite 文件，绝不读取运行 `config.json` 或业务库。
安全边界见 [AGENTS.md §6–§7](../../AGENTS.md#6-真实环境安全)，切换见[切片 54](../slices/54-sqlite-metadata.md)。

## 生命周期

`internal/testdb` 只提供建库、真实基线 SQL 建表和目录清理；各包保留自己的服务装配及清行
边界。常规业务测试每包建立独立文件库，表名及索引名加 `zvtest_` 前缀；包内 setup 完整清行，
建表清单从 `sqlite_schema` 回读。设备表 fixture 在基线之后应用 `devices_registration` 迁移，
`CreateAll` 不把该 ALTER 迁移误当成新表重复执行。S3 同步保留两个独立前缀槽位，结构变更测试用独占前缀；
迁移和连接层测试每例使用临时文件库。

主要集成测试不用内存数据库，运行时的 WAL、FULL、时间转换和读写连接设置也用于 fixture。
每包后台工作必须在测试结束前停止，不能把协程带到下一次清行。首次建表成功才标记 ready，
失败后可重新尝试。

## 磁盘与清理

- 共用 fixture 根目录为 `/srv/cache/zonevault-sqlite-tests`，每次运行创建随机 `zvtest-*`
  子目录，写入本项目标记并持有 `fixture.lock`。TestMain 关闭连接后删除本次目录。
- `GOCACHE`、`GOTMPDIR` 和测试 `TMPDIR` 由 Makefile 指向 `/srv/cache`，避免 `/tmp` 的
  tmpfs 承载大批数据库或测试文件。合成 zone 的目录仍需支持 `O_DIRECT`。
- `make test-clean` 只扫描上述固定根目录，跳过没有本项目标记、软链接或仍持锁的目录。
  不接受 config.json 或任意路径参数，不连接 MySQL，不删除正式数据库。
- 必须在没有测试运行时清理；脚本不替代这个约定。未留下本项目标记的异常初始化目录须人工
  核对，不扩大自动删除范围。

## 回归

改 fixture 后检查完整清行、重复及乱序隔离、双槽位、后台协程收尾和真实 schema 一致性。
相关包通过后运行 `make test`（`-p 1`、`-timeout 3600s`），不以历史耗时作为性能保证。

[返回工程约束](README.md)
