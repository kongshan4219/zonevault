# 2. 文件管理:目录树落库,上传异步写进真实 zone

「我的文件」页面(`/api/v1/files/*`)从切片 [10-zone-write](../slices/10-zone-write.md) 起是
完整的持久状态,运维不用再区分"浏览树"和"真实字节"两半;切片
[16-defer-file-commit](../slices/16-defer-file-commit.md) 起进一步简化:文件节点不再有
"写入中"的中间态。

- **目录树(文件夹结构、名称)** 落在 SQLite `files` 表([SCHEMA.md §3.6](../SCHEMA.md)),
  `zonevaultd` 启动时整表读进内存,此后同步写穿透。重启或升级不再清空用户看到的
  文件/文件夹列表。
- **上传收到的字节** 先流式落进 `upload_cache.dir`(2.1 节),这一刻只在 `upload_tasks`
  队列里排队,用户"我的文件"列表里还看不到这个文件;后台有一个独立 goroutine 持续消费
  这个队列,按 `sha256`+`size_bytes` 跨用户去重,未命中才真的把字节写进真实 zone(用
  1.3.1 节的 `O_DIRECT`),写完(或命中去重)才第一次创建 `files` 节点——创建时内容
  已经确定,用户能看到的文件必然可以下载,没有"内容还在写入存储中"这种下载失败态。

### 2.0 已知的运维特征:写入/落地失败静默丢弃,不重试

真实设备写入失败(例如 1.3.1 节那类环境问题、磁盘写满、设备被拔出),或者内容写完但
落地时才发现目标目录已被删除/同名节点冲突(排队期间的竞态),都按既定决策**静默丢弃、
不重试**([10-zone-write.md §1](../slices/10-zone-write.md)、
[16-defer-file-commit.md §3.3](../slices/16-defer-file-commit.md)):对应的
`upload_tasks` 行在缓存清理成功后删除（清理失败保留并重试），不会创建任何 `files` 节点,用户刷新"我的文件"页面会发现
这次上传"没有出现"。切片 [24-write-failure-notifications](../slices/24-write-failure-notifications.md)
之后,这两处丢弃点各会给任务所有者写一条站内失败消息("文件 `<路径>` 上传失败,请重新
上传"),用户在侧栏铃铛的消息面板里能看到并自己重传;消息只在页面挂载时拉取一次(不轮询),
服务端也不自动过期,由用户自己"清空"。但插入消息本身失败时只记日志、不影响丢弃流程
(该切片 §1 已确认的决策),所以消息面板是给用户的可见性补充,不是可靠投递通道——运维
仍然应该关注 `zonevaultd` 日志里的
`zonewrite: 任务 N 写入失败,静默丢弃: ...`/`zonewrite: 任务 N 无法按路径 ... 落地为
可见文件,静默丢弃: ...` 这类行——偶发一两条通常是瞬时问题(用户可以重新上传),持续
出现真实写入失败则说明目标设备本身有问题,需要按 1.3.1 节的思路排查,不是等用户反馈
"文件传上去又不见了"才知道。

### 2.1 `upload_cache` 配置

`config.json` 新增一段,`max_bytes` 可以写纯字节数,也可以写带单位后缀的字符串:

```json
"upload_cache": { "dir": "/var/lib/zonevault/cache", "max_bytes": "10G" }
```

- `dir`:缓存目录路径,不存在时 `zonevaultd` 启动时会自动创建(`0750`)。这是应用自己
  管理的本地工作目录,不是真实 HM-SMR/ZBD 设备,不受第 1 节的设备安全边界约束。
- `max_bytes`:**纯逻辑记账上限**,`zonevaultd` 不会去查询 `dir` 所在文件系统的真实
  剩余空间——运维要自己保证这个数字不超过实际可用磁盘容量,否则磁盘写满和"逻辑上还有
  配额"会互相矛盾。支持两种写法:JSON 数字(纯字节数,如 `10737418240`)或带单位后缀的
  字符串,后缀 `K`/`M`/`G`/`T` 不区分大小写、按 1024 进制换算(如 `"10G"` 等于
  `10737418240`),不带后缀的字符串按纯字节数解析(如 `"10737418240"`)。

### 2.2 已知的运维特征:缓存是暂存,不是持久层

从切片 [10-zone-write](../slices/10-zone-write.md) 起,`upload_cache.dir` 里的文件是
"等待被写进真实 zone"的暂存态,不再无限堆积:

- worker 处理完一行 `upload_tasks`(不管是真的写了 zone,还是命中去重跳过写入,还是
  写入失败静默丢弃)都会删除对应的物理缓存文件并核销配额(同一份缓存文件被多行任务
  共享时,只在真正删除物理文件那次核销,见 [SCHEMA.md §3.5](../SCHEMA.md))。正常情况下
  `dir` 的占用只反映"当前还没处理完的上传",不会随时间单调增长。
- 仍然要给 `max_bytes` 留够余量:上传峰值超过 worker 消费速度(全局只有一把写入锁,
  同一时刻最多一次真实 zone 写入,见 [10-zone-write.md §1 决策 7](../slices/10-zone-write.md))
  时,`dir` 占用会短暂堆积,用满仍会返回"系统繁忙,请稍后重试"(`CACHE_BUSY`),这是
  预期的背压,不是故障。
- `zonevaultd` 启动时的对账顺序是:先 `upload_tasks`/缓存目录互相核对清理孤儿(切片
  09 起的既有逻辑),再回滚残留的 `pending` zone_contents 行(切片 16 起,`upload_tasks`
  本身不再需要额外清理孤儿行——它不依赖 `files` 表是否存在对应节点),再重建 `files`
  内存树(见 [SCHEMA.md §3.5–3.7](../SCHEMA.md))。
- 写入/落地失败的静默丢弃行为见 2.0 节。请求回滚或 worker 清理遇到目录/数据库故障时，
  残留仍计入配额并按 worker 节奏重试；恢复规则见[缓存所有权](../engineering/upload-cache-ownership.md)。

运维在做重启、升级或回滚操作前,如果 `upload_tasks` 队列里还有大量积压任务,建议等
worker 消费完(观察 `upload_tasks` 行数或 `dir` 占用趋于稳定)再操作,避免把还没来得及
真正写进 zone 的内容留在"重启后靠 Reconcile 回滚"的路径上。

### 2.3 从切片 10 升级到切片 16:先确认没有残留的 `pending` 文件行

切片 [16-defer-file-commit](../slices/16-defer-file-commit.md) 的 `0011_files_drop_status.up.sql`
删除 `files.status` 列。如果这台 `zonevaultd` 之前已经运行过切片 10 的代码(正式库,不是
`zvtest_` 测试库),升级前**必须**先确认正式库里没有 `status='pending'` 的历史行——
这类行的 `content_id` 是 `NULL`(还没真正写完 zone),删除 `status` 列之后代码无法再区分
"这是一个正常文件"还是"这是一个从未写完的半成品",会把它当成正常文件列出来,点击下载会
命中 §3(现在只有内部错误分支,没有专门的用户可见提示)。

正常运行的系统里这种行只会短暂存在(worker 很快会把它处理掉),但如果升级前
`zonevaultd` 已经停机一段时间、或者上一次关闭时机不巧卡在处理中途,建议按顺序操作:

1. 用旧代码(0011/0012 迁移执行前)启动一次 `zonevaultd`,等 `upload_tasks` 队列清空
   (2.2 节)、确认正式库 `SELECT COUNT(*) FROM files WHERE status='pending'` 为 `0`。
2. 确认后再升级代码、执行 0011/0012 迁移。

这是一次性的升级注意事项,迁移执行完之后不再适用。

### 2.4 单实例锁:同一个缓存目录同时只能跑一个 `zonevaultd`

对应切片 [47-single-instance-lock](../slices/47-single-instance-lock.md)。`zonevaultd` 启动时在连数据库
之前,先对 `<upload_cache.dir>/zonevaultd.lock` 加 `flock` 独占锁,一直持有到进程退出:

- 同一份配置(同一个 `upload_cache.dir`)再启动第二个实例,会立即退出并报
  `another zonevaultd instance is running: <路径> is held by pid N`,不连数据库,也不跑迁移和启动
  对账。原因:多个实例共用同一个库、缓存目录和设备,后启动的实例在监听端口之前就会清空全部分段
  上传、截断所有 `pending` 内容所在的 zone,端口冲突拦不住。
- 锁由内核在进程退出时释放(包括 `kill -9`、崩溃),重启前不需要清理任何文件。
- **不要删除锁文件**:进程运行期间删掉它,下一个实例会在新文件上加锁成功,互斥随之失效。文件里的
  pid 只用于报错提示。
- `zonevaultd -check` 和 `zonevaultd set-admin-password` 不加锁,服务运行时照常可用。
- 边界:只能拦住共用同一个缓存目录的实例。另写一份配置、缓存目录不同但连同一个库的实例拦不住,
  不要这样部署。

[返回部署目录](../DEPLOYMENT.md)
