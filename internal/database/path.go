package database

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"zonevault/internal/instancelock"
)

// CanonicalPath 解析现有父目录的软链接，令不同路径写法共用同一数据库锁。
// 数据库不允许硬链接，防止同一 inode 产生不同 WAL 和锁文件。
func CanonicalPath(path string) (string, error) {
	if strings.TrimSpace(path) == "" || path == ":memory:" {
		return "", errors.New("sqlite.path must name a database file")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := resolvePath(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err == nil {
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("sqlite.path is not a regular file: %s", resolved)
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink != 1 {
			return "", errors.New("sqlite database must not have hard links")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return resolved, nil
}

func resolvePath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// 悬空软链接不能当作不存在的普通路径，避免后续创建落到别处。
	if info, e := os.Lstat(path); e == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("dangling symlink: %s", path)
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	base, err := resolvePath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, filepath.Base(path)), nil
}

// ValidateLocation 防止空库对账把数据库误当作孤儿缓存删除，并拒绝已知不支持的文件系统。
func ValidateLocation(path, cacheDir string) error {
	path, err := CanonicalPath(path)
	if err != nil {
		return err
	}
	cacheDir, err = filepath.Abs(cacheDir)
	if err != nil {
		return err
	}
	cacheDir, err = resolvePath(cacheDir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(cacheDir, path)
	if err != nil {
		return err
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return errors.New("sqlite.path must be outside upload_cache.dir")
	}
	return validateFilesystem(filepath.Dir(path))
}

func validateFilesystem(dir string) error {
	var stat unix.Statfs_t
	for {
		err := unix.Statfs(dir, &stat)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.ENOENT) {
			return err
		}
		dir = filepath.Dir(dir)
	}
	switch uint64(stat.Type) {
	case unix.NFS_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC, 0x5a4f4653:
		return errors.New("sqlite.path must be on a local regular filesystem, not zonefs/NFS/SMB")
	}
	return nil
}

// AcquireInstanceLock 在创建或打开数据库之前取得规范路径对应的锁。
func AcquireInstanceLock(path string) (*instancelock.InstanceLock, error) {
	canonical, err := CanonicalPath(path)
	if err != nil {
		return nil, err
	}
	if err := validateFilesystem(filepath.Dir(canonical)); err != nil {
		return nil, err
	}
	return instancelock.Acquire(canonical + ".lock")
}
