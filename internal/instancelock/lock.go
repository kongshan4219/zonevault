// instancelock 包提供持有到进程退出的文件锁，锁文件不删除。
package instancelock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ErrInstanceLocked 表示指定路径的单实例锁正被另一个进程持有。
var ErrInstanceLocked = errors.New("another zonevaultd instance is running")

// InstanceLock 是已经拿到的单实例锁。用的是 flock(2):锁跟着打开的文件走,进程
// 以任何方式退出(包括 kill -9、崩溃)内核都会自动释放,不会留下要人工清理的
// 陈旧锁。os.OpenFile 默认带 O_CLOEXEC,mkzonefs 等子进程不会继承这把锁。
type InstanceLock struct {
	f *os.File
}

// Acquire 打开指定锁文件，以非阻塞方式加独占锁。
// 锁被别的进程占着时立即返回包装了 ErrInstanceLocked 的错误,错误信息里带上持有
// 者写进文件的 pid。父目录不存在时按 0700 权限创建。
func Acquire(path string) (*InstanceLock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("instancelock: create lock directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("instancelock: open instance lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder := readLockHolder(f)
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %s is held by pid %s", ErrInstanceLocked, path, holder)
		}
		return nil, fmt.Errorf("instancelock: lock %s: %w", path, err)
	}
	// pid 只用来在别人抢锁失败时提示是谁占着,不参与互斥判断;写失败不影响已经
	// 拿到的锁。
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return &InstanceLock{f: f}, nil
}

// Release 释放锁并关闭文件,重复调用是空操作。锁文件本身保留不删:删掉它会让之后
// 的进程在一个新 inode 上加锁,和仍然持有旧 inode 的进程互不排斥。
func (l *InstanceLock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	// 关闭唯一的文件描述符即释放 flock。
	err := l.f.Close()
	l.f = nil
	return err
}

func readLockHolder(f *os.File) string {
	buf := make([]byte, 32)
	n, _ := f.ReadAt(buf, 0)
	if pid := strings.TrimSpace(string(buf[:n])); pid != "" {
		return pid
	}
	return "unknown"
}
