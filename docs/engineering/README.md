# 工程约束

跨模块共用、维护时容易破坏的约束按主题阅读。产品行为与状态从[功能目录](../features/README.md)
进入，以相应功能说明与契约为准。

- [SQLite 运行约束](sqlite.md)：文件位置、连接、时间转换、写事务与耐久性。
- [单实例锁与启动顺序](instance-lock.md)：为什么端口占用不能代替启动互斥。
- [SQLite fixture 隔离](sqlite-fixtures.md)：文件库、前缀、清行与残留目录清理边界。
- [上传缓存所有权与故障恢复](upload-cache-ownership.md)：请求、队列与失败清理的交接和计费。
- [存储故障专项验证](storage-failure-validation.md)：Issue #33 已验收的 M07 修复、模拟故障、SIGKILL 与 M17/M18 真机证据，#35 有界文件系统 ENOSPC 和 #36 固件 UNC 读取验收，以及 M19–M20 与剩余崩溃边界的未测项。
- [浏览器验证证据](browser-verification.md)：真实构建、鼠标事件、浮层与 mock 的证明范围。
- [实际负载性能基线](performance-baseline.md)：Issue #31 的复现入口、测试观测、三轮合成/真机结果及适用范围；用户已接受验收结果，已合并本地 main 并完成关单。

修改共同机制时同步相应页面；只涉及一个功能的理由放在所属功能或设计说明，避免重复记录。
已失效的过程和测量流水账留在 Git，文档只维护仍适用的内容，见[文档维护](../maintenance/documentation.md)。

[返回文档目录](../README.md)
