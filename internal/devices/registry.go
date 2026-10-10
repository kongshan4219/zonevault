package devices

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/idgen"
	"zonevault/internal/storage"
)

// RegisteredDevice 是已登记设备的一行,对应 3.2 节写入的身份字段加上实时
// 计算出的 Status(3.3 节)。DevicePath 展示的是重新探测出的当前路径——3.2
// 节"设备找不到时用作兜底展示"这句话反过来读就是:找得到时不是兜底,展示
// 实时值;只有 Status == missing 时(storage.CheckDeviceStatus 已经处理了
// 这个分支)才落回登记时存进数据库的值。数据库列 device_path 本身仍然只在
// missing 时才会被用到,平时存在的意义只是"设备失联时还能显示点什么"。
type RegisteredDevice struct {
	ID               uuid.UUID
	DeviceID         string
	DevicePath       string
	Serial           *string
	Model            *string
	Vendor           *string
	CapacityBytes    uint64
	ZoneSizeBytes    uint64
	NrZones          uint32
	MaxOpenZones     uint32
	LogicalBlockSize uint32
	RegisteredAt     time.Time
	Status           storage.Status
}

const deviceColumns = "id, device_id, device_path, serial, model, vendor," +
	" capacity_bytes, zone_size_bytes, nr_zones, max_open_zones, logical_block_size, registered_at"

func scanDeviceRow(scan func(dest ...any) error) (RegisteredDevice, error) {
	var (
		d                                       RegisteredDevice
		serial, model, vendor                   sql.NullString
		capacity, zoneSize                      uint64
		nrZones, maxOpenZones, logicalBlockSize uint32
	)
	if err := scan(&d.ID, &d.DeviceID, &d.DevicePath, &serial, &model, &vendor,
		&capacity, &zoneSize, &nrZones, &maxOpenZones, &logicalBlockSize, &d.RegisteredAt); err != nil {
		return RegisteredDevice{}, err
	}
	d.Serial = nullStringPtr(serial)
	d.Model = nullStringPtr(model)
	d.Vendor = nullStringPtr(vendor)
	d.CapacityBytes = capacity
	d.ZoneSizeBytes = zoneSize
	d.NrZones = nrZones
	d.MaxOpenZones = maxOpenZones
	d.LogicalBlockSize = logicalBlockSize
	return d, nil
}

// ListDevices 实现 §4 GET .../devices:登记列表,每一行的 Status 都是本次
// 请求实时判定的结果(3.3 节六值),不来自数据库。
func (s *Service) ListDevices(ctx context.Context) ([]RegisteredDevice, *Error) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT %s FROM `%s` WHERE registered = 1 ORDER BY registered_at ASC, id ASC", deviceColumns, cfg.devicesTable))
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("list devices: %w", err)}
	}
	defer rows.Close()

	items := []RegisteredDevice{}
	for rows.Next() {
		d, err := scanDeviceRow(rows.Scan)
		if err != nil {
			return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("scan device row: %w", err)}
		}
		result := cfg.storage.CheckDeviceStatus(d.DeviceID, d.DevicePath)
		d.Status = result.Status
		d.DevicePath = result.DevicePath
		items = append(items, d)
	}
	if err := rows.Err(); err != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("iterate device rows: %w", err)}
	}
	return items, nil
}

// DeviceDetail 是 GetDevice(GET .../devices/{id})的结果,在 RegisteredDevice
// 基础上追加实时探测得到的挂载点、四项校验清单(§4/3.3 节)和 zonevaultd 自身的
// 运行身份(ServiceUID/ServiceGID,格式化切片新增,取自 storage.ServiceIdentity,
// 是真实值,不是示意值——管理员据此核对或手动复现格式化命令)。
type DeviceDetail struct {
	RegisteredDevice
	MountPoint *string
	Checks     storage.Checks
	ServiceUID int
	ServiceGID int
}

func (cfg *resolved) lookupDevice(ctx context.Context, id uuid.UUID) (RegisteredDevice, *Error) {
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT %s FROM `%s` WHERE id = ? AND registered = 1", deviceColumns, cfg.devicesTable), id[:])
	d, err := scanDeviceRow(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return RegisteredDevice{}, &Error{Code: CodeDeviceNotFound}
	}
	if err != nil {
		return RegisteredDevice{}, &Error{Code: CodeInternal, Err: fmt.Errorf("lookup device %s: %w", id, err)}
	}
	return d, nil
}

// GetDevice 实现 §4 GET .../devices/{id}。
func (s *Service) GetDevice(ctx context.Context, id uuid.UUID) (*DeviceDetail, *Error) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}
	d, aerr := cfg.lookupDevice(ctx, id)
	if aerr != nil {
		return nil, aerr
	}
	result := cfg.storage.CheckDeviceStatus(d.DeviceID, d.DevicePath)
	d.Status = result.Status
	d.DevicePath = result.DevicePath
	uid, gid := storage.ServiceIdentity()
	return &DeviceDetail{RegisteredDevice: d, MountPoint: result.MountPoint, Checks: result.Checks, ServiceUID: uid, ServiceGID: gid}, nil
}

// WritableDevice 是"当前真的可以往里写字节的设备"的最小描述,供
// internal/zonewrite 的写入/GC 流程使用:ID 和 ZoneSizeBytes 来自登记行,
// DevicePath 和 MountPoint 是本次调用现场探测出来的实时值。
//
// 这两个方法存在的理由和 ListDevices/GetDevice 一样——"已登记设备当前处于
// 什么状态、挂在哪"是本包的职责。zonewrite 只说得出 devices.id,说不出
// devices 表有哪些列。
type WritableDevice struct {
	ID            uuid.UUID
	DevicePath    string
	MountPoint    string
	ZoneSizeBytes uint64
}

// ActiveWritable 实时判定"唯一可写设备"(docs/slices/10-zone-write.md §1
// 决策 2/§3.7):系统里必须恰好有一个 status=ok 的已登记设备,零个或多个都
// 返回 ok=false。判定每次现场做,不落库、不加配置项。
//
// ok=false 不是错误——调用方(写入消费、浅/深 GC)据此退避等待或返回
// NO_WRITABLE_DEVICE,不当故障处理。
func (s *Service) ActiveWritable(ctx context.Context) (WritableDevice, bool, *Error) {
	cfg, err := s.resolve()
	if err != nil {
		return WritableDevice{}, false, &Error{Code: CodeInternal, Err: err}
	}

	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id, device_id, device_path, zone_size_bytes FROM `%s` WHERE registered = 1", cfg.devicesTable))
	if err != nil {
		return WritableDevice{}, false, &Error{Code: CodeInternal, Err: fmt.Errorf("list devices: %w", err)}
	}
	type deviceRow struct {
		id                   uuid.UUID
		zoneSizeBytes        uint64
		deviceID, devicePath string
	}
	var all []deviceRow
	for rows.Next() {
		var r deviceRow
		if err := rows.Scan(&r.id, &r.deviceID, &r.devicePath, &r.zoneSizeBytes); err != nil {
			rows.Close()
			return WritableDevice{}, false, &Error{Code: CodeInternal, Err: fmt.Errorf("scan device row: %w", err)}
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return WritableDevice{}, false, &Error{Code: CodeInternal, Err: fmt.Errorf("iterate device rows: %w", err)}
	}
	rows.Close()

	var chosen WritableDevice
	count := 0
	for _, r := range all {
		result := cfg.storage.CheckDeviceStatus(r.deviceID, r.devicePath)
		if result.Status == storage.StatusOK && result.MountPoint != nil {
			count++
			chosen = WritableDevice{
				ID:            r.id,
				DevicePath:    result.DevicePath,
				MountPoint:    *result.MountPoint,
				ZoneSizeBytes: r.zoneSizeBytes,
			}
		}
	}
	if count != 1 {
		return WritableDevice{}, false, nil
	}
	return chosen, true, nil
}

// MountPointOf 返回某个已登记设备(按 devices.id)当前的挂载点。ok=false
// 表示这个设备定位不到或状态不是 ok(取消登记、卸载、布局/权限异常都算),
// 和 ActiveWritable 一样不是错误——调用方据此把内容映射成"当前不可访问"。
func (s *Service) MountPointOf(ctx context.Context, id uuid.UUID) (mountPoint string, ok bool, aerr *Error) {
	cfg, err := s.resolve()
	if err != nil {
		return "", false, &Error{Code: CodeInternal, Err: err}
	}
	var deviceID, devicePath string
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT device_id, device_path FROM `%s` WHERE id = ? AND registered = 1", cfg.devicesTable), id[:])
	if err := row.Scan(&deviceID, &devicePath); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, &Error{Code: CodeInternal, Err: fmt.Errorf("lookup device %s: %w", id, err)}
	}
	result := cfg.storage.CheckDeviceStatus(deviceID, devicePath)
	if result.Status != storage.StatusOK || result.MountPoint == nil {
		return "", false, nil
	}
	return *result.MountPoint, true, nil
}

// RegisterParams 是 RegisterDevice 的请求参数(§4 POST .../devices)。
type RegisterParams struct {
	DevicePath string
	DeviceID   string
}

// RegisterDevice 实现 §4 POST .../devices 和 3.6 节的登记流程:按
// devicePath 重新探测 → 校验 host-managed → 校验能取到 deviceId → 核对
// 这次探测到的 deviceId 是否等于请求携带的值(防止扫描/探测之后设备被换过)
// → 按 deviceId 查重(交给数据库唯一键做最终裁决)→ 写入。
func (s *Service) RegisterDevice(ctx context.Context, p RegisterParams) (*RegisteredDevice, *Error) {
	devicePath := strings.TrimSpace(p.DevicePath)
	requestedDeviceID := strings.TrimSpace(p.DeviceID)
	if devicePath == "" || requestedDeviceID == "" {
		return nil, &Error{Code: CodeInvalidRequest}
	}

	cfg, err := s.resolve()
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}

	probe, serr := cfg.storage.Probe(devicePath)
	if serr != nil {
		if errors.Is(serr, storage.ErrDeviceNotFound) {
			return nil, &Error{Code: CodeDeviceNotFound}
		}
		return nil, &Error{Code: CodeInternal, Err: serr}
	}
	if probe.Type != storage.TypeHMSMR {
		return nil, &Error{Code: CodeNotHostManaged}
	}
	if probe.DeviceID == "" {
		return nil, &Error{Code: CodeDeviceIDUnavailable}
	}
	if probe.DeviceID != requestedDeviceID {
		return nil, &Error{Code: CodeDeviceIdentityMismatch}
	}

	tx, err := cfg.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}
	defer tx.Rollback()
	now := cfg.now()
	id := idgen.New()
	err = tx.QueryRowContext(ctx, fmt.Sprintf(
		"INSERT INTO `%s` (id, device_id, device_path, serial, model, vendor,"+
			" capacity_bytes, zone_size_bytes, nr_zones, max_open_zones, logical_block_size, registered_at)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"+
			" ON CONFLICT(device_id) DO UPDATE SET registered=1, device_path=excluded.device_path,"+
			" serial=excluded.serial, model=excluded.model, vendor=excluded.vendor,"+
			" capacity_bytes=excluded.capacity_bytes, zone_size_bytes=excluded.zone_size_bytes,"+
			" nr_zones=excluded.nr_zones, max_open_zones=excluded.max_open_zones,"+
			" logical_block_size=excluded.logical_block_size, registered_at=excluded.registered_at"+
			" WHERE registered=0 RETURNING id", cfg.devicesTable),
		id[:], probe.DeviceID, devicePath, nullString(probe.Serial), nullString(probe.Model), nullString(probe.Vendor),
		probe.CapacityBytes, probe.ZoneSizeBytes, probe.NrZones, probe.MaxOpenZones, probe.LogicalBlockSize, now).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isDuplicateKeyErr(err) {
			return nil, &Error{Code: CodeDeviceAlreadyRegistered}
		}
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("insert device: %w", err)}
	}

	if err := tx.Commit(); err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}
	status := cfg.storage.CheckDeviceStatus(probe.DeviceID, devicePath).Status
	return &RegisteredDevice{
		ID:               id,
		DeviceID:         probe.DeviceID,
		DevicePath:       devicePath,
		Serial:           nonEmptyPtr(probe.Serial),
		Model:            nonEmptyPtr(probe.Model),
		Vendor:           nonEmptyPtr(probe.Vendor),
		CapacityBytes:    probe.CapacityBytes,
		ZoneSizeBytes:    probe.ZoneSizeBytes,
		NrZones:          probe.NrZones,
		MaxOpenZones:     probe.MaxOpenZones,
		LogicalBlockSize: probe.LogicalBlockSize,
		RegisteredAt:     now,
		Status:           status,
	}, nil
}

func nonEmptyPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// UnregisterDevice 隐藏登记并停止新内容定位，保留 UUID 与硬件身份关联。
// 已经开始的写入仍能安全关联此身份；同一硬件重新登记后恢复可读。
func (s *Service) UnregisterDevice(ctx context.Context, id uuid.UUID) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	res, err := cfg.db.ExecContext(ctx, fmt.Sprintf("UPDATE `%s` SET registered = 0 WHERE id = ? AND registered = 1", cfg.devicesTable), id[:])
	if err != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("unregister device: %w", err)}
	}
	return checkRowsAffected(res)
}

// FormatDeviceParams 是切片 07 格式化接口的业务参数。客户端只提供卷标;
// devicePath、uid、gid 和权限全部由服务端实时确定。
type FormatDeviceParams struct {
	ID    uuid.UUID
	Label string
}

// FormatDevice 实现 docs/slices/07-device-format.md §4.2 的固定顺序:先查登记
// 记录,再校验卷标,随后按 deviceId 重新定位并判定当前状态,确认 mkzonefs 在
// PATH 上,最后才执行格式化。任何前置步骤失败都不会调用命令执行器。
func (s *Service) FormatDevice(ctx context.Context, p FormatDeviceParams) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	d, devErr := cfg.lookupDevice(ctx, p.ID)
	if devErr != nil {
		return devErr
	}

	label := strings.TrimSpace(p.Label)
	if label == "" || len([]rune(label)) > 32 {
		return &Error{Code: CodeInvalidRequest}
	}

	status := cfg.storage.CheckDeviceStatus(d.DeviceID, d.DevicePath)
	if status.Status == storage.StatusMissing {
		return &Error{
			Code:    CodeDeviceNotEligibleForFormat,
			Message: "设备当前无法定位，可能已被拔出",
		}
	}
	if status.Status != storage.StatusUnmounted {
		return &Error{
			Code:    CodeDeviceNotEligibleForFormat,
			Message: "设备当前已挂载，无法格式化",
		}
	}

	if err := cfg.storage.CheckMkzonefs(); err != nil {
		return &Error{Code: CodeMkzonefsNotFound, Err: err}
	}
	stderr, err := cfg.storage.FormatDevice(ctx, status.DevicePath, label)
	if err != nil {
		return &Error{Code: CodeFormatFailed, Message: stderr, Err: err}
	}
	return nil
}
