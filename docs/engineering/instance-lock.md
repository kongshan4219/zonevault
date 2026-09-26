# 单实例锁与启动顺序

同一上传缓存目录只能有一个服务实例。实现范围见[切片 47](../slices/47-single-instance-lock.md)，
运行约定见[缓存与启动](../deployment/upload-cache.md)。

## 必须先加锁

启动对账会清理分段上传与 pending 内容，还会启动写入 worker；这些步骤发生在监听端口之前。
因此端口已占用的错误出现得太晚，不能用它防止第二个实例修改共享状态。

[启动入口](../../cmd/zonevaultd/main.go)在读取配置之后、连接数据库之前取得缓存目录的
[文件锁](../../internal/uploadcache/lock.go)，持有到进程退出。
`-check` 只检查 schema，不取得这把锁，也不执行写入对账。

## 锁文件生命周期

- 锁文件为 `<upload_cache.dir>/zonevaultd.lock`，互斥由 `flock` 保证，文件里的 PID 只供报错。
- 进程退出由内核释放锁；保持原 inode，不删除锁文件。[缓存对账](../../internal/uploadcache/uploadcache.go)
  也必须跳过它。删掉正在持有的锁文件会让新实例在另一 inode 上重新加锁，破坏互斥。
- 锁文件存在不代表锁被持有。遇到冲突立即停止启动尝试，不能删文件或停止用户实例。
- 不同缓存目录共用同一数据库不受此锁保护；部署时仍须避免这种并发使用。
- 停止自己启动的验证实例使用 `kill -TERM`；非交互 shell 后台进程可能忽略 SIGINT。

## 选择理由与回归要点

PID 文件加排他创建会留下崩溃残留并遇到 PID 复用；数据库命名锁有更宽的互斥范围，但连接
丢失时会释放。当前选择与共享资源同目录的 `flock`，不扩大到跨缓存目录的分布式互斥。

修改时核对锁冲突先于连库、崩溃后可再次取得锁、释放后文件仍在、对账不删锁文件。
可定位[锁测试](../../internal/uploadcache/lock_test.go)、[启动顺序测试](../../cmd/zonevaultd/lock_test.go)
和 `TestReconcileKeepsInstanceLockFile`。

[返回工程约束](README.md)
