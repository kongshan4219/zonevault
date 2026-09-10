// scheduler.go 实现 docs/slices/37-s3-scheduled-sync.md §1.4/§5.3 的后台
// 定时同步协程:固定周期扫描 schedule_enabled=1 的目标,到期就调用 Run,
// 失败时通过 internal/messages 插入一条 sync_failure 消息。和
// internal/zonewrite 的后台消费协程同一种"go xxx.Run(ctx, interval)"启动
// 方式(cmd/zonevaultd/main.go)。
package s3sync

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// RunScheduler 阻塞运行直到 ctx 被取消,每隔 scanInterval 扫描一次开启了
// 定时同步的目标。scanInterval 是扫描周期(§5.3 确认的 60 秒),不是任何一个
// 目标自己的同步间隔。
func (s *Service) RunScheduler(ctx context.Context, scanInterval time.Duration) {
	ticker := time.NewTicker(scanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.scanOnce(ctx)
		}
	}
}

// scanOnce 是一轮扫描,配置错误或查询失败时安静跳过这一轮,下一轮再试——
// 不能让后台协程的一次性错误变成整个进程的阻断。
func (s *Service) scanOnce(ctx context.Context) {
	cfg, err := s.resolve()
	if err != nil {
		return
	}
	targets, err := s.listScheduleEnabled(ctx, cfg)
	if err != nil {
		return
	}
	now := cfg.now().UTC()
	for _, t := range targets {
		if !isDue(t, now) {
			continue
		}
		s.runScheduledOnce(ctx, t)
	}
}

// listScheduleEnabled 查所有 schedule_enabled=1 的目标,跨全部用户(和
// List() 按 ownerID 过滤不同——这是系统级后台扫描)。
func (s *Service) listScheduleEnabled(ctx context.Context, cfg *resolved) ([]Target, error) {
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT %s FROM `%s` WHERE schedule_enabled = 1", targetColumns, cfg.targetsTable))
	if err != nil {
		return nil, fmt.Errorf("list schedule-enabled targets: %w", err)
	}
	defer rows.Close()
	var out []Target
	for rows.Next() {
		t, serr := scanTargetRow(rows)
		if serr != nil {
			return nil, fmt.Errorf("scan schedule-enabled target: %w", serr)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// isDue 判断一个已开启定时同步的目标现在是否到期(§3.2):从未同步过就
// 立刻到期(不需要等满一个 interval);否则按 lastSyncAt+interval 计算,
// 不管上一次是手动触发还是定时触发,也不管上一次是否有失败项——统一按
// lastSyncAt 重新计时,避免对持续失败的目标无限高频重试。
func isDue(t Target, now time.Time) bool {
	if t.LastSyncAt == nil {
		return true
	}
	return now.Sub(*t.LastSyncAt) >= time.Duration(t.ScheduleIntervalMinutes)*time.Minute
}

// runScheduledOnce 触发一次定时同步。撞上已经在跑的(手动或上一轮定时)
// 直接跳过,不算失败、不通知;其它失败(连接/认证/桶不存在等)或结果里有
// 失败条目,都推一条 sync_failure 消息。成功(即使有冲突,冲突不算失败)
// 不产生任何通知,和手动触发成功后只是刷新列表页是同一个"安静成功"的
// 既有习惯。
func (s *Service) runScheduledOnce(ctx context.Context, t Target) {
	result, serr := s.Run(ctx, t.OwnerID, t.ID)
	if serr != nil {
		if serr.Code == CodeSyncAlreadyRunning {
			return
		}
		s.notifyScheduleFailure(ctx, t)
		return
	}
	if len(result.Failed) > 0 {
		s.notifyScheduleFailure(ctx, t)
	}
}

// notifyScheduleFailure 最佳努力插入一条失败消息,插入失败本身不升级成
// 新的阻断(和 internal/messages.Service.RecordFailure 现有调用方对错误的
// 处理方式一致)。
func (s *Service) notifyScheduleFailure(ctx context.Context, t Target) {
	if s.Messages == nil {
		return
	}
	bucketName := s.lookupBucketName(ctx, t.OwnerID, t.BucketID)
	if bucketName == "" {
		bucketName = t.BucketID.String()
	}
	detail := bucketName + " ↔ " + t.RemoteBucket
	_ = s.Messages.RecordSyncFailure(ctx, t.OwnerID, detail)
}

// lookupBucketName 和 resolveBucketRoot(run.go)同一个"没有 GetBucketByID,
// 复用 ListBuckets 过滤"的理由,只是这里只要 Name。
func (s *Service) lookupBucketName(ctx context.Context, ownerID, bucketID uuid.UUID) string {
	if s.S3 == nil {
		return ""
	}
	buckets, err := s.S3.ListBuckets(ctx, ownerID)
	if err != nil {
		return ""
	}
	for _, b := range buckets {
		if b.ID == bucketID {
			return b.Name
		}
	}
	return ""
}
