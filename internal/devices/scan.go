package devices

import (
	"context"
	"errors"
	"strings"

	"zonevault/internal/storage"
)

// ScanResultItem 是 ScanDevices(GET .../devices/scan)返回的一行,对应
// docs/slices/06-device-discovery.md §4/3.4 节。
type ScanResultItem struct {
	DevicePath    string
	Type          storage.BlockDeviceType
	Model         string
	CapacityBytes uint64
	Registered    bool
}

// ScanDevices 实现 §4 GET .../devices/scan:宽松扫描,不落库,永不返回错误
// (Scanner.Scan 本身已经把"目录列不出来"降级成空结果——3.4 节的约定一路
// 传导到这里)。registered 按 3.4 节"按 deviceId 而不是 devicePath 比对"
// 计算,deviceId 读失败(空字符串)时直接判 false。
func (s *Service) ScanDevices(ctx context.Context) ([]ScanResultItem, *Error) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}
	raw := cfg.storage.Scan()
	items := make([]ScanResultItem, 0, len(raw))
	for _, it := range raw {
		registered, aerr := cfg.isRegistered(ctx, it.DeviceID)
		if aerr != nil {
			return nil, aerr
		}
		items = append(items, ScanResultItem{
			DevicePath:    it.DevicePath,
			Type:          it.Type,
			Model:         it.Model,
			CapacityBytes: it.CapacityBytes,
			Registered:    registered,
		})
	}
	return items, nil
}

// ProbeResult 是 ProbeDevice(GET .../devices/probe)返回的结果,对应 3.5 节。
type ProbeResult struct {
	DevicePath       string
	Type             storage.BlockDeviceType
	DeviceID         string
	Serial           string
	Model            string
	Vendor           string
	CapacityBytes    uint64
	ZoneSizeBytes    uint64
	NrZones          uint32
	MaxOpenZones     uint32
	LogicalBlockSize uint32
	MountPoint       *string
	Registered       bool
}

// ProbeDevice 实现 §4 GET .../devices/probe:严格探测单个路径,不落库。
// type != hm-smr 或身份字段取不到都不算错误(3.5/§4 节),这里原样透传给
// HTTP 层,由它决定"登记此设备"按钮的禁用文案。
func (s *Service) ProbeDevice(ctx context.Context, devicePath string) (*ProbeResult, *Error) {
	devicePath = strings.TrimSpace(devicePath)
	if devicePath == "" {
		return nil, &Error{Code: CodeInvalidRequest}
	}
	cfg, err := s.resolve()
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: err}
	}
	res, serr := cfg.storage.Probe(devicePath)
	if serr != nil {
		if errors.Is(serr, storage.ErrDeviceNotFound) {
			return nil, &Error{Code: CodeDeviceNotFound}
		}
		return nil, &Error{Code: CodeInternal, Err: serr}
	}
	registered, aerr := cfg.isRegistered(ctx, res.DeviceID)
	if aerr != nil {
		return nil, aerr
	}
	return &ProbeResult{
		DevicePath:       res.DevicePath,
		Type:             res.Type,
		DeviceID:         res.DeviceID,
		Serial:           res.Serial,
		Model:            res.Model,
		Vendor:           res.Vendor,
		CapacityBytes:    res.CapacityBytes,
		ZoneSizeBytes:    res.ZoneSizeBytes,
		NrZones:          res.NrZones,
		MaxOpenZones:     res.MaxOpenZones,
		LogicalBlockSize: res.LogicalBlockSize,
		MountPoint:       res.MountPoint,
		Registered:       registered,
	}, nil
}
