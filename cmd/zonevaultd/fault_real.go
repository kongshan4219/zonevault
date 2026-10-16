//go:build zvfault && zvreal

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"zonevault/internal/config"
	"zonevault/internal/devices"
	"zonevault/internal/faultprobe"
	"zonevault/internal/realfault"
	"zonevault/internal/storage"
)

// configureFault 的真盘版本必须显式双标签构建；保留真实扫描器，只接受固定授权盘的独立 fixture。
func configureFault(cfg *config.Config) error {
	root := os.Getenv("ZV_FAULT_ROOT")
	if _, err := realfault.Validate(root); err != nil {
		return err
	}
	if cfg.SQLite.Path != filepath.Join(root, "metadata.db") || cfg.UploadCache.Dir != filepath.Join(root, "upload-cache") || !strings.HasPrefix(cfg.ListenAddr, "127.0.0.1:") || cfg.S3.ListenAddr != "" || cfg.UploadCache.MaxBytes > 512*1024*1024 {
		return errors.New("real fault build requires isolated database/cache and loopback HTTP")
	}
	var fds []*os.File
	for _, key := range []string{"ZV_FAULT_NOTIFY_FD", "ZV_FAULT_GATE_FD"} {
		n, err := strconv.Atoi(os.Getenv(key))
		if err != nil || n < 3 {
			return errors.New("real fault mode requires parent pipes")
		}
		f := os.NewFile(uintptr(n), key)
		i, err := f.Stat()
		if err != nil || i.Mode()&os.ModeNamedPipe == 0 {
			return errors.New("real fault descriptors must be pipes")
		}
		fds = append(fds, f)
	}
	return faultprobe.OpenBarriersOnly(root, fds[0], fds[1])
}

func startFault(dev *devices.Service) {
	dev.Storage = &storage.Scanner{RunCommand: func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("format commands disabled in real fault verification")
	}}
}
