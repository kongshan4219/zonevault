# 切片 47：单实例锁

状态：缓存锁已验收；数据库文件锁由[切片 54](54-sqlite-metadata.md)补充。

缓存目录文件锁在连接数据库和启动对账之前取得，防止第二个实例修改共享状态。

## 1. 设计依据

同配置第二个实例可能在端口冲突前执行启动对账，因此必须在连接数据库前阻止它。
使用缓存目录内的非阻塞 `flock`，与共享缓存的生命周期一致；进程崩溃由内核释放。
详细顺序、未选方案及回归点统一见[实例锁说明](../engineering/instance-lock.md)。

## 2. 实现

`internal/uploadcache/lock.go` 实现锁；`cmd/zonevaultd/main.go` 在连库前调用并持有到退出。
缓存对账跳过 `zonevaultd.lock`，`-check` 不加锁，不把文件里的 PID 当互斥事实。

## 3. 维护约束与验证边界

锁的取得顺序、inode 生命周期、测试与运行边界集中在[单实例锁说明](../engineering/instance-lock.md)。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
