// 本文件保留上传缓存锁的公共入口，互斥实现与数据库锁共用。
package uploadcache

import (
	"path/filepath"

	"zonevault/internal/instancelock"
)

// LockFileName 是对账必须跳过的单实例锁文件。
const LockFileName = "zonevaultd.lock"

// ErrInstanceLocked 表示已有实例占用同一共享资源。
var ErrInstanceLocked = instancelock.ErrInstanceLocked

// InstanceLock 持有到服务退出，释放后保留锁文件。
type InstanceLock = instancelock.InstanceLock

// AcquireInstanceLock 在任何启动对账之前独占上传缓存目录。
func AcquireInstanceLock(dir string) (*InstanceLock, error) {
	return instancelock.Acquire(filepath.Join(dir, LockFileName))
}
