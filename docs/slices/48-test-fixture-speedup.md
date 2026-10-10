# 切片 48：测试 fixture 提速

状态：原 MySQL fixture 已验收；SQLite 文件库由[切片 54](54-sqlite-metadata.md)接替，当前规则见下方链接。

每个测试包复用迁移建表结果，通过每次 setup 完整清行保持隔离。

## 1. 设计依据

逐测试重放迁移使测试时间主要耗在 DDL 和数据库往返。采用每包建一次表、每次 setup 清行，
包内保留服务装配和清行边界，SQLite 连接与真实 SQL 建表共用小型辅助工具。完整理由和边界见[fixture 说明](../engineering/sqlite-fixtures.md)。

## 2. 实现

多数包共用一套表，S3 同步保留两个槽位，改表测试独占，迁移测试逐测试隔离。
表名清单从实际建表结果读取；首次建表成功才标记 ready，失败后允许重试。
前缀、串行、后台协程收尾和残留目录清理由[fixture 说明](../engineering/sqlite-fixtures.md)统一维护。

## 3. 验收标准

重复和乱序运行不能泄漏行；改表测试不能污染共用结构；新表必须进入清行清单。
全量门禁仍为 `make test`，使用 `/srv/cache` 与 `-p 1`。历史耗时不作为持续性能保证。

## 4. 维护约束与验证边界

包内串行、每次 setup 清行、改表测试独占、双槽位前缀及残留目录清理，统一见[SQLite fixture](../engineering/sqlite-fixtures.md)。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
