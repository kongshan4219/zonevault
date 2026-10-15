//go:build !zvperf

package perfbaseline

import "zonevault/internal/database"

func localTrace(string) (func() error, error) { return func() error { return nil }, nil }
func localStats(*database.DB) map[string]any {
	return map[string]any{"instrumentation": "unavailable: build the runner with -tags zvperf"}
}
