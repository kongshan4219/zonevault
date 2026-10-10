package devices

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// IdentityIDs 返回持久化身份集合，包括已取消登记的行。GC用它验证历史
// 内容归属，不能用仅包含当前登记设备的列表替代，也不探测真实设备。
func (s *Service) IdentityIDs(ctx context.Context) (map[uuid.UUID]struct{}, error) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, err
	}
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf("SELECT id FROM `%s`", cfg.devicesTable))
	if err != nil {
		return nil, fmt.Errorf("devices: list identities: %w", err)
	}
	defer rows.Close()
	ids := make(map[uuid.UUID]struct{})
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("devices: scan identity: %w", err)
		}
		ids[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("devices: iterate identities: %w", err)
	}
	return ids, nil
}
