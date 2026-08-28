# 切片 00:Schema 引导与启动校验

状态:实现完成,待用户黑盒验收
分支:`feature/slice-00-schema-bootstrap`

## 1. 可行性

**解决的问题。** 后面每个业务切片都要建表。没有一层统一机制,建表会退化成手工 `mysql <` 或散
落在 Go 代码里的 `CREATE TABLE`,数据库和代码会静默漂移 —— 部署到一半的库、被手工改过的表、
回滚了代码却没回滚库,都会变成运行期才暴露的故障。

**这个切片交付。** 进程启动时把数据库记录的版本与代码里实际存在的 `.sql` 文件集比对:缺的按序
执行,不一致的直接拒绝启动。

**项目边界(§1)。** 后端 Go、元数据库 MySQL 8.4、单一可执行文件,均未突破。新增唯一运行时依赖
`github.com/go-sql-driver/mysql` v1.10.0(连 MySQL 的必需依赖,间接依赖只有
`filippo.io/edwards25519`),已获用户同意。

**结论:做。**

## 2. 原型 / 4. 接口 —— 不适用

本切片没有用户可见界面,也不暴露 HTTP 接口,§4 的原型和接口两步在此为 N/A。唯一的人机界面是
`zonevaultd` 的启动输出和退出码。因此本切片不产生 `docs/HTTP_API.md` 内容。

## 3. 已确认的决策

| # | 决策 | 选定 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 校验强度 | 版本号 + 每个 `.sql` 的 SHA-256 | **仅比对版本号**:改动一个已执行过的文件不会被发现,库和代码静默不一致。**再加 `information_schema` 表结构逐列比对**:需要在 Go 里再维护一份期望结构,与 `.sql` 双份维护、容易漂移,收益不抵成本。 |
| 2 | 建表范围 | 只建 `schema_migrations` | **顺手建 users/sessions**:这两张表属于尚未确认的登录切片,等于提前定稿未确认 schema,与 §4"禁止一次性把整套数据库表设计完"冲突。 |
| 3 | 启动收尾 | 校验/建表完成后退出 0 | **常驻等待信号**:当前没有任何 HTTP 切片,没有监听端口,常驻什么也不做,验收时也不好判断成败。 |
| 4 | 测试环境 | 直接用 `config.json` 的连接 | **临时 Docker MySQL**、**testcontainers-go**:用户明确要求去掉临时 MySQL 约束。已同步修改 AGENTS.md §6/§7。 |

## 5. 数据

唯一新增表 `schema_migrations`,由 `internal/migrate/sql/0000_schema_migrations.up.sql` 创建。

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `version` | `INT UNSIGNED NOT NULL` PK | 迁移文件的 `NNNN` 前缀 |
| `name` | `VARCHAR(128) NOT NULL` | 迁移文件名的 `<name>` 部分 |
| `checksum` | `CHAR(64) NOT NULL` | 执行当时该文件的小写十六进制 SHA-256 |
| `state` | `ENUM('RUNNING','SUCCEEDED','FAILED') NOT NULL` | 行的生命周期 |
| `error_text` | `TEXT NULL` | `state=FAILED` 时的 MySQL 报错,截断到 2000 字节 |
| `started_at` | `DATETIME(3) NOT NULL` | 开始执行时刻 |
| `finished_at` | `DATETIME(3) NULL` | 结束时刻,`RUNNING` 期间为 NULL |

`ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`。

**版本 0000 是自举文件**:它创建 `schema_migrations` 自己,所以无条件执行(`IF NOT EXISTS`
保证幂等),执行后用 `INSERT IGNORE` 补上自己的行。这样版本 0 也在校验和链条里,不是盲区。

## 6. 文件约定

- 每个建表/改表/删表动作都是一个独立文件 `internal/migrate/sql/NNNN_<name>.up.sql`,由
  `go:embed` 编译进二进制 —— `.sql` 文件就是被执行的原文,不是副本。
- 编号从 `0000` 起连续,不允许缺号或重号;**一个版本一张表**,不把多张表塞进一个文件。
- 文件名必须匹配 `^[0-9]{4}_[a-z0-9_]+\.up\.sql$`;目录里出现任何不匹配的文件都是错误,不会被
  静默跳过。
- **已经执行过的 `.sql` 文件从此不可改动。** 需要改表就加下一个编号的文件写 `ALTER TABLE`。
  校验和检查就是这条约定的强制机制。没有 `.down.sql`,不做回滚。

## 7. 启动流程

1. 读 `config.json`(`-config` 可指定路径),校验 `mysql` 段。
2. 连库并 `Ping`,30s 超时。迁移连接开 `multiStatements`,应用连接池不开。
3. 取 MySQL 咨询锁 `GET_LOCK('zonevault:schema', 30)`,串行化并发启动的多个实例;锁是连接级
   的,所以在专用 `*sql.Conn` 上取和放。
4. 无条件执行 `0000`,补齐版本 0 的记录行。
5. 读全部记录行,做**相符校验**,任一条不满足即拒绝启动,错误消息点名具体文件/版本:
   - 存在 `state != 'SUCCEEDED'` 的行 → `ErrDirty`。MySQL 的 DDL 隐式提交、无法回滚,必须人工
     修复 schema 并删掉该行后才能再启动。
   - 已应用版本序列有缺口 → `ErrVersionGap`。
   - 记录的版本在代码里不存在 → `ErrUnknownVersion`(库比代码新,通常是回滚了代码没回滚库)。
   - 文件 SHA-256 与记录的 `checksum` 不等 → `ErrChecksumMismatch`。
6. 待执行 = 版本号大于已应用最大值的文件,按序执行。每个文件先插 `RUNNING` 行 → 执行 → 更新为
   `SUCCEEDED`;失败则更新为 `FAILED` 并写入 `error_text`,中止启动。
7. 释放锁,打印摘要,退出 0。

`-check` 只读模式:只做第 5 步的校验并列出待执行项,不写库(库未初始化时连
`schema_migrations` 都不会创建),发现待执行项或校验失败时退出 1,供运维和 CI 使用。

后续切片在第 7 步的"打印摘要"之后接上 HTTP 监听,前面的序列不改。

## 8. 涉及的文件

```
cmd/zonevaultd/main.go                        启动序列、-config / -check
internal/config/config.go                     读 config.json,只解析 mysql 段
internal/migrate/source.go                    go:embed 加载与静态校验迁移集
internal/migrate/migrate.go                   Runner:加锁、相符校验、按序执行
internal/migrate/sql/0000_schema_migrations.up.sql
```

`internal/config` 只定义本切片用得到的 `mysql` 段。`config.json` 里 `listen_addr`、
`cookie_secure`、`login_lock_*`、`*_ttl` 等键属于后面的切片,`encoding/json` 默认忽略未知键,
所以现在既不解析也不校验它们。

## 9. 验收标准

1. `env GOCACHE=/tmp/zonevault-go-build-cache go test ./...` 全绿(含 11 个直连 `config.json`
   数据库的用例)。
2. `go build -buildvcs=false -o /tmp/zonevault-dev-build ./cmd/zonevaultd` 通过。
3. 空库上 `zonevaultd -check` 报"not initialized"并退出 1。
4. 空库上 `zonevaultd` 创建 `schema_migrations`,打印迁移摘要,退出 0。
5. 再次运行 `zonevaultd`,报 up to date、不重复执行,退出 0;`zonevaultd -check` 退出 0。
6. 数据库里 `schema_migrations` 只有版本 0 一行,`state='SUCCEEDED'`,`checksum` 等于
   `0000_schema_migrations.up.sql` 的 SHA-256。

## 10. 契约变更记录

按决策 4 修改 AGENTS.md:

- §6 第 84 行:`测试只使用临时 MySQL、目录、配置、锁、日志和合成设备标识` →
  `测试使用 config.json 配置的 MySQL,以及临时目录、配置、锁、日志和合成设备标识`。
- §7 表格"数据库表结构"行:`对隔离临时 MySQL 运行全量测试` → `对 config.json 配置的 MySQL 运行
  全量测试`。
- §7 表格"CLI、启动或配置"行:构建目标 `.` → `./cmd/zonevaultd`,与实际布局一致(§3 要求当次
  修正与代码不一致的文档)。

由于测试与真实元数据库共用一个连接,隔离改为按表名前缀:每个测试用例独占
`zvtest_<pid>_<n>_` 前缀,记账表名注入为 `<前缀>schema_migrations`,迁移集由
`fstest.MapFS` 现造而非真实嵌入文件,用例前后各清理一次前缀下的所有表。真实的
`schema_migrations` 和任何 ZoneVault 业务表都不会被测试触碰。
