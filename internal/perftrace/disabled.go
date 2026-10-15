//go:build !zvperf

// perftrace 提供显式测试构建的本地观测；普通构建没有输出和计时开销。
package perftrace

const Enabled = false

func Now() int64                                   { return 0 }
func SQL(string, int64, error)                     {}
func Event(string, string, string, uint64, string) {}
