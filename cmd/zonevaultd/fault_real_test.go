//go:build zvfault && zvreal

package main

import (
	"testing"
	"zonevault/internal/config"
)

// TestRealBuildRejectsImplicitConfiguration 确认真盘专用构建不能以普通配置或模拟入口启动。
func TestRealBuildRejectsImplicitConfiguration(t *testing.T) {
	for _, root := range []string{"", "/srv/cache/zonevault-sqlite-tests/zvtest-fault-example"} {
		t.Setenv("ZV_FAULT_ROOT", root)
		if err := configureFault(&config.Config{}); err == nil {
			t.Fatalf("accepted %q", root)
		}
	}
}
