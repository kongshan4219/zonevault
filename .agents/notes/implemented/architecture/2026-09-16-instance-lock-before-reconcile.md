# Agent Note: 单实例锁必须早于启动对账

Status: implemented

关联：[切片 47](../../../../docs/slices/47-single-instance-lock.md) §1–§3。
依据：原决定与本次补录均为 2026-09-16；实现提交 `8288e45`，验收和验证记录见原切片。

## Problem

服务启动对账会清理分段上传及 pending 内容。第二个实例在端口绑定失败之前已经可能修改共享
状态，因此“监听端口已占用”不能作为启动互斥。这个约束会影响后续所有启动流程调整。

## Decision

[启动入口](../../../../cmd/zonevaultd/main.go) 在读取配置之后、连接数据库之前取得
[缓存目录的文件锁](../../../../internal/uploadcache/lock.go)，持有到进程退出。
`flock` 管互斥，文件中的 PID 只用于报错。锁文件保持原 inode，释放时不删除；
[缓存对账](../../../../internal/uploadcache/uploadcache.go) 同样跳过该文件。

当前部署边界见 [DEPLOYMENT.md](../../../../docs/DEPLOYMENT.md) §2.4；完整方案比较留在
原切片 §1。这里提炼的是启动顺序与锁文件生命周期这两个跨模块约束。

## Alternatives considered

- **依靠端口冲突。** 无需独立互斥代码，但冲突出现时启动对账已经执行，无法防止共享状态被改。
- **PID 文件与排他创建。** 实现直观，但进程崩溃留下文件，清理还需处理 PID 复用；原切片选择
  进程退出后由内核释放的 `flock`。
- **数据库命名锁。** 可覆盖不同缓存目录共用一个数据库的情况；连接丢失时锁会释放，且用户已
  选定缓存目录文件锁。这个更宽的互斥范围未在切片 47 实现。

## Consequences

同一缓存目录的第二个服务实例在连接数据库之前退出；不同缓存目录共用数据库仍不受此锁保护。
锁文件存在不等于锁被占用，遇到冲突不得靠删文件“解锁”。真实环境操作仍遵守根契约 §6。

验证依据为 [锁测试](../../../../internal/uploadcache/lock_test.go)、
[启动顺序测试](../../../../cmd/zonevaultd/lock_test.go) 和缓存对账测试中的
`TestReconcileKeepsInstanceLockFile`（[源码](../../../../internal/uploadcache/uploadcache_test.go)）。
原切片记录了对账跳过条件的变更测试；本次仅核对代码和文档，未重新运行测试或启动实例。
