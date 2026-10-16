package perfbaseline

import (
	"fmt"
	"path/filepath"
	"time"
)

// 专项总预算已获用户确认；所有请求、清单与续跑共用上限，续跑不得重置消耗。
const (
	budgetDuration   = 14 * time.Hour
	budgetReadBytes  = 768 * GiB
	budgetWriteBytes = 256 * GiB
)

type budgetCarry struct {
	ManifestSHA256     string        `json:"manifestSHA256"`
	ReservedReadBytes  int64         `json:"reservedReadBytes"`
	ReservedWriteBytes int64         `json:"reservedWriteBytes"`
	ElapsedNS          time.Duration `json:"elapsedNS"`
}

// carryBudget 只接受已经结束的运行，累加时间与保守预扣字节，重跑不能重置专项总预算。
func carryBudget(dir string) (budgetCarry, error) {
	var v struct {
		Status             string      `json:"status"`
		StartedUTC         time.Time   `json:"startedUTC"`
		FinishedUTC        time.Time   `json:"finishedUTC"`
		ReservedReadBytes  int64       `json:"reservedReadBytes"`
		ReservedWriteBytes int64       `json:"reservedWriteBytes"`
		CarriedBudget      budgetCarry `json:"carriedBudget"`
	}
	p := filepath.Join(dir, "manifest.json")
	if e := decodeJSON(p, &v); e != nil {
		return budgetCarry{}, e
	}
	if v.StartedUTC.IsZero() || v.FinishedUTC.IsZero() || v.FinishedUTC.Before(v.StartedUTC) || v.Status == "preflight" || v.Status == "blocked" {
		return budgetCarry{}, fmt.Errorf("budget source is unfinished or has no workload execution")
	}
	used := v.CarriedBudget.ElapsedNS + v.FinishedUTC.Sub(v.StartedUTC)
	if v.CarriedBudget.ElapsedNS < 0 || used <= 0 || used >= budgetDuration || v.ReservedReadBytes < v.CarriedBudget.ReservedReadBytes || v.ReservedReadBytes < 0 || v.ReservedReadBytes >= budgetReadBytes || v.ReservedWriteBytes < v.CarriedBudget.ReservedWriteBytes || v.ReservedWriteBytes < 0 || v.ReservedWriteBytes >= budgetWriteBytes {
		return budgetCarry{}, fmt.Errorf("invalid or exhausted carried budget")
	}
	return budgetCarry{shaFile(p), v.ReservedReadBytes, v.ReservedWriteBytes, used}, nil
}
