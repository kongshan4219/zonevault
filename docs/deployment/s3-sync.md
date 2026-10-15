# 4. 桶同步：大小边界与兼容端点

切片 [36-s3-bucket-sync](../slices/36-s3-bucket-sync.md)/[37-s3-scheduled-sync](../slices/37-s3-scheduled-sync.md)
的桶同步在 Web UI 里配置,不需要启用 3 节的 S3 协议监听器。推送方向(本地→外部)由 SDK
自动分段上传,没有大小上限;**拉取方向(外部→本地)有两道边界**,切片
[51-sync-large-object-pull](../slices/51-sync-large-object-pull.md):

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

## 外部服务兼容

同步使用 Path-Style、SigV4 和目标配置的 region。SDK 客户端及分段上传管理器均显式
采用 `RequestChecksumCalculationWhenRequired`：不为普通上传自动添加可选的请求校验和，
避免不支持 `aws-chunked` 的兼容服务把封装与尾部校验和当成对象内容。SigV4、HTTPS
及 SDK 默认响应校验保留，不新增运行配置项，也不依赖宿主机的 AWS 环境变量。

旧版本可能在这类端点上出现“上传返回成功，但对象内容多出封装字节”的情况。升级不会
追溯检测或修复既有对象；已有数据需独立核对内容，不能仅凭成功计数或同步基线判定完整。

双向同步要求远端对象提供稳定、随内容变化的 ETag，并在上传与整桶列举之间保持一致。
仅能上传、下载或通过 `HeadBucket` 连接测试，不代表满足同步基线要求。当前公网测试
环境使用 Cloudflare R2，目标的 region 显式填写 `auto`；参数与凭据配置见
[开发环境](../development.md#公网-s3-测试服务)，实际检查范围见
[R2 兼容性验证](../features/r2-s3-compatibility.md)。

旧测试服务 `s3.cstcloud.cn` 存在缺失 ETag、跨接口标识不一致及部分扩展名回读内容异常，
仍不作为可靠双向同步目标；细节见[旧服务验证](../features/public-s3-compatibility.md)。
当前保留现有 ETag 契约，不新增按时间与大小猜测变化或逐对象下载重算哈希的回退策略。

公网集成工具及验收边界见[桶同步验证](../slices/36-s3-bucket-sync.md#6-维护约束与验证边界)。

[返回部署目录](../DEPLOYMENT.md)
