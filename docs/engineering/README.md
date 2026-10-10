# 工程约束

跨切片共用、维护时容易破坏的约束按主题阅读。产品行为与状态仍以[切片目录](../slices/README.md)
和相应契约为准。

- [SQLite 运行约束](sqlite.md)：文件位置、连接、时间转换、写事务与耐久性。
- [单实例锁与启动顺序](instance-lock.md)：为什么端口占用不能代替启动互斥。
- [SQLite fixture 隔离](sqlite-fixtures.md)：文件库、前缀、清行与残留目录清理边界。
- [上传缓存所有权与故障恢复](upload-cache-ownership.md)：请求、队列与失败清理的交接和计费。
- [浏览器验证证据](browser-verification.md)：真实构建、鼠标事件、浮层与 mock 的证明范围。

修改共同机制时同步相应页面；只涉及一个切片的理由直接放在该切片，避免重复记录。
已失效的过程和测量流水账留在 Git，文档只维护仍适用的内容，见[文档维护](../maintenance/documentation.md)。

[返回文档目录](../README.md)
