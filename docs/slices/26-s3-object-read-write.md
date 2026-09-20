# 切片 26：S3 对象读写

状态：验收通过，已合并 `main`（`68ea311`）；2026-09-20 的 0 字节对象修复（§8）验收通过，已合并 `main`（`a0cfc3f`）。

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

**可行性确认结论（2026-09-05，用户通过 AskUserQuestion 确认）：**

| # | 决策点 | 确认结果 |
| :-- | :--- | :--- |
| 1 | 写入模型 | **推翻本节 A/B 两个原方案，改为方案 C（用户提出）：复用 `upload_tasks` 异步队列，但把"字节落进本地缓存"视为 S3 协议层面的写入成功**——`PutObject` 流式落缓存（边落盘边算 sha256/md5）、插入队列任务后立即对客户端返回 `200`+`ETag`，不等后台 worker 真正写完 zone。取舍见 §1.4a（推翻原推荐 A 的说明） |
| 2 | 覆盖写旧内容 | 按推荐方案 A：**不进回收站**，直接变孤儿内容交给既有 GC 回收 |
| 3 | `DeleteObject` | 按推荐方案 A：**复用现有回收站**（`Files.Delete`），目标不存在按 S3 规范静默 `204` |
| 4 | `Range` 支持 | 按推荐：**本切片不做**，只支持完整下载 |

进入接口/数据设计（§3-§5）；本切片没有新 UI 交互，跳过独立的原型阶段（见 §2）。

#### §1.4a 决策 1 的最终方案（推翻 A/B，采纳用户提出的方案 C）

方案 C 保留了方案 A"客户端不用轮询、`PUT` 返回即代表可以读"的体验，同时保留了方案
B"完全复用现有 `upload_tasks`/`zonewrite` 流水线（查重、全局写锁、分配算法、崩溃恢复）
不重复实现一遍"的工程收益——**代价是牺牲了一段短暂的读己所写窗口**：`PutObject`
返回成功之后，紧接着的 `GetObject`/`HeadObject`/`ListObjectsV2` 要等后台 worker
（空闲间隔 1 秒，见 [10-zone-write.md §3.5](10-zone-write.md)）真正把这个任务出队
落地成 `files` 节点之后才能看到，中间有一个通常在一两秒内、理论上无上限（如果队列
积压）的不一致窗口。

这一点必须在 §6 验收标准里明确写出来，且黑盒验收时要按"`PUT` 后允许短暂等待再
`GET`/`ls`"的方式验证，不能假设立即可见——否则会被误判成 bug。真实使用场景下
（`rclone sync`/`restic backup` 这类工具）通常是"整批传完之后才校验/收尾"，不是
"每传一个文件立刻回读校验"，这个窗口在实际工作流里的影响预计有限；如果后续真机
验收发现某个客户端因为这个窗口出现问题，再回来调整（比如让 `PutObject` 在返回前
轮询等待队列里那一条任务被消费，超时再回退成"已接受"语义）。

## 2. 原型

不新增、不修改任何 UI 交互——本切片全部改动在原生 S3 协议端点（机器客户端）和后台
写入流水线内部，Web UI 没有任何可见变化，和 [17-deep-gc.md §2](17-deep-gc.md)/
[18-orphan-zone-reclaim.md §2](18-orphan-zone-reclaim.md)"无 UI 变化"是同一个情况，
跳过独立的 `/design` 阶段。

## 3. 字段与状态

本节是给下一次会话（或你）直接开始实现用的内部接口设计，以下方法/字段均为新增，
**均以"确认后再写代码"为前提，尚未实现**。

### 3.1 `internal/files`：三个新方法 + 两个新错误码

| 新增 | 说明 |
| :--- | :--- |
| `FindChild(ctx, ownerID uint64, parentID *uint64, name string) (Node, bool)` | 只读查找：`parentID` 目录下是否有叫 `name` 的存活节点（文件或文件夹都可能）。供 §3.2/§3.3 复用，避免重复实现 `nameTaken` 那套遍历逻辑 |
| `EnsureFolderPath(ctx, ownerID uint64, startParentID *uint64, segments []string) (parentID *uint64, ferr *Error)` | S3 独有的隐式建目录（"mkdir -p"）：从 `startParentID` 开始，对 `segments` 里每一段——已存在且是文件夹就下钻，已存在且是文件就报 `CodeNameIsFile`，不存在就用现有 `CreateFolder` 创建（`CreateFolder` 内部已经处理了并发建同名目录的 `CodeDuplicateName` 竞态，命中时 `EnsureFolderPath` 重新 `FindChild` 一次即可，不是新问题）。Web 端不调用这个方法，`CreateFolder` 的既有"必须先建父目录"语义不受影响 |
| `PutFile(ctx, ownerID uint64, parentID *uint64, name string, sizeBytes int64, contentID uint64) (Node, *Error)` | S3 覆盖写入口：目标不存在时行为等同 `CreateFile`；目标存在且是文件时**原地** `UPDATE size_bytes/content_id/modified_at`，`id` 不变（决策 3：旧 `content_id` 不特殊处理，变孤儿后交给既有 GC）；目标存在且是文件夹时报 `CodeNameIsFolder`。`CreateFile` 本身不改行为，继续给 Web 端用，撞同名依旧是 `CodeDuplicateName` |

新增错误码（`internal/files` 包级常量，追加在既有错误码后）：`CodeNameIsFile`
（"这一级应该是文件夹，但已经是一个文件"）、`CodeNameIsFolder`（"这一级应该是文件，
但已经是一个文件夹"）。两者都是切片 25 §1.3 落差清单第 2 条的具体落地，s3api 层统一
翻译成 S3 标准的 `400 InvalidArgument`（真实 S3 是扁平命名空间，不存在这类冲突，找不到
更贴切的标准错误码，延续切片 25 对"树↔S3 key 落差"问题的处理方式）。

### 3.2 `internal/uploadcache` + `upload_tasks`：新增 `Overwrite` 字段

`Task` 结构体新增 `Overwrite bool` 字段，`InsertTask` 一并写入新列（§5.1）。Web 端上传
路径（`internal/httpapi` 现有 handler）插入任务时固定传 `Overwrite: false`，行为不变。
S3 `PutObject` 路径插入任务时传 `Overwrite: true`。

**S3 路径不调用 `PathQueued` 前置查重**：Web 端用它防止两个并发上传各自通过校验、最终
在 worker 阶段互相冲突（[16-defer-file-commit.md §3.2](16-defer-file-commit.md)）——这
对不支持覆盖的 `CreateFile` 语义是必要的。S3 的 `PutFile` 本身就是覆盖语义，两个并发
`PutObject` 打到同一个 key 属于合法场景（真实 S3 对此也不承诺顺序，谁的请求先到达
worker 谁先落地，后一个覆盖前一个），没有必要在入队前拦一次。

### 3.3 `internal/zonewrite`：`ConsumeOne` 落地分支按 `Overwrite` 选择方法

```
parentID, name, ferr := s.Files.ResolvePath(ctx, task.UserID, task.Path)
if ferr == nil {
    if task.Overwrite {
        _, ferr = s.Files.PutFile(ctx, task.UserID, parentID, name, int64(task.SizeBytes), contentID)
    } else {
        _, ferr = s.Files.CreateFile(ctx, task.UserID, parentID, name, int64(task.SizeBytes), contentID)
    }
}
```

其余失败静默丢弃、回滚逻辑不变（§3.3 决策 3 已确认"旧内容不进回收站"，`PutFile`
覆盖成功不算失败路径，不触发这段回滚）。

### 3.4 `internal/s3api`：拆分"头部验签"和"请求体消费"

现状问题（§1.3 第 2 点）：`withSigV4Auth` 中间件在到达任何具体 handler 之前，已经
用 `Verifier.Authenticate` 把整个请求体读进内存 `[]byte`。`PutObject` 必须避免这一步，
否则大对象直接撑爆内存或撞 16 MiB 硬顶。

拆分 `internal/s3api/sigv4.go`：

- `Verifier.AuthenticateHeaders(r) (*PendingAuth, *AuthError)`：只做签名头校验（解析
  `Authorization`/`X-Amz-Date`/查密钥/算 `stringToSign`/比对签名），**不读 `r.Body`**。
  `PendingAuth` 携带校验通过所需的派生状态（`signingKey`/`amzDate`/`scope`/
  `expectedSig`/声明的 `X-Amz-Content-Sha256` 头值），供后续两个方法之一消费 body。
- `(*PendingAuth) ReadBuffered(r, maxBytes) ([]byte, *AuthError)`：现有 `readVerifiedBody`
  逻辑原样保留，给桶操作（`ListBuckets`/`CreateBucket`/.../`ListObjectsV2`）这类 body
  为空或很小的请求用，`maxBytes` 沿用现有 `maxSigV4BodyBytes`（16 MiB）健全性上限。
- `(*PendingAuth) StreamTo(r, dst io.Writer, maxBytes) (sha256Hex string, size int64, *AuthError)`：
  新增，三种 payload 形态（`UNSIGNED-PAYLOAD`/直接哈希/`aws-chunked`）都改成边读边写
  `dst`（`PutObject` 传入的是暂存临时文件），不在内存里攒完整 body；`aws-chunked` 的
  逐块验签逻辑（`decodeChunkedBody`）同步改成边解块边写 `dst`。`maxBytes` 对应决策 2
  的单对象大小上限，超出返回新错误码 `CodeEntityTooLarge`（s3api 层翻译成标准
  `400 EntityTooLarge`）。

`withSigV4Auth` 中间件改成只调用 `AuthenticateHeaders`，把 `*PendingAuth`（连同
`UserID`/`CredentialID`）放进 context；原来两处直接读 `AuthResult.Body`/`UserID` 的
调用点（如果有)相应改成从 context 取 `*PendingAuth` 再按需消费。`TouchLastUsed` 的
调用时机不变（验签头通过即算"用过一次"，不需要等 body 读完）。

### 3.5 `zone_contents` 新增 `md5` 列，写入路径同步累积

不管走去重命中还是真实新写入，`ETag` 都需要一个 MD5：

- **真实新写入**（`zonewrite` 分配+写入路径）：`writeSegments`/`writeAndVerify` 现在
  只累积 sha256 校验，改成用 `io.MultiWriter` 同时喂 sha256（校验/去重键，不变）和
  md5（新，只为展示），写完后一并存入 `zone_contents.md5`。
- **S3 `PutObject` 暂存阶段**：`StreamTo`（§3.4）已经要算 sha256（校验声明的内容哈希/
  aws-chunked 分块签名），暂存到本地文件时用 `io.MultiWriter` 顺带算好 md5，跟着
  `uploadcache.Task` 一起传给 worker（`Task` 新增 `MD5Hex string`，落地时如果这次是
  真实新写入，直接用它写 `zone_contents.md5`，不用在 `zonewrite` 里重新读一遍文件
  再算一次；去重命中的情况下这个字段被丢弃，因为已有内容的 `md5` 早已确定）。
- **Web 端 `POST /api/v1/files/upload`**：`uploadcache.StageFile` 目前只算 sha256，
  同步加一份 md5 累积（`io.MultiWriter`），`Task.MD5Hex` 一并传递——这样 Web 端上传的
  内容以后通过 S3 协议 `ListObjectsV2`/`GetObject` 访问时也有正确的 `ETag`，不是只有
  S3 写入的内容才有。
- **历史行**：升级前已存在的 `zone_contents` 行 `md5` 是 `NULL`，`ETag` 输出空字符串
  `""`（和切片 25 §2.1 现状一致，不是新引入的缺陷，只是缩小了这个缺口的范围）。

## 4. 接口

### 4.1 原生 S3 协议：新增对象级路由

`internal/s3api/handlers.go` 的 `NewHandler` 在切片 25 已有的桶级路由基础上新增（Go
1.22+ `http.ServeMux` 的 `{key...}` 通配段捕获包含 `/` 的剩余路径）：

```go
mux.HandleFunc("PUT /{bucket}/{key...}", h.handlePutObject)
mux.HandleFunc("GET /{bucket}/{key...}", h.handleGetObject)
mux.HandleFunc("HEAD /{bucket}/{key...}", h.handleHeadObject)
mux.HandleFunc("DELETE /{bucket}/{key...}", h.handleDeleteObject)
```

`http.ServeMux` 按"更具体的模式优先"匹配，`/{bucket}/{key...}` 比 `/{bucket}` 更具体，
两者共存不冲突；`handleUnsupported` 兜底继续覆盖其它未识别组合（分段上传的
`?uploads`/`?partNumber=` 等，留给切片 27）。

### 4.2 `PUT /{bucket}/{key}`（PutObject）

请求：`X-Amz-Content-Sha256` 三种形态之一（同切片 25 §1.6）；`Content-Length` 或
（`aws-chunked` 时）`x-amz-decoded-content-length` 头给出真实负载大小，用于决策 2 的
大小上限预检（提前拒绝声明就超限的请求，不用等读完）。

处理顺序：桶存在且属于当前用户（否则 `404 NoSuchBucket`）→ key 语法校验（§1.5，
失败 `400 InvalidArgument`）→ 按 `Content-Length`/声明大小做 §5.2 大小上限预检（失败
`400 EntityTooLarge`）→ `PendingAuth.StreamTo` 流式暂存到本地临时文件+算 sha256/md5
（大小超限或签名/哈希不匹配，失败 `403 SignatureDoesNotMatch` 或 `400 EntityTooLarge`，
临时文件清理）→ `EnsureFolderPath` 建好 key 除最后一段外的中间目录（冲突失败
`400 InvalidArgument`，对应 `CodeNameIsFile`）→ `uploadcache.CommitStaged` 落缓存 →
`InsertTask(Overwrite: true)` → 返回 `200`，`ETag: "<md5十六进制>"`。

失败响应：

| HTTP 状态 | S3 错误码 | 触发条件 |
| :--- | :--- | :--- |
| 404 | `NoSuchBucket` | 桶不存在或不属于当前用户 |
| 400 | `InvalidArgument` | key 语法不合法（§1.5），或路径中间段与已有文件冲突（`CodeNameIsFile`） |
| 400 | `EntityTooLarge` | 声明或实际大小超过决策 2 的单对象上限 |
| 403 | `SignatureDoesNotMatch` | 签名或声明的内容哈希与实际不符（延续切片 25 §4.2 的统一归一） |

### 4.3 `GET /{bucket}/{key}`（GetObject）

处理顺序：桶存在且属于当前用户（否则 `404 NoSuchBucket`）→ key 语法校验 → 按 key
切分出目录段+文件名，沿桶根目录逐级 `FindChild` 下钻（中途任何一段不存在，或不是
文件夹，或最后一段不是文件——统一按"这个 key 当前没有对应的对象"处理，folder 节点
命中同一个 key 时**不**当作对象返回，直接算未命中，见 §1.5）→ 未命中 `404 NoSuchKey`
→ 命中调用 `zonewrite.ResolveContent`：设备当前不可用 `503 ServiceUnavailable`
（延续 [10-zone-write.md §4.2](10-zone-write.md) `CONTENT_UNAVAILABLE` 的判断）→ 写
响应头（`Content-Length`/`Content-Type: application/octet-stream`/
`ETag: "<md5>"`（md5 为空时不带这个头，不是带空字符串）/`Last-Modified`）→
`zonewrite.WriteContent` 流式写出 body。本切片不支持 `Range`（决策 4），带 `Range`
头的请求按完整下载处理，忽略该头，响应仍是 `200` 不是 `206`。

### 4.4 `HEAD /{bucket}/{key}`（HeadObject）

和 GetObject 走同一套 key 解析，只写头不写 body，失败只回状态码（`404`/`503`/`404`
桶不存在同 §4.2/§4.3，不写 XML，和切片 25 `HeadBucket` 同一个约定）。

### 4.5 `DELETE /{bucket}/{key}`（DeleteObject）

处理顺序：桶存在且属于当前用户（否则 `404 NoSuchBucket`，DeleteObject **要求桶存在**，
和 key 允许不存在是两回事）→ key 语法校验 → 解析同 §4.3；解析不到对应的文件对象
（不存在、或命中的是文件夹）→ 直接 `204`（S3 规范：删除不存在的 key 视为成功，
决策 3 已确认幂等）→ 命中则调用 `Files.Delete`（移入回收站）→ `204`。`Files.Delete`
理论上可能返回 `CodeNotFound`（解析和真正删除之间的竞态：另一个请求刚好先删了）——
同样按 `204` 处理，不暴露成 `500`。

## 5. 数据

### 5.1 `upload_tasks` 新增列：`overwrite`

```sql
ALTER TABLE `upload_tasks`
  ADD COLUMN `overwrite` BOOLEAN NOT NULL DEFAULT FALSE COMMENT '为 TRUE 时落地使用 files.PutFile(覆盖写),FALSE 时使用 files.CreateFile(撞同名报错);仅 S3 PutObject 路径写 TRUE,Web 端上传恒为 FALSE';
```

### 5.2 `zone_contents` 新增列：`md5`

```sql
ALTER TABLE `zone_contents`
  ADD COLUMN `md5` CHAR(32) NULL COMMENT '内容的 MD5(小写十六进制),只给 S3 协议的 ETag 展示用,不参与去重判断(去重键仍是 sha256+size_bytes);历史行为 NULL,ETag 此时输出空字符串';
```

### 5.3 `config.json`：`s3` 小节新增 `max_object_bytes`

和 `upload_cache.max_bytes` 同一个 `ByteSize` 类型，默认（未配置时）取决策 2 建议的
**5 GiB**；这是单次 `PutObject` 的硬顶，不是累计磁盘配额（累计配额继续由
`upload_cache.max_bytes` 的准入计数器把关，`PutObject` 暂存到缓存目录时复用同一个
`Reserve`/`Release` 机制，不新增第二套配额账本）。

```go
type S3Config struct {
    ListenAddr     string   `json:"listen_addr"`
    MaxObjectBytes ByteSize `json:"max_object_bytes"`
}
```

### 5.4 `docs/SCHEMA.md`/`docs/HTTP_API.md` 影响预告

验收通过后回写：`SCHEMA.md` §3.5（`upload_tasks`）补 `overwrite` 列说明、§3.7
（`zone_contents`）补 `md5` 列说明；`HTTP_API.md` 目前没有 S3 协议章节（切片 25 的
S3 协议端点没有回写进 `HTTP_API.md`，那份文档目前只覆盖 `/api/v1/*` JSON 契约）——
延续这个既定分工，本切片同样不回写 `HTTP_API.md`，S3 协议契约的唯一权威记录是本
文档 + 切片 25 文档，`docs/DEPLOYMENT.md` 补一条 `s3.max_object_bytes` 配置项说明。

## 6. 验收标准（草案，供你确认接口/数据设计时一并过目）

- `aws --endpoint-url ... s3 cp <本地文件> s3://<bucket>/<key>` 成功；**允许短暂等待
  （建议 3-5 秒）后**再 `aws s3 ls`/`aws s3 cp s3://.../<key> -`，验证内容逐字节一致——
  不假设 `cp` 返回瞬间就能读到（决策 1 已确认的窗口，见 §1.4a）。
- 覆盖写：对同一个 key 连续 `PUT` 两次不同内容，等待落地后 `GET` 返回最新内容；旧
  内容变孤儿后能被浅/深 GC 正常回收（不是新的孤儿类型，复用既有 GC 判定）。
- `PutObject` 到一个中间目录不存在的 key（如 `a/b/c.txt`，`a`、`a/b` 都不存在）自动
  建出目录结构，Web UI"全部文件"里能看到新建的 `a`/`a/b` 文件夹和 `c.txt`。
- key 语法边界（`a//b`、开头 `/`、单段超 255 字符、`a` 和 `a/b` 冲突）均返回
  `400 InvalidArgument`，不 panic、不产生半成品节点。
- `rclone copy`/`rclone sync`（含 `--checksum`）、`restic backup`/`restic restore`
  跑通完整流程；`aws s3 rm` 删除后 Web UI 回收站能看到并还原。
- 单对象超过 `max_object_bytes` 返回 `400 EntityTooLarge`，不占用磁盘/内存资源
  （提前按声明大小拒绝，不用等读完整个 body）。
- `DeleteObject` 对不存在的 key 返回 `204`；`GetObject`/`HeadObject` 对不存在的 key
  返回 `404 NoSuchKey`；对一个 key 恰好是某个"目录前缀"（即只有 `a/b` 这个文件而没有
  `a` 本身）执行 `GET`/`HEAD`/`DELETE a` 均按"对象不存在"处理。
- `internal/files`/`internal/uploadcache`/`internal/zonewrite`/`internal/s3api`/
  `internal/httpapi` 相关包测试 + 全量 `go test ./...` 通过；
  `go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd` 通过。
- 黑盒验收：你能用 `aws-cli`/`rclone` 完成"上传一批真实文件→在 Web UI 里看到→改动
  几个文件重新上传（覆盖）→删除几个→在 Web UI 回收站还原→用 `rclone` 重新拉取校验"
  的完整闭环。

## 7. 实现与验收

**实现范围。** 按第 3-5 节设计原样实现，外加两处实现期发现的调整：

- `internal/files`：`FindChild`/`EnsureFolderPath`/`PutFile` 三个新方法，`NAME_IS_FILE`/
  `NAME_IS_FOLDER` 两个新错误码（§3.1）。
- `internal/uploadcache`：`Task.Overwrite`，`StageFile` 改成同时流式累积 `sha256`+`md5`
  两个哈希（§3.2）。
- `internal/zonewrite`：`ConsumeOne` 落地分支按 `Overwrite` 选 `CreateFile`/`PutFile`
  （§3.3）；`writeAndVerify`/`writeSegments` 同步产出 `md5`；`commitContent` 把 `md5` 写进
  `zone_contents`。
- `internal/s3api`：`sigv4.go` 拆出 `AuthenticateHeaders`/`PendingAuth`（只验头，不吃
  body），新增 `streambody.go` 的 `hashCheckedReader`/`chunkedReader` 把原来"整个 body 算完
  哈希再返回"的验签逻辑改成流式验证（§3.4）；新增 `objects.go` 实现四个对象级 handler。
- 两个新迁移：`0019_upload_tasks_add_overwrite.up.sql`、
  `0020_zone_contents_add_md5.up.sql`（§5.1/§5.2）。
- **和 §3.5 设计的一处偏差：不新增 `upload_tasks.md5` 列。** 原设计打算在暂存阶段
  （`uploadcache.StageFile`）算好 `md5` 存进 `upload_tasks`，worker 落地时再原样搬进
  `zone_contents.md5`。实现时发现没必要：worker 走真实写入（非去重命中）时本来就要重新
  读一遍缓存文件算 `sha256` 校验（`writeAndVerify`/`writeSegments`），在这个已有的
  `io.TeeReader` 上加一个 `io.MultiWriter` 分支同步算 `md5` 零额外 I/O，也不需要让
  `upload_tasks` 多一列"跨进程重启也要保真"的中间值。所以只加了
  `zone_contents.md5`，由 worker 在 `commitContent` 时一并写入，`uploadcache.StageFile`
  仍然只是为了让 `PutObject` 能立刻拿到 `ETag`（响应给客户端）而在暂存阶段顺带算出
  `md5`——两处 `md5` 计算各自独立、互不依赖，不是本来设计的"暂存算好→原样传递"。
- **`ListObjectsV2` 的 `ETag` 补齐**（§1.5 已确认的非分歧项，实现时一并做完，不算新决策）：
  `internal/s3api/listing.go` 的 `objectRecord` 带上 `contentID`，`handlers.go` 新增
  `etagFor` helper，按 `contentID` 查 `zonewrite.Service.MD5ForContent`（新增的轻量方法，
  只读 `zone_contents.md5` 一列，不像 `ResolveContent` 那样解析设备/挂载点/分段——列表操作
  不该因为设备暂时不可用就整个请求失败）填 `ETag`，补上切片 25 §2.1 留下的空字符串缺口。

**实现期发现并修复的一个和本切片无关的 Go 标准库行为：** `http.ServeMux` 对带 `//`/`/./`/
`/../` 的请求路径会在分发到已注册 handler 之前先发 307 重定向（"clean path"），真实 S3
客户端不会跟着重定向重新签名请求，会直接把 307（空 body）当协议错误处理，而不是我们想要的
`400 InvalidArgument`。这个问题在切片 25 就已经存在（会影响任何带这类路径的桶级/对象级
请求），本切片新增的 `key` 语法校验测试（`a//b.txt` 应该报 `400`）第一次把它测出来。修复：
`handlers.go` 的 `withSigV4Auth` 中间件在验签之前先用 `path.Clean(r.URL.Path) !=
r.URL.Path` 拦一道，命中就直接返回我们自己的 `InvalidArgument` XML 错误，不让请求走到
`ServeMux` 的重定向逻辑。

**自验证。**

- `internal/files`（新增 7 个测试）、`internal/uploadcache`、`internal/zonewrite`、
  `internal/s3api`（新增 `objects_test.go` 端到端测试 10 个 + `sigv4_test.go` 流式验签
  测试 5 个）、`internal/httpapi` 相关包测试全部通过，真连 `config.json` 配置的 MySQL，
  `zvtest_` 前缀隔离；对象读写在合成（非真实）HM-SMR 设备上端到端验证：`PutObject` →
  排空队列 → `GetObject`/`HeadObject`/`ListObjectsV2`，字节和 `ETag` 逐一核对。
- `env GOCACHE=/tmp/zonevault-go-build-cache go test ./...` 全量通过（14 个包）。
- `go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd` 通过。

**已知问题（不在本切片范围内，如实记录，呼应切片 24 §6 已经记录过的同一个问题）：**
`internal/httpapi`/`internal/zonewrite`/`internal/s3api` 三个包默认 `go test`（600s 单包
超时）在这次自验证过程中都单独触发过超时——不是死锁，是真的慢：每个测试各自独立调用
`newFixture`/`applyMigration` 类 helper，从 `0000` 到最新版本重放全部迁移文件建一遍
`zvtest_` 前缀表，每条 `CREATE`/`ALTER TABLE` 都是一次到远程 MySQL（`192.168.254.254`，
非本机）的真实网络往返；本切片新增的两个迁移文件让这个"每个测试重放全部迁移"的固定开销
又增加了两步，在原本已经卡在临界值的包上把耗时推过了 600s。用
`SHOW FULL PROCESSLIST`/`information_schema.PROCESSLIST` 只读排查过，确认不是锁等待或
死锁——`State` 显示的是 `committing alter table to storage engine`/`preparing for alter
table` 等正常阶段，只是排队久；带 `-timeout=1800s` 重跑后三个包都能正常跑完并通过
（`internal/httpapi` 1249s-1563s、`internal/zonewrite` 630s-1238s、`internal/s3api`
157s-755s，视和其它包并发跑测试与否波动）。你已经在切片 24 确认过这类"共享 fixture 刻意
不合并、总耗时换取每包测试独立可读"的取舍本切片范围不处理，这里补一笔：这不是新引入的
死锁或回归，只是既有开销随迁移文件数量线性增长的自然结果。

**未验证（实现阶段记录，已被后续验收覆盖）：** 本段写于实现完成、正式验收之前，记录的是
当时的验证边界——没有操作过真实 HM-SMR/ZBD 设备、生产配置或活动服务，所有验证都在合成
设备（fake sysfs + 临时目录当 zonefs `seq/N` 文件）上完成；`PutObject`/`GetObject`/
`HeadObject`/`DeleteObject` 和真实 `aws-cli`/`rclone`/`restic` 客户端的互操作性当时还没
走过黑盒验收。本切片随后已按第 6 节验收标准完成黑盒验收并合并 `main`（见文档顶部状态行），
此处按原样保留作实现阶段的记录，不代表当前状态。

## 8. 修复记录

### 2026-09-20：`PutObject`/`UploadPart` 收不下 0 字节对象

**原因。** `internal/s3api/objects.go` 的 `declaredObjectSize` 用 `r.ContentLength > 0`
判断"客户端有没有给出负载大小"，把 `Content-Length: 0` 和"根本没带这个头"混为一谈。
Go 的 `http.Request` 用 `-1` 表示缺失、用 `0` 表示客户端确实声明了 `Content-Length: 0`，
所以任何 0 字节对象都在 §4.2 处理顺序的第三步（§1.4 决策 2 的大小上限预检）之前被判成
`400 InvalidArgument: Missing Content-Length`，根本到不了暂存和入队。

影响面是两个端点，因为 `handleUploadPart` 复用同一个 helper：

- `PUT /{bucket}/{key}`（本切片 §4.2）：0 字节对象在 S3 生态里是常规存在（`.nojekyll`、
  `rclone`/`restic` 的占位文件、`aws s3 cp` 一个空文件），真实 S3/MinIO 照收不误。
- `PUT /{bucket}/{key}?partNumber=N&uploadId=X`（[切片 39 §1.5](39-s3-multipart-upload.md)）：
  该节明确写了"本切片**不做**最小分段校验，客户端传多小的分段都接受"，空分段同样被这个
  判断挡在门外，没有达到已确认的标准。

`aws-chunked` 形态的空对象不受影响：那条路径的真实大小取自
`X-Amz-Decoded-Content-Length: 0`，走的是 helper 里更靠前的分支。

**发现经过。** [切片 51](51-sync-large-object-pull.md) §5 写空对象同步用例时撞上：那个
用例的"假外部 S3"就是 ZoneVault 自己的 `internal/s3api`，通过 `aws-sdk-go-v2` 预置一个
0 字节远端对象时被自己的端点拒收。当时按 AGENTS.md §4 判定为切片 26 遗留的独立缺陷，
挂靠本切片、单独走 `fix/` 分支，用例改用直写文件树的 helper 绕开协议入口。

**改动。** `internal/s3api/objects.go` `declaredObjectSize` 的判据从 `r.ContentLength > 0`
改成 `r.ContentLength >= 0`，并在注释里写清 `-1`/`0` 的语义区别。缺失长度
（`Transfer-Encoding: chunked` 且没有 `x-amz-decoded-content-length`）仍然返回
`400 InvalidArgument`——那种请求没法做 §1.4 决策 2 的大小上限预检，这道门禁本身是对的，错的只是
把 0 也算进"缺失"。其余逻辑一律不动：`Reserve(0)`、`StageFile`（`limit+1` 的
`io.LimitReader`）、`CommitStaged`、`InsertTask`、以及
`zonewrite.ConsumeOne` 里[切片 16 §6](16-defer-file-commit.md) 已经修过的"0 字节内容不
分配 zone 空间、直接记一行 0 段账本"路径，对 0 字节输入本来就都是正确的。

**新增测试。**

- `internal/s3api/objects_test.go`：`TestHandlePutObjectAcceptsZeroByteObject`
  （空对象 `PUT` → `200` + 空内容 md5 `d41d8cd98f00b204e9800998ecf8427e` 的 `ETag` →
  排空队列 → `GET`/`HEAD` 返回 `Content-Length: 0` 和同一个 `ETag` → `ListObjectsV2`
  的 `Size` 为 0）、`TestHandlePutObjectWithoutContentLengthReturnsInvalidArgument`
  （`ContentLength = -1` 仍然 `400 InvalidArgument`，守住这次修复的边界，防止以后被
  "顺手放行"）。修复前第一个用例实测复现 `400 InvalidArgument: Missing Content-Length.`。
- `internal/s3api/multipart_test.go`：`TestMultipartUploadAcceptsEmptyPart`（空分段
  `UploadPart` → `200`，`Complete` 拼出 0 字节对象，`GET` 回 0 字节和空内容 md5）。
- `internal/s3sync/objectsize_test.go`：`TestRunDownloadsEmptyObject` 改回用
  `putRemoteObject`（真实 `aws-sdk-go-v2` 客户端走完整 `PutObject` 协议入口）预置远端
  空对象，不再绕过协议层；随之删掉只为绕过而存在的 `putRemoteFileDirect` helper。这个
  用例现在同时覆盖"空对象推得上去"和"推上去之后拉得回来"，是这次修复最接近真实客户端的
  一条证据——预置用的是独立第三方 SDK，不是被测代码自己。

**验证。** 上述四个用例先单独跑通，再跑 `make test` 全量门禁；均真连 `config.json` 配置的
MySQL、`zvtest_` 前缀隔离，设备侧是合成 HM-SMR 设备。没有操作过真实 HM-SMR/ZBD 设备、
生产配置、活动服务或正式业务表。

**黑盒验收（2026-09-20，用户执行）。** 用真实 `aws-cli`（独立第三方客户端）对着跑在生产
`config.json` 上的 `zonevaultd` 走了一遍：`put-object` 一个空文件返回 `200` +
`ETag "d41d8cd98f00b204e9800998ecf8427e"`；轮询 2 秒后 `head-object` 返回
`ContentLength: 0` 和同一个 `ETag`；`get-object` 取回 0 字节；`aws s3 cp` 这条高层命令
传空文件同样成功；`list-objects-v2` 里 `Size` 为 0。修复达成。

**顺带确认的一条既有行为（非缺陷，记录留档）。** 验收脚本在 `aws s3 cp` 之后立刻对同一个
key 发 `DeleteObject` 清理，收到 `204` 但实际什么都没删掉：那一刻对象还在 §1.4 决策 1 的
读己之写窗口里，`resolveObject` 解析不到它，于是走了 §4.5 "key 不存在按 S3 规范静默返回
`204`" 这条幂等规则，对象随后照常落地并留在桶里。这是异步写入模型的直接推论，不是本次修复
引入的，也不是缺陷；已在 [HTTP_API.md](../HTTP_API.md) §15 的"对象写入模型"里补一句说明，
提示"上传后立刻删除"要等 `HeadObject` 返回 `200` 之后再删。

**对应提交。** `65a3ecb`（分支 `fix/slice-26-zero-byte-putobject`），已合并 `main`
（`a0cfc3f`）。
