//go:build zvfault && !zvreal

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"zonevault/internal/config"
	"zonevault/internal/devices"
	"zonevault/internal/faultprobe"
	"zonevault/internal/storage"
)

// faultRoot 拒绝生产配置、软链接和真实设备；本轮故障构建仅允许普通文件模拟 zone。
func faultRoot(cfg *config.Config) (string, error) {
	root := os.Getenv("ZV_FAULT_ROOT")
	if root == "" {
		return "", nil
	}
	bad := errors.New("fault mode requires a canonical dedicated synthetic fixture")
	// ENOSPC 专项把单独的有界文件系统挂在固定子目录，另一端仍在正常文件系统。
	dbPathOK := cfg.SQLite.Path == filepath.Join(root, "metadata.db") || cfg.SQLite.Path == filepath.Join(root, "sqlite", "metadata.db")
	cachePathOK := cfg.UploadCache.Dir == filepath.Join(root, "upload-cache") || cfg.UploadCache.Dir == filepath.Join(root, "cachefs", "upload-cache")
	if filepath.Dir(root) != "/srv/cache/zonevault-sqlite-tests" || !strings.HasPrefix(filepath.Base(root), "zvtest-fault-") || !dbPathOK || !cachePathOK || !faultLoopback(cfg.ListenAddr) || (cfg.S3.ListenAddr != "" && (!faultLoopback(cfg.S3.ListenAddr) || cfg.S3.ListenAddr == cfg.ListenAddr)) {
		return "", bad
	}
	b, err := os.ReadFile(filepath.Join(root, "fixture.owner"))
	if err != nil || string(b) != "zonevault-sqlite-fixture-v1\n" {
		return "", bad
	}
	for _, sub := range []string{"", "sys", "zones", "zones/seq", "mounts", "upload-cache"} {
		p := filepath.Join(root, sub)
		canonical, err := filepath.EvalSymlinks(p)
		if err != nil || canonical != p {
			return "", bad
		}
	}
	for _, p := range []string{filepath.Dir(cfg.SQLite.Path), cfg.UploadCache.Dir} {
		canonical, err := filepath.EvalSymlinks(p)
		if err != nil || canonical != p {
			return "", bad
		}
	}
	if i, err := os.Lstat(cfg.SQLite.Path); err == nil && (!i.Mode().IsRegular() || i.Mode()&os.ModeSymlink != 0) {
		return "", bad
	} else if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	b, err = os.ReadFile(filepath.Join(root, "mounts"))
	if err != nil || strings.TrimSpace(string(b)) != "/dev/zvfault "+filepath.Join(root, "zones")+" zonefs rw 0 0" {
		return "", bad
	}
	// 递归拒绝设备文件及软链接，防止合成扫描器间接指向授权外路径。
	for _, sub := range []string{"sys", "zones"} {
		err := filepath.Walk(filepath.Join(root, sub), func(_ string, i os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if !i.IsDir() && !i.Mode().IsRegular() {
				return bad
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	return root, nil
}

// faultLoopback 只允许模拟实例在本机非零端口监听，S3 multipart 复用已有协议入口。
func faultLoopback(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	n, e := strconv.Atoi(port)
	return err == nil && e == nil && host == "127.0.0.1" && n > 0 && n <= 65535
}

func configureFault(cfg *config.Config) error {
	root, err := faultRoot(cfg)
	if err != nil || root == "" {
		return err
	}
	var fds []*os.File
	for _, key := range []string{"ZV_FAULT_NOTIFY_FD", "ZV_FAULT_GATE_FD"} {
		n, err := strconv.Atoi(os.Getenv(key))
		if err != nil || n < 3 {
			return errors.New("fault mode requires parent pipes")
		}
		f := os.NewFile(uintptr(n), key)
		i, err := f.Stat()
		if err != nil || i.Mode()&os.ModeNamedPipe == 0 {
			return errors.New("fault descriptors must be pipes")
		}
		fds = append(fds, f)
	}
	return faultprobe.Open(root, fds[0], fds[1])
}

func startFault(dev *devices.Service) {
	root := os.Getenv("ZV_FAULT_ROOT")
	if root == "" {
		return
	}
	dev.Storage = &storage.Scanner{SysBlockRoot: filepath.Join(root, "sys"), ProcMountsPath: filepath.Join(root, "mounts"), RunCommand: func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("device commands disabled in fault fixture")
	}}
}
