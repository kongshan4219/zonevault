//go:build zvperf

package database

import "database/sql"

// PerformanceStats 仅供测试构建读取连接池累计统计，不执行 SQL。
func (db *DB) PerformanceStats() map[string]sql.DBStats {
	r := map[string]sql.DBStats{"read": db.read.Stats()}
	if db.write != nil {
		r["write"] = db.write.Stats()
	}
	return r
}
