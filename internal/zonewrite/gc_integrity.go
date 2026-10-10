package zonewrite

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// ErrGCUnsafeIdentity 表示存活引用的账本或设备身份缺失，无法证明物理
// 归属；必须人工核对，不能猜测WWID映射，也不能继续清账或Reset。
var ErrGCUnsafeIdentity = errors.New("zonewrite: live content identity cannot be established")

// ErrGCIntegrityCheckFailed 表示校验本身失败；同样不允许继续GC。
var ErrGCIntegrityCheckFailed = errors.New("zonewrite: content identity check failed")

// checkGCIdentityIntegrity 在任何清账、迁移、Reset之前检查全库存活引用，
// 不能按本次所选设备过滤：旧版删除的身份可能正对应当前物理设备。
// 执行调用者持有contentReads独占锁→mu，新增账本不会穿过校验窗口；
// 只读候选也检查，但执行仍独立重查，不能信任候选请求的旧结论。
func (cfg *resolved) checkGCIdentityIntegrity(ctx context.Context) error {
	identities, err := cfg.devices.IdentityIDs(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrGCIntegrityCheckFailed, err)
	}
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf("SELECT id, device_id FROM `%s`", cfg.zoneContentsTable))
	if err != nil {
		return fmt.Errorf("%w: query content identities: %w", ErrGCIntegrityCheckFailed, err)
	}
	defer rows.Close()
	contents := make(map[uuid.UUID]uuid.UUID)
	for rows.Next() {
		var content, device uuid.UUID
		if err := rows.Scan(&content, &device); err != nil {
			return fmt.Errorf("%w: scan content identity: %w", ErrGCIntegrityCheckFailed, err)
		}
		contents[content] = device
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%w: iterate content identities: %w", ErrGCIntegrityCheckFailed, err)
	}
	// 最后取引用快照，包含活动文件、回收站及跨用户去重引用；不依赖status过滤。
	for content := range cfg.files.ContentIDsInUse() {
		device, known := contents[content]
		if !known {
			return fmt.Errorf("%w: content %s has no ledger", ErrGCUnsafeIdentity, content)
		}
		if _, known := identities[device]; !known {
			return fmt.Errorf("%w: content %s references missing device %s", ErrGCUnsafeIdentity, content, device)
		}
	}
	return nil
}
