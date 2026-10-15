//go:build !zvperf

package main

import (
	"zonevault/internal/config"
	"zonevault/internal/database"
	"zonevault/internal/devices"
	"zonevault/internal/uploadcache"
	"zonevault/internal/zonewrite"
)

func validatePerformanceConfiguration(*config.Config) error { return nil }

// startPerformance 在正式构建中不读取环境变量、不创建文件或后台协程。
func startPerformance(*config.Config, *database.DB, *devices.Service, *uploadcache.Service, *zonewrite.Service) (func(), error) {
	return func() {}, nil
}
