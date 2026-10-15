//go:build zvperf

package perfbaseline

import (
	"zonevault/internal/database"
	"zonevault/internal/perftrace"
)

func localTrace(path string) (func() error, error) { return perftrace.Open(path) }
func localStats(db *database.DB) map[string]any {
	return map[string]any{"pools": db.PerformanceStats(), "sql": perftrace.Snapshot()}
}
