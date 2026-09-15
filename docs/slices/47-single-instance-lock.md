# 切片 47：单实例锁

状态：实现完成，待用户验收。
分支：`feature/single-instance-lock`（基于 `docs/agents-contract-review-fixes`，需在其之后合并）

## 1. 可行性

**解决的问题。** 同一份配置启动两个 `zonevaultd`（例如用户的 `make dev` 和 AI 自验证实例，见
AGENTS.md §6“AI 自验证”）会共用同一个数据库、上传缓存目录和设备。`cmd/zonevaultd` 的启动流程
在监听端口之前就会：

- 删除全部分段上传会话行并清空 `<upload_cache.dir>/multipart`（[39-s3-multipart-upload.md](39-s3-multipart-upload.md) §3.3）；
- 截断所有 `pending` 内容行对应 zone 的已写段并删除这些行（[16-defer-file-commit.md](16-defer-file-commit.md) §3.4）；
- 启动 zone 写入 worker。

所以后启动的实例会破坏先启动实例进行中的分段上传和 zone 写入。端口冲突发生在这些步骤之后，
拦不住。

**用户决策（2026-09-16）：** 用锁文件限制同时只能有一个实例，锁文件位置按推荐放在
`upload_cache.dir` 下。

**项目边界。** 符合 AGENTS.md §1：只用 Go 标准库 `syscall.Flock`，不新增依赖、接口、表或配置项。

**决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 互斥机制 | `flock(2)` 独占、非阻塞锁。进程以任何方式退出（含 `kill -9`、崩溃）内核自动释放，没有陈旧锁 | PID 文件 + `O_EXCL`：进程崩溃后文件残留，要判断 pid 是否存活，有 pid 复用误判，还要人工清理 |
| 2 | 锁文件位置 | `<upload_cache.dir>/zonevaultd.lock`。`upload_cache.dir` 必填、由服务自动创建、服务账号可写，本身就是多实例争用的资源，同一份配置启动的实例必然抢同一把锁；不新增配置项 | 新增配置项 `lock_file`：更灵活，但多一项必须配对的配置；放在 `config.json` 旁边：生产部署的配置目录通常不可写 |
| 3 | 加锁时机 | 读完配置后、连数据库和迁移之前加锁，持有到进程退出；抢不到立即退出，报 `another zonevaultd instance is running: <路径> is held by pid N` | 连库后再加锁：第二个实例会先跑迁移，拿锁之前就已经动了共享状态 |
| 4 | 适用范围 | 只有启动服务的路径加锁；`-check`（只读校验 schema）和 `set-admin-password`（一次性改密码）不加锁 | 所有子命令都加锁：服务运行时就无法做只读检查和改密码 |
| 5 | 与启动对账配合 | `uploadcache.Reconcile` 清理孤儿缓存文件时跳过锁文件 | 不跳过：锁文件会被当孤儿删掉，下一个实例在新 inode 上加锁成功，互斥失效（见 §3 变更测试） |

**已知边界：** 只能拦住共用同一个缓存目录的实例。另写一份配置、缓存目录不同但连同一个库的
实例拦不住；MySQL 命名锁能覆盖这种情况，但连接断开锁就释放，且用户选定了锁文件。此边界写进
`docs/DEPLOYMENT.md` §2.4。

**跳过的步骤：** 原型、字段与状态、接口、数据。没有新交互或视觉变化，也没有新接口、新表、新
配置项（AGENTS.md §4）。可行性和方案随用户 2026-09-16 的确认一并确认。

**结论：做。**

## 2. 实现

- `internal/uploadcache/lock.go`：`AcquireInstanceLock(dir)`、`InstanceLock.Release()`、
  `LockFileName`、`ErrInstanceLocked`。锁文件里写持有者 pid，只用于报错提示；`Release` 不删锁
  文件（删掉会让之后的进程锁在新 inode 上）。
- `internal/uploadcache/uploadcache.go`：`Reconcile` 跳过 `LockFileName`。
- `cmd/zonevaultd/main.go`：`run()` 读完配置后，非 `-check` 时加锁并 `defer` 释放。
- 文档：`docs/DEPLOYMENT.md` §2.4；`AGENTS.md` §6“AI 自验证”改为引用本切片。

## 3. 验收标准与验证

验收标准：

1. 用同一份配置启动第二个实例：立即退出，报锁冲突并给出持锁 pid；不连数据库、不跑迁移、不执行
   任何启动对账。
2. 持锁进程退出（包括被 `kill -9`）后，新实例可以直接启动，不需要清理任何文件。
3. 实例运行时，`zonevaultd -check` 照常可用。
4. 启动对账不删除锁文件，真正的孤儿缓存文件照常清理。

自动化测试：

- `internal/uploadcache/lock_test.go`（不连数据库）：写入自身 pid；第二个持有者被拒且报错带
  pid；释放后可重新加锁且锁文件保留；自动创建缺失目录；子进程持锁被 `kill -9` 后可直接加锁。
- `internal/uploadcache/uploadcache_test.go` `TestReconcileKeepsInstanceLockFile`（`zvtest_` 前缀
  表）：对账后锁文件仍在、孤儿文件被清理、再次加锁仍被拒。变更测试：去掉 `Reconcile` 的跳过
  条件后该测试失败，报锁文件被删、第二次加锁成功。
- `cmd/zonevaultd/lock_test.go`（MySQL 指向必然连不上的 `127.0.0.1:1`）：锁被占时 `run()` 返回
  `ErrInstanceLocked` 而不是连接错误，证明加锁在连库之前；`-check` 不加锁。

门禁（2026-09-16）：

- `go vet`、`gofmt -l`：`internal/uploadcache`、`cmd/zonevaultd` 无问题。
- 相关包完整测试（`-count=1 -timeout 1800s`，`zvtest_` 前缀表）：`internal/uploadcache` 通过
  （55s），`cmd/zonevaultd` 通过（15s）。
- 全量 `make test`：**按用户要求本次跳过。** 被中途停止前已通过 `cmd/zonevaultd`，以及缓存命中的
  `internal/auth`、`internal/config`、`internal/devices`、`internal/files`；依赖 `uploadcache` 的
  `internal/httpapi`、`internal/zonewrite`、`internal/s3api`、`internal/s3sync` 本次没有重跑。停止
  时 `internal/httpapi` 正在运行，残留的 3 张 `zvtest_105288_90_` 表已删除；库里另有 87 张更早
  遗留的 `zvtest_` 表，与本次无关，未处理。
- `make build`：通过；前端未改动，`internal/webui/dist` 无变化。

二进制验证（临时配置，MySQL 指向 `127.0.0.1:1`，不连真实库）：用 util-linux `flock -n -o` 占住
锁文件时，`build` 出的二进制立即退出（exit 1）并报锁冲突；持锁进程被杀后，二进制越过锁、走到
连库这一步才失败。注意 `flock` 不加 `-o` 时会把锁描述符传给子命令，只杀 `flock` 进程不会释放
锁——这正是 `lock.go` 依赖 `O_CLOEXEC`、不让 `mkzonefs` 等子进程继承锁的原因。

真实环境自验证（AGENTS.md §6“AI 自验证”，仓库根目录 `config.json`，缓存目录
`/srv/cache/upload-cache`）：启动前确认没有其它实例、`-check` 显示 schema 已是 0041，启动不会
跑迁移。

1. 实例 A（pid 108434）正常启动，锁文件内容为 `108434`。
2. 同一配置启动实例 B：0.002s 退出（exit 1），输出只有
   `another zonevaultd instance is running: /srv/cache/upload-cache/zonevaultd.lock is held by pid 108434`，
   没有连库和迁移的输出。
3. A 运行期间 `-check` 正常：`schema check: up to date at version 0041 (42 applied)`。
4. `kill -INT` 停不掉 A：非交互 shell 里 `&` 启动的进程忽略 SIGINT（终端里 Ctrl-C 不受影响），
   A 最终随后台任务一起被强制终止。A 运行约 5 分钟，日志只有启动的三行，期间没有处理上传或写入。
5. A 被强制终止后锁文件仍留着 `108434`，但锁已释放：实例 C（pid 108723）直接启动成功，锁文件改写
   为 `108723`，启动对账后锁文件仍在；随后 `kill -TERM` 停止 C，确认没有 `zonevaultd` 进程残留。

验收标准 1–4 均已在真实环境复现。等待用户黑盒验收。
