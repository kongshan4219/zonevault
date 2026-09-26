# 工程约束

跨切片共用、维护时容易破坏的约束按主题阅读。产品行为与状态仍以[切片目录](../slices/README.md)
和相应契约为准。

- [单实例锁与启动顺序](instance-lock.md)：为什么端口占用不能代替启动互斥。
- [MySQL fixture 隔离](mysql-fixtures.md)：前缀、清行、串行与残表清理边界。
- [浏览器验证证据](browser-verification.md)：真实构建、鼠标事件、浮层与 mock 的证明范围。

修改共同机制时同步相应页面；只涉及一个切片的理由直接放在该切片，避免重复记录。
已失效的过程和测量流水账留在 Git，文档只维护仍适用的内容，见[文档维护](../maintenance/documentation.md)。

[返回文档目录](../README.md)
