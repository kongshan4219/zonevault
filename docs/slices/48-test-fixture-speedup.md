# 切片 48：测试 fixture 提速

状态：验收通过，已合并 `main`（`2b3e612`）。
分支：`chore/test-fixture-speedup`（已删除；提交 `2a28eb2` 实现）

## 1. 可行性

**解决的问题。** 全量 `make test` 需要 40 分钟到 1 小时以上，`internal/httpapi` 单包约 30 分钟
（AGENTS.md §7）。每改一行 Go 代码都要付这个代价，门禁实际上变成了"跑不完就跳过"——切片 44、
45、47 的验收记录里都出现过全量门禁被跳过或中断的情况。

**用户决策（2026-09-16）：** 用户要求优化测试耗时。这条要求推翻 AGENTS.md §7 里
"用户已拒绝为缩短耗时重构测试 fixture" 的结论，本切片验收时同步改写那两行。

### 1.1 耗时到底花在哪（2026-09-16 实测）

先测单包：`go test -count=1 -v ./internal/auth/` = **279.7s / 53 个测试**，每个测试 4.5–6.5s，
分布非常平，没有个别慢用例。`internal/auth` 的 fixture 只建 users + sessions 两张表，是全仓库
最轻的 fixture 之一。

再用一次性探针测单条语句对 `config.json` 配置的 MySQL（`192.168.254.254:32351`，同一局域网，
`tls=preferred`）的真实耗时：

| 语句 | 耗时 |
| :--- | ---: |
| `SELECT 1`（往返延迟） | < 1ms |
| `SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()` | 2ms |
| `SELECT COUNT(*) FROM <表>` | 1ms |
| `INSERT` 一行 | 40ms |
| **`DELETE FROM <表>`** | **1ms** |
| `CREATE TABLE`（0001 users / 0003 sessions / 空表） | 234–457ms |
| `ALTER TABLE`（0004 / 0022 / 0023 / DROP COLUMN） | 534ms–1.235s |
| `DROP TABLE` | 150–275ms |
| `TRUNCATE TABLE` | 382ms |

`internal/auth` 的 fixture 每个测试执行 6 条 DDL（0001、0004、0022、0003、0023，外加手写的
`DROP COLUMN id_old`），实测合计 **4.257s**，再加清理时两条 `DROP TABLE`（0.425s）≈ 4.7s，
正好解释观测到的 5.3s/测试。

**结论：耗时的 ~90% 是 MySQL 的 DDL（CREATE / ALTER / DROP TABLE），不是网络往返、不是查询、
不是测试逻辑本身。** 局域网延迟低于 1ms；慢的是 MySQL 8.4 每条 DDL 的数据字典事务 + 落盘。
同一个探针里 `DELETE FROM` 只要 1ms——比一条 `CREATE TABLE` 快两个数量级。

### 1.2 规模

全仓库一共 **529 次 fixture 分配**（= 529 次"建一整套表再删掉"）：

| 包 | fixture 分配次数 | 每次 fixture 的建表 DDL 条数 |
| :--- | ---: | ---: |
| `internal/httpapi` | 161 | 6（users/sessions）＋按用例追加 3–24 |
| `internal/files` | 117 | ~10 |
| `internal/zonewrite` | 54 | 26 |
| `internal/auth` | 52 | 6 |
| `internal/s3` | 45 | ~12 |
| `internal/s3api` | 35 | ~25 |
| `internal/s3sync` | 25 | ~15 |
| `internal/devices` | 19 | 3 |
| `internal/uploadcache` | 14 | ~5 |
| `internal/messages` | 4 | 3 |
| `cmd/zonevaultd` | 3 | 6 |

`internal/migrate` 不在表内：它的测试用 `fstest.MapFS` 合成的小迁移集，不重放真实的 42 条
迁移，本来就快，本切片不动它。

### 1.3 已核对的前提

推荐方案（下面的 A）要求"包内共用一套表、测试之间只清行"，以下前提逐条核对过：

1. 全仓库没有任何 `t.Parallel()`——包内测试严格串行，共用一套表不会互相踩。
2. `internal/migrate/sql/` 里没有任何 `FOREIGN KEY`——`DELETE` 不需要考虑表间顺序，也没有级联。
3. 没有任何测试读 `information_schema` 或 `SHOW CREATE TABLE` 来断言表结构（`dropPrefixed`
   自己那条查询除外）。
4. **没有任何一个测试分配两套前缀**：529 次分配分布在 529 个测试里，最多 1 次/测试。所以
   "一个测试 = 一套表"可以直接换成"一个包 = 一套表"，调用点一个都不用改。
5. 测试里 5 处 `go func` 都在测试返回前 join（`t.Cleanup` 里等 `finished`，或 `wg.Wait()`），
   不会有后台 goroutine 在下一个测试开始后还在写表。
6. UUID 化（0022–0033）之后主键不再自增，`id_old` 在 fixture 里被删掉；`DELETE` 不重置
   AUTO_INCREMENT 计数器，但已经没有任何测试或代码读它。
7. 唯一一个会改 fixture 表结构的测试是 `internal/s3` 的
   `TestPublicReadMigrationDefaultsExistingBuckets`（`ALTER ... DROP COLUMN public_read` 再重放
   0034）。它必须保留"独占一套表"的老路径。

### 1.4 方案对比

| # | 方案 | 预计全量耗时 | 取舍 |
| :-- | :--- | ---: | :--- |
| **A（推荐）** | 每个测试包**建一次**表（照旧按前缀重放真实迁移），测试之间用 `DELETE FROM` 清行代替建表/删表 | **约 3–6 分钟** | 直接打掉 ~90% 的成本；保留"fixture 表由真实迁移推导"这条性质；不新增依赖、不碰生产代码；调用点不用改（前提 4）。代价：包内测试共用表，需要保证清行覆盖全部表 |
| B | 折叠迁移重放，每张表只建最终形状（跳过历史 ALTER 链） | 约 15–25 分钟 | 只砍掉 ALTER，CREATE/DROP 还在，529 次仍要各建各删；而且丢掉"fixture 表经历和正式表完全一样的 DDL 序列"这条被多份 fixture 注释明确写下来的性质（`files_test.go`、`zonewrite_test.go`）。收益最小、损失最大 |
| C | 建一套模板表，之后 `CREATE TABLE ... LIKE` | 约 20 分钟 | `CREATE TABLE LIKE` 仍是 DDL（实测同量级，~234ms），529 × 9 张表就是 20 分钟起 |
| D | 放开 `make test` 的 `-p 1`，多包并发 | 约 15–30 分钟 | 瓶颈是 MySQL 的 DDL 串行度，并发只会加剧争用——`-p 1` 本来就是为了躲这个坑才加的（Makefile 注释）。不解决根因 |
| E | 测试改用本地一次性 MySQL（放松 `innodb_flush_log_at_trx_commit`） | 约 5–10 分钟 | DDL 变快但仍是 DDL；且要新增 Docker 运行时依赖，和 AGENTS.md §6"不再另起临时 Docker MySQL"冲突，须用户批准技术栈变更 |

A 和 B/C/E 不是互斥的，但 A 之后其余方案的边际收益都低于它们各自的代价，本切片只做 A。

### 1.5 推荐方案 A 的具体做法

每个连库的测试包内部（各包自己改，不抽公共包，理由见"被否方案"）：

1. 前缀从 `zvtest_<pid>_<n>_` 改成 `zvtest_<pid>_`，包级常量，一个包一套。
2. 第一次 fixture 调用时建表：把该包**所有** fixture 需要的表取并集，按现在的顺序原样重放
   同样的迁移。建表成功后置 `tablesReady = true`；失败则不置位，下一个测试重试（包内串行，
   不需要锁）。
3. 之后每次 fixture 调用只做 `DELETE FROM` 全部表（9 张表 ≈ 9ms），**在 setup 阶段清，不在
   teardown 清**——这样无论上一个测试怎么崩，下一个测试拿到的都是干净的表，`-shuffle` 也安全。
4. 每个包加一个 `TestMain`，`m.Run()` 之后 best-effort 删掉本 pid 的全部 `zvtest_<pid>_` 表。
5. `internal/s3` 保留一个 `newIsolatedTestService(t)`（就是现在的逐测试前缀路径），只给
   `TestPublicReadMigrationDefaultsExistingBuckets` 用。
6. `internal/migrate` 完全不动。

**被否的做法：抽一个 `internal/dbtest` 公共包，统一 11 个包重复的 fixture 样板。** 长期更干净
（能删掉 1500 行左右的重复代码），但要在同一个改动里重写全部包的 fixture，diff 巨大、回归面广，
违反 AGENTS.md §5"最小内聚变更"。本切片只改"建表发生几次"，不改建表内容；去重留作后续切片，
由用户决定做不做。

**顺带不做的两项**（收益小、要碰生产代码或已知风险，等 A 落地后按实测占比再议）：

- `auth.CreateUser` / `ResetUserPassword` / `ChangePassword` 走 `bcrypt.DefaultCost`（每次
  60–80ms），测试里被调用上百次。要提速得给 `auth.Service` 加一个可注入的 cost 字段——碰生产代码。
- 放开 `-p 1`：A 落地后 DDL 不再是瓶颈，并发收益有限，而争用风险是 Makefile 注释里记过的实伤。

### 1.6 项目边界

符合 AGENTS.md §1：只动 `*_test.go`、`Makefile` 和文档，不新增依赖、不改生产代码、不改表结构、
不改接口。符合 §6：仍然只操作 `zvtest_` 前缀表，正式业务表一行不碰。

**跳过的步骤：** 原型、字段与状态、接口、数据。没有任何用户可见行为、交互或视觉变化，也没有
新接口、新表、新配置项（AGENTS.md §4）。可行性和验收不跳过。

**用户决策（2026-09-16）：** 只做方案 A，不在本切片里抽 `internal/dbtest` 公共包，也不动
`bcrypt` 的 cost。另外加一个 `make test-clean` 目标清理库里的历史残留表。

**结论：做方案 A。**

## 2. 实现

### 2.1 每个包的统一改法

每个连库的测试包内部加同一组 helper（各包自己一份，不抽公共包）：

```go
var (
    sharedPrefix = fmt.Sprintf("zvtest_%d_", os.Getpid())
    sharedTables []string // 建表后从 information_schema 回读
    sharedReady  bool
)

func TestMain(m *testing.M)                         // 整包跑完统一删表
func dropSharedTables(db *sql.DB)                   // 不接 *testing.T，尽力而为
func ensureSharedTables(t *testing.T, db *sql.DB)   // 第一次建表，之后只清行
func truncateSharedTables(t *testing.T, db *sql.DB) // DELETE FROM 每张表
func listPrefixed(t *testing.T, db *sql.DB, prefix string) []string
func dropPrefixed(t *testing.T, db *sql.DB, prefix string)
```

各 `newXxxFixture` / `newXxxTestServer` 退化成纯接线：调一次 `ensureSharedTables`，然后用
`sharedPrefix` 组装服务。529 个调用点一个都没改。

三个刻意的设计决定：

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 清行时机 | 在 fixture 的 **setup** 阶段清 | 放在 teardown：上一个测试 panic 或被信号打断时清理不会执行，下一个测试拿到脏表；放 setup 则无论上一个测试怎么死，下一个都是干净的，`-shuffle` 也安全 |
| 2 | 表名清单来源 | 建表后从 `information_schema` **回读** | 手写 `[]string{...}` 清单：将来某个切片给 fixture 加一张表却忘了登记，那张表的行就不会被清，会悄悄漏进下一个测试——这种污染极难排查。回读让 drift 不可能发生，代价只是每包一次 2ms 的查询 |
| 3 | 建表失败的处理 | `sharedReady` 保持 `false`，下一个测试重试 | 用 `sync.Once`：第一个测试建表失败之后 Once 已经"完成"，后面每个测试都会拿到一套根本不存在的表，报一堆无关的错。包内串行，普通 `bool` 就够，不需要锁 |

### 2.2 两处不走共用表

- **`internal/s3sync`**：一个测试要同时起 local 和 remote 两套完整技术栈（`newStack` 一个测试
  调两次），所以共用表按**两个槽位**准备，`newStack` 每次领一个当前测试还没占用的槽位，
  `t.Cleanup` 归还。槽位前缀 `zvtest_<pid>_a_` / `zvtest_<pid>_b_` 互相都不是对方的前缀。
- **`internal/s3` 的 `TestPublicReadMigrationDefaultsExistingBuckets`**：它会 `DROP COLUMN
  public_read` 再重放 0034，改的是表结构。共用表被它改坏（比如中途失败）会连累整包，所以给它
  留了 `newIsolatedTestService`——就是原来的逐测试前缀路径，前缀 `zvtest_iso<pid>_<n>_` 刻意不
  落在 `sharedPrefix` 之下，免得被回读逻辑算进共用表。
- **`internal/migrate` 完全没动**：它的测试用 `fstest.MapFS` 合成的小迁移集，本来就快，而且
  它测的就是迁移本身，必须独占表。

### 2.3 其它改动

- `Makefile`：新增 `test-clean` 目标（`go run scripts/zvtestclean.go`），删掉库里所有 `zvtest_`
  前缀的残留表——测试被 Ctrl-C 打断时建好的表来不及走 `TestMain` 的收尾清理。只删 `zvtest_`
  前缀表，正式业务表一行不碰（AGENTS.md §6）。`test` 目标注释里"httpapi 实测 30 分钟"一句
  同步改掉。
- `scripts/zvtestclean.go`：带 `//go:build ignore`，不进 `go build ./...` / `go vet ./...` 的
  包列表，只由 `go run` 直接执行。
- 各包 fixture 文件头和 helper 注释里"每个 fixture 用自己专属的 `zvtest_<pid>_<n>_` 表名前缀
  隔离，用前用后都删掉"这类说法全部改写成实际做法。
- `internal/httpapi/message_handlers_test.go` 顶部"每个 fixture 建表 + 登录要 8~9 秒，所以四个
  用例挤在一个 fixture 里"的理由已经不成立，注释同步改写（测试写法本身没动）。
- `AGENTS.md` §7 里"用户已拒绝为缩短耗时重构测试 fixture，不得擅自进行此类重构"两行改写成
  本切片的结论。

## 3. 验收标准

1. `make test` 全量通过，且耗时从基线（本次实测，见 §4）降到 10 分钟以内。
2. 测试集合、断言、用例数量不变：本切片只改 fixture 的建表时机，不删测试、不放宽断言。
3. 每个包单独跑、乱序跑（`-shuffle=on`）、连跑两遍（`-count=2`）都通过——证明测试之间没有
   通过共用表互相污染。
4. 变更测试：故意去掉某张表的清行语句，对应的测试必须失败（证明清行确实是隔离手段，而不是
   碰巧没人依赖）。
5. 跑完之后库里不残留 `zvtest_` 前缀表。
6. 正式业务表（`users`、`sessions`、`schema_migrations` 等）未被读写。

## 4. 验证记录

全部在 `chore/test-fixture-speedup` 分支的独立 git worktree 里执行，连的是仓库根目录
`config.json` 配置的 MySQL（`192.168.254.254:32351/zonevault`），只操作 `zvtest_` 前缀表。

### 4.1 全量耗时（验收标准 1）

两次都是 `go test -count=1 -p 1 ./... -timeout 3600s`，同一台机器、同一个库、同一天：

| 包 | 基线（`main`） | 切片 48 之后 | 倍数 |
| :--- | ---: | ---: | ---: |
| `internal/httpapi` | 2529.6s | 114.9s | 22.0× |
| `internal/zonewrite` | 1121.7s | 53.6s | 20.9× |
| `internal/s3sync` | 1098.1s | 104.2s | 10.5× |
| `internal/files` | 1031.2s | 32.7s | 31.5× |
| `internal/s3api` | 756.9s | 50.8s | 14.9× |
| `internal/s3` | 567.0s | 33.7s | 16.8× |
| `internal/auth` | 281.3s | 13.6s | 20.6× |
| `internal/uploadcache` | 52.4s | 4.0s | 13.1× |
| `internal/devices` | 52.1s | 3.6s | 14.7× |
| `internal/migrate` | 16.6s | 16.7s | 1.0×（本切片没动它） |
| `internal/messages` | 11.3s | 3.2s | 3.5× |
| `cmd/zonevaultd` | 7.4s | 2.4s | 3.0× |
| **合计** | **7525.7s（125 分钟）** | **433.5s（7.2 分钟）** | **17.4×** |

基线 2026-09-16 11:33–13:38 跑完，全部通过；改后 13:47–13:55 跑完，全部通过（wall 435s）。
验收标准 1 的"10 分钟以内"达成。

### 4.2 隔离验证（验收标准 3）

`go test -count=2 -shuffle=on -p 1 ./... -timeout 3600s`：**全部通过**，rc=0，688s。乱序连跑两遍
都绿，说明测试之间没有通过共用表互相污染。

### 4.3 变更测试（验收标准 4）

把 `internal/auth` 的 `truncateSharedTables` 改成跳过 `users` 表（其它表照清），单跑
`internal/auth`：立刻大面积失败，且失败形态正是"上一个测试的行留下来了"——

- `insert user admin: Error 1062 Duplicate entry 'admin' for key 'zvtest_..._users.uq_users_username'`（12 处）
- `TestListUsersFiltersByStatus`：`Items` 里混进了前面测试建的 `admin`/`ops` 两个用户
- `TestListUsersPagination`：`Total=11`，期望 5
- `TestListUsersLockedIsDerivedFromNow`：锁状态是前一个测试残留的

改动已还原，`git diff` 为空。清行确实是隔离手段，不是碰巧没人依赖。

### 4.4 实现期间发现并修掉的问题

`internal/httpapi` 的 `TestFileRoutesAreRegisteredOnTheRealMux` 不走 `newFileTestServer`（它要
的是真实的 `NewMux`），在测试体里自己又调了一遍五个 `setup*Table`。改成共用表之后这批表已经
存在，报 `Error 1050 Table 'zvtest_..._upload_tasks' already exists`。去掉这五行即可，接线部分
不变。这正是 §2.1 决策 2 想防住的那类问题的另一面——已在 `AGENTS.md` §7 写明"新表必须由该包
那一个建表函数建出来"。

### 4.5 其它门禁（验收标准 2、5、6）

- `go vet ./...`：通过。
- `gofmt -l`：只报 `internal/files/files_test.go` 和 `internal/s3sync/run.go`，这两个在 `main`
  上就已经不合规（与本切片无关，未改动）。本切片新增/修改的代码没有新增 gofmt 问题。
- `make build`：通过。前端产物 `internal/webui/dist` 重新构建后内容一致，git 无变化。
- `make test-clean`：全量跑完之后执行，输出"没有 `zvtest_` 前缀的残留表"。
- 测试集合没有变化：没有删测试、没有放宽断言，529 个 fixture 调用点一个都没改（只删掉了
  §4.4 那五行重复建表）。
- 正式业务表未被读写。顺带观察：本次验证期间 `zonevault` 库里**只有测试表，没有任何正式业务
  表**——切片 47 记录的 87 张历史残留 `zvtest_` 表也已经不在了。

### 4.6 未做的事

- 没有操作真实 HM-SMR/ZBD 设备、`zonefs` 挂载点、生产配置或活动服务；没有启动 `zonevaultd`。
- 没有抽 `internal/dbtest` 公共包，没有改 `bcrypt` cost，没有放开 `-p 1`（§1.5 被否/暂缓项）。

## 5. 修复记录

### 2026-09-16：`AGENTS.md` §6 的 `zvtest_` 前缀描述回写为实际做法

**原因。** 本切片改了测试表的组织方式，但当时只同步了 `AGENTS.md` §7，漏掉了 §6。§6 那条
"只准操作 `zvtest_<pid>_<序号>_` 前缀的表：每个测试 fixture 用完即删"在切片 48 之后前缀格式和
生命周期都不成立了——按 AGENTS.md §3，与代码不一致的文档是错误上下文。

**改动。** §6 的约束改成"只准操作 `zvtest_` 前缀的表"，前缀的具体形状交给各包自定并列出当前四
种形状（`zvtest_<pid>_` / `zvtest_<pid>_a_`、`_b_` / `zvtest_iso<pid>_<n>_` /
`zvtest_<pid>_<序号>_`），同时写明表由测试自己删、被中断的残表用 `make test-clean` 清。约束本身
没有放宽：不带 `zvtest_` 前缀的真实业务表依然一行不碰。

**对应提交。** `68d1c0a`，已合并 `main`（`f02d749`）；分支 `docs/agents-section6-test-table-prefix` 已删除。
