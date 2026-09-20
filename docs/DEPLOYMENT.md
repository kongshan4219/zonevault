# ZoneVault 部署与运维

本文件记录**当前事实**:已验收切片实际要求运维完成的部署动作。随切片增长逐步补充,不预先
写全安装、TLS、升级/回滚等尚未涉及的主题——这些等真正有切片需要它们时再补。

## 1. Host-Managed SMR/ZBD 设备准备

切片 [06-device-discovery](slices/06-device-discovery.md)/[07-device-format](slices/07-device-format.md)。
ZoneVault **发现、登记设备,并能在唯一超级管理员操作下对已登记的空白设备执行格式化
(1.2 节路径一)**,但不执行挂载或卸载——这些始终是运维在操作系统层面的职责
([06-device-discovery.md §1 决策 1/2](slices/06-device-discovery.md)、
[07-device-format.md §1 决策 6](slices/07-device-format.md))。已经有数据/已格式化过
的设备,运维仍需按 1.2 节路径二手动处理。

### 1.1 运行身份

`zonevaultd` 用运行它的系统账号读写已挂载的 zonefs 目录,不需要 root、不需要 sudo、不需要
任何额外的 capability——它能不能读写完全取决于这个账号是否在设备文件的属组里。

- 选定一个运行 `zonevaultd` 的系统账号(下称"服务账号"),把它加入设备所在的组(下文 1.2
  节的 `<group>`)。
- **不要把服务账号加入更宽泛的组**(例如很多发行版默认存在的 `disk` 组)——`disk` 组对
  *所有* 块设备可读写,包括系统盘,权限范围远超这块 HM-SMR 盘本身需要的部分。

### 1.2 格式化:`mkzonefs`

**两条路径并存,按场景选择:**

**路径一:Web UI 格式化**(切片 [07-device-format](slices/07-device-format.md),推荐用于
"这台盘只给 `zonevaultd` 自己用"的场景)。设备先登记(1.4 节),在详情页对处于
`unmounted` 状态的设备点击"格式化",由唯一超级管理员(`admin`)执行。`uid`/`gid` 由
`zonevaultd` 自己的运行身份固定给出(`GET .../devices/{id}` 响应的 `serviceUid`/
`serviceGid` 字段,和格式化弹窗里的命令预览是同一个真实值,可以放心整行复制到终端
核对或重放),`perm` 固定 `640`,不传 `-f`——**只能格式化一块从未有过文件系统的空白
设备**,检测到设备上已有文件系统(包括之前格式化过的 zonefs)会直接拒绝,需要先用路径
二的 `wipefs -a` 或手动 `mkzonefs -f` 清空。

**路径二:运维手动执行**(覆盖已有文件系统,或服务账号不是 `zonevaultd` 自身运行身份
时的唯一选择):

```sh
mkzonefs -L <卷标> -o uid=<服务账号 UID>,gid=<服务账号所在组 GID>,perm=660 /dev/<设备名>
```

`uid`/`gid`/`perm` 决定格式化出的每个 zone 文件的属主和权限,必须和 1.1 节选定的服务账号
匹配,否则 `zonevaultd` 探测到的设备会停在"布局正常但不可写"(`not-writable` 状态,见
[06-device-discovery.md §3.3](slices/06-device-discovery.md))。**不要把从别处(例如
Web UI 命令预览)看到的数字直接抄到别的设备上**——真实 `uid`/`gid` 必须是当前实际运行
`zonevaultd` 的那个系统账号的值,和显示这个数字的具体设备无关。

**`mkzonefs` 会清空设备上原有的一切,且已挂载的设备会因为 `O_EXCL` 打开失败而拒绝格式化**
——执行前确认这块盘上没有需要保留的数据,且当前处于未挂载状态。已有文件系统(包括
zonefs)会被 `mkzonefs` 自身拒绝覆盖,需要显式加 `-f` 才会强制格式化。

### 1.3 挂载:`/etc/fstab`

用稳定设备标识,不要用 `/dev/sdX` 这种会因插拔顺序变化的路径:

```
/dev/disk/by-id/wwn-0x<设备 WWN> /mnt/<挂载点名> zonefs defaults,noatime 0 0
```

挂载后确认服务账号真的能写:

```sh
sudo -u <服务账号> test -w /mnt/<挂载点名>/seq/0 && echo 可写 || echo 不可写
```

`test -w` 只查权限位,不代表真的能写成功——见 1.3.1。

#### 1.3.1 写入方式:`O_DIRECT`,不是缓冲写

`zonevaultd` 往 `seq/` 下顺序 zone 文件追加字节时用 `O_DIRECT`(切片
[10-zone-write](slices/10-zone-write.md)§6 真机验收现场排查确认)。这不是性能选型,是
**必须**:2026-08-30 真机验收在一块 HSH721414ALN6M0(4Kn HM-SMR)盘、`errors=remount-ro`
挂载的 zonefs 上发现,不带 `O_DIRECT` 的普通缓冲写会在文件系统层被直接拒绝,返回
`input/output error`,且**内核日志完全没有痕迹**(不是介质故障、不是权限、不是挂载
残留状态,`blkzone report`/`smartctl`/`journalctl` 全部显示设备和 zone 本身健康;换成
`O_DIRECT` 后写入正常)。运维不需要为此做任何额外配置——这是代码内部实现细节,列在这里
是为了:如果以后升级内核/换驱动/换盘型号后又出现写入返回 `input/output error` 且日志
一片空白的情况,第一时间知道去比对是不是同一类"这台内核+这块盘的组合下缓冲写不可用"的
环境问题,而不是当成新 bug 从头排查。

### 1.4 登记

用管理员账号登录 ZoneVault Web UI,进入"设备与 Zone",点击"扫描设备"找到这块盘并登记。
登记只要求设备本身是 Host-Managed(`queue/zoned = host-managed`)且能取到稳定身份
(`wwid`/序列号),**不要求设备已经挂载或已经格式化过**——登记只把设备身份信息写入数据库,
不做任何格式化或挂载动作,详见 [06-device-discovery.md](slices/06-device-discovery.md)。

两条格式化路径(1.2 节)因此有不同的先后顺序:

- **走 Web UI 格式化**:先登记(此时设备状态会显示 `unmounted`)→ 在详情页点击"格式化"
  → 格式化完成后按 1.3 节挂载 → 挂载后状态应变为 `ok`。
- **走运维手动格式化**:1.1 身份 → 1.2 路径二手动 `mkzonefs` → 1.3 挂载 → 挂载后再登记
  (此时设备状态直接就是 `ok`)。

## 2. 文件管理:目录树落库,上传异步写进真实 zone

「我的文件」页面(`/api/v1/files/*`)从切片 [10-zone-write](slices/10-zone-write.md) 起是
完整的持久状态,运维不用再区分"浏览树"和"真实字节"两半;切片
[16-defer-file-commit](slices/16-defer-file-commit.md) 起进一步简化:文件节点不再有
"写入中"的中间态。

- **目录树(文件夹结构、名称)** 落在 MySQL `files` 表([SCHEMA.md §3.6](SCHEMA.md)),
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
不重试**([10-zone-write.md §1](slices/10-zone-write.md)、
[16-defer-file-commit.md §3.3](slices/16-defer-file-commit.md)):对应的
`upload_tasks` 行直接删除,不会创建任何 `files` 节点,用户刷新"我的文件"页面会发现
这次上传"没有出现"。切片 [24-write-failure-notifications](slices/24-write-failure-notifications.md)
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

从切片 [10-zone-write](slices/10-zone-write.md) 起,`upload_cache.dir` 里的文件是
"等待被写进真实 zone"的暂存态,不再无限堆积:

- worker 处理完一行 `upload_tasks`(不管是真的写了 zone,还是命中去重跳过写入,还是
  写入失败静默丢弃)都会删除对应的物理缓存文件并核销配额(同一份缓存文件被多行任务
  共享时,只在真正删除物理文件那次核销,见 [SCHEMA.md §3.5](SCHEMA.md))。正常情况下
  `dir` 的占用只反映"当前还没处理完的上传",不会随时间单调增长。
- 仍然要给 `max_bytes` 留够余量:上传峰值超过 worker 消费速度(全局只有一把写入锁,
  同一时刻最多一次真实 zone 写入,见 [10-zone-write.md §1 决策 7](slices/10-zone-write.md))
  时,`dir` 占用会短暂堆积,用满仍会返回"系统繁忙,请稍后重试"(`CACHE_BUSY`),这是
  预期的背压,不是故障。
- `zonevaultd` 启动时的对账顺序是:先 `upload_tasks`/缓存目录互相核对清理孤儿(切片
  09 起的既有逻辑),再回滚残留的 `pending` zone_contents 行(切片 16 起,`upload_tasks`
  本身不再需要额外清理孤儿行——它不依赖 `files` 表是否存在对应节点),再重建 `files`
  内存树(见 [SCHEMA.md §3.5–3.7](SCHEMA.md))。
- 写入/落地失败的静默丢弃行为见 2.0 节。

运维在做重启、升级或回滚操作前,如果 `upload_tasks` 队列里还有大量积压任务,建议等
worker 消费完(观察 `upload_tasks` 行数或 `dir` 占用趋于稳定)再操作,避免把还没来得及
真正写进 zone 的内容留在"重启后靠 Reconcile 回滚"的路径上。

### 2.3 从切片 10 升级到切片 16:先确认没有残留的 `pending` 文件行

切片 [16-defer-file-commit](slices/16-defer-file-commit.md) 的 `0011_files_drop_status.up.sql`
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

对应切片 [47-single-instance-lock](slices/47-single-instance-lock.md)。`zonevaultd` 启动时在连数据库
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

## 3. S3 协议端点(可选,默认不开启)

切片 [25-s3-endpoint-and-buckets](slices/25-s3-endpoint-and-buckets.md)。让
`aws-cli`/`rclone`/备份软件等标准 S3 客户端能直接读写 ZoneVault(接口契约见
[HTTP_API.md §14–§15](HTTP_API.md))。

```json
"s3": { "listen_addr": ":29000" }
```

- `config.json` 完全不写 `"s3"` 小节(或写了但 `listen_addr` 留空)时,这个协议层
  **完全不监听**,现有 `:28282` 的暴露面和行为不受任何影响——这是明确要求,不是默认值
  兜底。
- 配了之后,`zonevaultd` 会在这个独立端口上另起一个 `http.Server`,和 `listen_addr`
  (顶层,Web UI + `/api/v1/`)完全隔离,进程内共享同一个 `internal/files`/`internal/s3`
  服务实例和数据库连接池,不是独立进程。
- **这个端口是明文 HTTP,不做 TLS**:SigV4 保护的是身份和请求完整性(签名对不上直接
  `403`),不保护传输内容的机密性。TLS 已在切片 24 被确认为产品范围外的决策(不是本切片
  重新引入),部署在不受信任网络上时需要运维自己在前面加反向代理终结 TLS,或限制在受信
  网段内访问。
- 访问密钥(`s3_credentials` 表,见 SCHEMA.md §3.11)的 `secret_access_key` **明文存库**
  ——已确认的产品决策,不是待办的安全加固项。数据库本身的访问控制(谁能连上 MySQL)因此
  变得比其它切片更重要:能读这张表就等于拿到了对应用户名下所有桶的完整读写权限。
- 桶(`buckets` 表,见 SCHEMA.md §3.12)绑定的是**已存在**的目录,不是独立的对象存储——
  解绑一个桶不会删除目录或文件,S3 客户端和 Web UI 看到的是同一份数据,不需要额外的数据
  迁移或同步步骤。


### 分段上传的运维特征(切片 39)

对应 [切片 39](slices/39-s3-multipart-upload.md),让超过 `s3.max_object_bytes` 的大
文件也能通过 `aws-cli`/`rclone`/`restic` 等标准客户端的分段上传流程传成功(接口契约见
[HTTP_API.md §15"分段上传"小节](HTTP_API.md))。

- **配额要按 2 倍量级留余量**:`upload_cache.max_bytes`(2.1 节)是分段上传和普通
  `PutObject` 共用的同一个配额。`CompleteMultipartUpload` 完成拼接前,"已上传的全部
  分段"和"正在拼接的新文件"会短暂同时计入配额——这不是免拷贝挪用,是重新读一遍所有
  分段字节再落一份新文件。也就是说,要保证一个 N 字节的大对象能完成分段上传,
  `max_bytes` 需要留出明显超过 `2×N` 的余量,只按对象本身大小配置会在 `Complete`
  阶段撞上 `503 ServiceUnavailable`(`CACHE_BUSY`)。
- **大对象的 Complete 可能耗时到分钟级,客户端超时要相应调大**:拼接阶段要把全部分段
  重新读一遍、边读边算 sha256/md5 再落盘,几 GB 级别的对象可能耗时超过很多 S3 SDK
  (包括 `boto3`)默认的读超时(通常 60 秒)。客户端超时后如果对同一个 `uploadId`
  重试 `CompleteMultipartUpload`,可能在原请求还没处理完、分段配额还没释放时撞上
  配额上限,报出看似故障、实为客户端等待不够久的 `503 ServiceUnavailable`——现象上
  容易被误判成服务端配额不够,实际加大配额也无法根治,需要同时调大客户端读超时(如
  `boto3` 的 `Config(read_timeout=...)`)。
- **分段上传会话不跨重启存活**:重启后客户端对旧 `uploadId` 的操作会收到标准
  `404 NoSuchUpload`,标准客户端(`aws-cli`/`rclone`/`restic`)遇到这个错误的标准应对
  是重新发起一次 `InitiateMultipartUpload`,不需要运维介入清理。

### S3 图床公开读

对应 [切片 31](slices/31-s3-bucket-public-read.md)。
在 Web“存储桶”页面开启目标桶的“公开读”，上传仍使用 S3 访问密钥，图片地址为
`S3外部地址/桶名/key`，例如 `https://s3.example.com/images/2026/09/cat.jpg`。
这里使用 S3 监听器的外部地址，不是 Web 管理地址；HTTPS 由既有反向代理提供。
客户端自动追加桶名时，链接前缀只填写 S3 外部地址，避免重复桶名。

匿名访问只支持无查询参数的对象 GET/HEAD，上传、删除和列表仍需签名。key 的中文、空格、
`?`、`#` 等按路径段编码并保留分隔符 `/`。匿名响应要求缓存重新验证（`Cache-Control: no-cache`），
关闭公开读后新请求被拒绝；已下载或被不遵循该头的缓存保存的副本无法撤回。
原来的单文件分享链接独立有效。上传成功到后台提交之间仍有短暂不可见窗口。

升级新增迁移 `0034_buckets_add_public_read.up.sql`，已有桶默认关闭。旧二进制若不包含
0034 会因未知迁移版本拒绝启动，不能直接换回旧二进制；软件回退需保留该迁移的修复构建。
本次开发未执行正式库迁移、替换二进制或重启活动服务。

## 4. 桶同步:从外部桶拉取的大小边界

切片 [36-s3-bucket-sync](slices/36-s3-bucket-sync.md)/[37-s3-scheduled-sync](slices/37-s3-scheduled-sync.md)
的桶同步在 Web UI 里配置,不需要启用 3 节的 S3 协议监听器。推送方向(本地→外部)由 SDK
自动分段上传,没有大小上限;**拉取方向(外部→本地)有两道边界**,切片
[51-sync-large-object-pull](slices/51-sync-large-object-pull.md):

```json
"s3": { "listen_addr": "0.0.0.0:29000", "sync_max_object_bytes": "8G" }
```

- `sync_max_object_bytes`:**可选**的显式硬顶,写法同 2.1 节的 `max_bytes`(纯字节数或
  `"8G"` 这类带单位字符串)。**不写这个键就是不设独立上限**,这也是默认行为。它和同段的
  `listen_addr`、`max_object_bytes` 相互独立——不启用 S3 监听器时照样生效,也不跟着单次
  `PutObject` 的硬顶走。
- **上传缓存配额是绕不过去的那道边界**:拉取在下载之前,就要按这个对象的声明大小从
  `upload_cache.max_bytes`(2.1 节)里一次性预占同样多的配额,所以**要拉多大的对象,
  就得配多大的缓存**——配额比
  对象小的话,上限写多大都拉不动。预占期间这部分配额对普通上传不可用,拉一个很大的对象
  会让并发上传在这段时间里撞 `CACHE_BUSY`(2.2 节记的预期背压)。想约束单个对象最多吃掉
  多少缓存,就是 `sync_max_object_bytes` 这个旋钮的用处。

两种超限都不是故障:对象计入本次同步结果的失败列表,两侧内容都不动,下次同步重新尝试,
失败原因会直接写明是"超出配置的同步上限"还是"放不进上传缓存(剩余 X / 共 Y)"。

拉取没有断点续传:一次 `GetObject` 流式落盘(不进内存),中途断网整份作废,下次同步从头
再来。同步几十 GiB 级别的对象时这一点要有预期。

## 局域网 HTTP 开发与 HTTPS 代理部署

对应 [切片 30](slices/30-lan-http-support.md)，已验收通过。

- `cookie_secure` 是 JSON 布尔值，缺省为 `false`。个人开发阶段 HTTP 使用 `false`；
  密码、会话和上传内容明文传输，已由用户明确接受。
- 旧配置可能已经写有此前被忽略的 `"cookie_secure": true`，升级后会正式生效。
  继续 HTTP 开发时必须显式改为 `false`，否则仍不能保存登录状态。
- 以后由 Nginx 终结 HTTPS 时设为 `true`，浏览器只从受信任证书的 HTTPS 入口访问；
  Go 上游继续 HTTP。限制 Go 上游仅供代理访问。Cookie 策略不信任客户端转发头。
- 登录和退出共用同一策略，`HttpOnly`、`SameSite=Lax`、`Path=/`、12 小时有效期不变。
- `make dev` 仍构建内嵌前端并运行 Go，不增加代理或证书依赖。
- HTTP 上传使用分块 SHA-256 兼容实现，服务端仍独立复算；安全上下文的小文件使用
  原生 Web Crypto，大文件同样分块，以限制内存。分享链接和 S3 密钥复制支持 HTTP
  兼容路径，只有实际成功才显示“已复制”。

本次开发未修改真实配置或重启活动服务。部署时由用户调整配置并重新启动所使用的开发实例。
