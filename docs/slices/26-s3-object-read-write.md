# 切片 26：S3 对象读写

状态：设计中（可行性待确认）。

分支：`feature/slice-26-s3-object-read-write`。

## 0. 背景

延续 [25-s3-endpoint-and-buckets.md §0](25-s3-endpoint-and-buckets.md) 定下的三刀计划：
切片 25 做完了密钥、独立端点、SigV4 验签、桶绑定、只读的 `ListBuckets`/`ListObjectsV2`；
本切片是第二刀——`PutObject`/`GetObject`/`HeadObject`/`DeleteObject`，真正的对象读写。
分段上传（切片 27）不在本切片范围内。

## 1. 可行性

### 1.1 解决的问题

切片 25 让机器客户端（`aws-cli`/`rclone`/备份软件）能认证、能看到桶和文件列表，但
`PUT`/`GET`/`HEAD`/`DELETE` 全部落到 `handleUnsupported`，返回标准 `NotImplemented`——
机器客户端实际上还是完全无法读写 ZoneVault。本切片把"能列"补成"能读写"，是"给
ZoneVault 加一层 S3 协议"这件事真正有用起来的关键一刀。

### 1.2 项目边界

延续切片 25 已确认的边界：Go + MySQL 不变，Web UI 仍是唯一管理入口，S3 端点是数据
入口不是管理入口，不引入新运行时依赖（继续标准库手写，不引入 `aws-sdk-go`/
`minio-go`）。本切片不新增网络监听面、不新增管理页面，落在切片 25 已经确认过的
`s3.listen_addr` 独立监听器内，不需要为"新增网络依赖"这条再走一次确认。

### 1.3 现状盘点：为什么不能直接把 Web 上传/下载接口接过来用

读完 `internal/files`/`internal/zonewrite`/`internal/uploadcache`/`internal/s3api`
现有代码后，有三处现状决定了本切片不能简单复用 Web 端 `POST /api/v1/files/upload`
的路径，必须新增专门给 S3 用的写入入口：

1. **Web 上传是异步排队的**（[16-defer-file-commit.md](16-defer-file-commit.md)）：
   请求先落本地缓存、插一行 `upload_tasks`，返回 `202 Accepted`；真正写进 zone 是
   后台 worker 之后才做的事，前端靠轮询 `GET /api/v1/files` 判断"是否已落地"。真实
   S3 客户端（`aws-cli`/`rclone`/`restic`）不会轮询——`PUT` 成功之后立刻发起的
   `GET`/`HEAD` 必须能看到刚写的内容，否则同步工具会直接判定为失败或产生数据不一致。
2. **SigV4 验签当前把整个请求体读进内存**（`internal/s3api/sigv4.go`
   `maxSigV4BodyBytes = 16 << 20`，`Authenticate` 返回 `[]byte`）：切片 25 的桶操作
   请求体都很小，16 MiB 内存硬顶完全够用；真实对象（图片、文档、备份分片）随时可能
   超过这个数字，继续整包读进内存既有 16 MiB 的硬伤，放大这个上限又会让"一个恶意/
   异常客户端的大请求体拖垮内存"这个既有风险指数级放大。
3. **`files.Service.CreateFile` 不支持覆盖、也不支持隐式建目录**：撞同名直接
   `DUPLICATE_NAME`，父目录不存在直接 `PARENT_NOT_FOUND`。S3 的 `PUT` 语义是"覆盖已存在
   的 key"，且从不要求客户端先 `mkdir`——这两点在切片 25 §1.3 的落差清单里已经预告，
   本切片必须补上。

### 1.4 关键决策

以下四点是本切片真正需要你拍板的产品/工程取舍，其余（ETag 用 md5、Content-Type 固定
返回 `application/octet-stream`、key 校验规则）延续切片 25 已定的方向或是没有实际分歧
的工程细节，列在 §1.5 供你知情，不单独列决策表。

#### 决策 1：写入模型——同步直写 vs 复用现有异步队列

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| **A（推荐）. 同步直写** | `PutObject` 在同一次 HTTP 请求里完成：流式落临时文件（复用 `uploadcache.StageFile` 的"边读边算 sha256"手法）→ 按 sha256+size 查重 → 未命中则调用 `internal/zonewrite` 抽出的核心分配/写入逻辑，直接写 zone → 调用新的 `files.PutFile`（覆盖写）落地 → 返回 `200` + `ETag`。全程复用切片 10 已确认的全局写锁（决策 7），不新增第二把锁 | 请求耗时等于真实写入耗时（大文件可能几秒到几十秒），和 `aws-cli`/`rclone` 的默认超时假设一致（它们本来就假设 `PUT` 是同步的）；不新增状态机、不新增轮询协议 |
| B. 复用 `upload_tasks` 队列 | `PutObject` 落缓存后立刻返回，交给后台 worker 异步处理，客户端自己决定要不要重试 `HEAD` 确认 | 和真实 S3 客户端的同步假设冲突：`aws-cli cp`/`rclone copy` 成功后没有内建的"轮询直到出现"逻辑，会直接报告上传成功但其实内容还没写完；`restic` 一类备份软件更依赖"写完即可读"做完整性校验，这个方案会让本切片名不副实 |

**推荐方案 A**。这也意味着现有 `internal/zonewrite.ConsumeOne` 里"查重→分配→写入→
校验→提交"这一段核心逻辑需要抽成一个不经过 `upload_tasks` 表的方法，供 Web 异步路径
和 S3 同步路径共用，不重复实现一遍分配算法。

#### 决策 2：SigV4 请求体处理——PutObject 专用流式验证，不再要求整包读进内存

不是产品决策，是决策 1 的直接技术后果，一并列出说明改动范围：`Authenticate` 保留
现有的"整包读进内存"路径给桶操作（body 小、可以继续走内存），新增一条流式路径专供
`PutObject`：按 `X-Amz-Content-Sha256` 的三种形态（`UNSIGNED-PAYLOAD`/直接哈希/
`aws-chunked`）边读边写临时文件，`aws-chunked` 形态可以边解块验签边落盘，不需要先
在内存里拼出完整 body。新增一个可配置的单对象大小上限（`config.json` 的 `s3` 小节新增
`max_object_bytes`，和 `upload_cache.max_bytes` 同一个 `ByteSize` 类型），防止异常
客户端无限占满本地磁盘；超过这个上限返回 S3 标准的 `400 EntityTooLarge`。

推荐默认值 **5 GiB**（对齐真实 S3 单次 `PutObject` 的官方上限，超过这个大小 S3 生态
本来就要求走分段上传——分段上传是切片 27 的范围，不在这里越界实现）。

#### 决策 3：覆盖写（PUT 到已存在的 key）——旧内容要不要进回收站

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| **A（推荐）. 直接覆盖，旧内容不进回收站** | `files.PutFile` 原地 `UPDATE content_id`/`size_bytes`/`modified_at`，节点 `id` 不变；旧 `content_id` 不再被任何节点引用后，变成孤儿内容，由已有的浅/深 GC（切片 13/17）自然回收，和真实 S3"无版本控制时覆盖即丢弃旧对象"的默认语义一致 | `rclone sync`/`restic` 这类工具会频繁对同一个 key 重复 `PUT`（校验后判断内容没变则跳过，变了就整份重传覆盖），如果每次覆盖都进回收站，会在毫无用户操作的情况下疯狂堆积回收站条目，需要额外清理，和"回收站是给人手误删兜底"的产品定位不符 |
| B. 旧内容进回收站 | 覆盖前先把旧节点内容移入 `trashed_files`，和 Web UI 手动删除同一个语义 | 能防误覆盖，但会把回收站变成"S3 同步工具的版本历史"，量级和 Web UI 场景完全不同（人工删除是低频操作，机器同步的覆盖是高频操作），且真实 S3 也不是这么做的（要防误覆盖应该用 S3 原生的版本控制/对象锁，不在这三刀范围内） |

**推荐方案 A**。

#### 决策 4：`DeleteObject`——复用回收站 vs 硬删除

| 方案 | 说明 | 取舍 |
| :--- | :--- | :--- |
| **A（推荐）. 复用现有回收站**（`Files.Delete`） | `DeleteObject` 内部调用和 Web UI 删除同一个方法，删除的文件进 `trashed_files`，可以在 Web UI 里还原；目标 key 不存在时按 S3 规范静默返回 `204`（不是 `404`——真实 S3 `DeleteObject` 对不存在的 key 就是这么定义的，天然幂等） | 复用现成代码路径，不新增第二套"硬删除"逻辑；代价是 `rclone`/`restic` 做垃圾回收/过期备份清理时的批量删除也会进回收站，占用一份"逻辑上已删除但物理还占空间"的时间窗口，直到用户手动清空回收站或触发 GC——这本来就是回收站机制对全站统一的既有权衡，S3 入口没有理由搞一套例外 |
| B. 硬删除（不进回收站，直接从 `files` 表移除，不写 `trashed_files`） | 更贴近"machine client 删除的东西通常也不需要人工找回"的直觉，但需要新写一条"跳过回收站"的删除路径，和 Web UI 的删除语义产生分裂（同一个文件，Web 删会进回收站、S3 删不会），后续维护者容易看错 | — |

**推荐方案 A**，理由是"同一份数据两个入口，删除语义应该一致"这条本来就是切片 25
选定方案 C（桶绑目录）的核心卖点，不应该在这里破例。

### 1.5 非分歧事项（延续既定方向，供你知情）

- **ETag**：`zone_contents` 新增一个 `md5` 列（写入时和 sha256 一起流式累积，不重新
  读一遍文件），供 `ListObjectsV2`（补上切片 25 §2.1 留下的空 ETag 缺口）和
  `PutObject`/`HeadObject`/`GetObject` 的 `ETag` 头统一使用；去重键仍然是
  `sha256`+`size_bytes`，`md5` 只是展示字段，不参与查重判断。
- **Content-Type**：`files` 表不新增列，统一返回 `application/octet-stream`——
  `aws-cli`/`rclone` 的同步/备份场景按 key 和 size/ETag 判断，不依赖服务端回显的
  Content-Type；如果以后有"S3 传的图片要在 Web UI 里正确预览"这类需求，届时单独立项。
- **Key 校验/隐式建目录**：延续切片 25 §1.3 已经列清楚的规则（`a//b`、开头 `/`、单段
  超 255 字符拒收 `400 InvalidArgument`；`a` 和 `a/b` 同时存在报错，不能同时成立）。
  `PutObject` 在目标路径的中间目录不存在时隐式创建（S3 语义从不要求先 `mkdir`），这是
  `files.PutFile` 独有的新行为，只在 S3 落地路径上生效，不改变 Web UI `CreateFolder`
  必须显式创建的既有交互。
- **并发**：继续在切片 10 已确认的全局写锁内完成分配+写入，`PutObject` 之间、和 Web
  端的上传 worker 之间天然互斥，不新增细粒度锁。

### 1.6 本轮不做（留给后续切片，如果将来有需求）

- 分段上传（`multipart upload`）——切片 27 的范围，单次 `PutObject` 超过 §1.4 决策 2
  的大小上限直接拒绝，不在本切片里垫一个"临时拼接"方案。
- `GetObject` 的 HTTP `Range` 部分读取/断点续传——真实 S3 支持，但 `internal/storage`
  当前的 `WriteContent` 只会从头到尾顺序吐出整个内容，要支持任意字节范围需要新增
  "把内容内的全局偏移换算成落在哪个 segment 的哪个本地偏移"这段逻辑，工作量不小；
  本切片只做"完整下载"这个基础版本，`Range` 请求可以老实返回不支持（`200` 忽略
  `Range` 头，或标准 `NotImplemented`，具体在接口设计阶段确定），需要真正断点续传时
  再单独立项评估。
- 对象级别的 ACL/标签/生命周期/版本控制——和切片 25 §4.2 的"未启用/未实现"策略
  一致，客户端探测到的这类请求返回标准响应或 `NotImplemented`，不静默 `200`。

### 1.7 结论

做，按决策 1-4 的推荐方案（同步直写 + 覆盖写不进回收站 + `DeleteObject` 复用回收站）
推进，细化到原型（本切片没有新 UI 交互，大概率可以跳过独立的 `/design` 阶段，参照
[17-deep-gc.md §2](17-deep-gc.md)/[18-orphan-zone-reclaim.md §2](18-orphan-zone-reclaim.md)
"无 UI 变化"的写法处理）之前，先等你确认本节，尤其是决策 1/3/4 三处。
