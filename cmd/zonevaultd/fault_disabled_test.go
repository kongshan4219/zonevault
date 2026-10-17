//go:build !zvfault

package main

import (
	"testing"
	"zonevault/internal/config"
	"zonevault/internal/faultprobe"
)

func TestOrdinaryBuildIgnoresFaultEnvironment(t *testing.T) {
	t.Setenv("ZV_FAULT_ROOT", "/nonexistent/never-read")
	t.Setenv("ZV_FAULT_NOTIFY_FD", "invalid")
	if faultprobe.Enabled {
		t.Fatal("ordinary binary enabled fault probes")
	}
	if err := configureFault(&config.Config{}); err != nil {
		t.Fatal(err)
	}
	if err := faultprobe.Check("zone.reset", nil); err != nil {
		t.Fatal(err)
	}
	faultprobe.Hit("zone.write", nil)
	if err := faultprobe.SQLBoundary("sqlite.commit.return", "INSERT INTO upload_tasks"); err != nil {
		t.Fatal(err)
	}
}
