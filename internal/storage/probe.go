package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ErrDeviceNotFound 是 Probe 在 devicePath 无法解析到某个 /sys/class/block
// 条目时返回的错误(§4 GET .../devices/probe 的 404 DEVICE_NOT_FOUND)。
var ErrDeviceNotFound = errors.New("storage: device not found")

// ProbeResult 是严格探测(GET .../devices/probe)得到的结果,对应 3.5 节。
// DeviceID 为空字符串表示 wwid 和 serial(含 VPD page 0x80 兜底)都取不到——
// 3.1 节"两者都取不到时拒绝登记"的判断依据,由调用方(internal/devices)
// 决定是否算错误,这个包本身不对空 DeviceID 做任何特殊处理。
type ProbeResult struct {
	DevicePath       string
	Type             BlockDeviceType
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
}

// resolveEntryForPath 把 "/dev/<name>" 形式的路径解析成对应的
// /sys/class/block 条目。要求 devicePath 恰好是 "/dev/" 加一个不含斜杠的
// 名字,且这个名字通过和 Scan 相同的候选过滤(不是跳过前缀、不是分区)——
// 探测一个 Scan 本来就不会展示的名字,直接当"找不到"处理是合理的,不需要
// 区分"存在但被过滤"和"完全不存在"两种情况。
func (s *Scanner) resolveEntryForPath(devicePath string) (name, entryDir string, ok bool) {
	const prefix = "/dev/"
	if !strings.HasPrefix(devicePath, prefix) {
		return "", "", false
	}
	name = strings.TrimPrefix(devicePath, prefix)
	if name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	if isSkippedName(name) {
		return "", "", false
	}
	entryDir = filepath.Join(s.sysBlockRoot(), name)
	info, err := os.Stat(entryDir)
	if err != nil || !info.IsDir() {
		return "", "", false
	}
	if isPartitionEntry(entryDir) {
		return "", "", false
	}
	return name, entryDir, true
}

// Probe 实现 §4 GET .../devices/probe 和 3.5 节的严格探测:要求先能定位到
// 设备节点(否则 ErrDeviceNotFound),之后所有字段读取都是尽力而为——
// type != hm-smr 或身份字段取不到都不算错误,只是相应字段留空/为零,由调用方
// (internal/devices)决定这对"登记此设备"按钮意味着什么(3.5 节两条禁用
// 原因)。
func (s *Scanner) Probe(devicePath string) (*ProbeResult, error) {
	name, entryDir, ok := s.resolveEntryForPath(devicePath)
	if !ok {
		return nil, ErrDeviceNotFound
	}

	zoned, zonedErr := readSysAttr(filepath.Join(entryDir, "queue", "zoned"))
	typ := classifyType(name, zoned, zonedErr)
	isHMSMR := typ == TypeHMSMR

	model, _ := readSysAttr(filepath.Join(entryDir, "device", "model"))
	vendor, _ := readSysAttr(filepath.Join(entryDir, "device", "vendor"))
	deviceID := s.resolveDeviceID(name, entryDir)
	serial := s.resolveSerial(entryDir)

	var capacity uint64
	if sectors, err := readSysUint(filepath.Join(entryDir, "size")); err == nil {
		capacity = sectors * 512
	}

	var zoneSize, nrZones, maxOpenZones uint64
	if isHMSMR {
		if sectors, err := readSysUint(filepath.Join(entryDir, "queue", "chunk_sectors")); err == nil {
			zoneSize = sectors * 512
		}
		nrZones, _ = readSysUint(filepath.Join(entryDir, "queue", "nr_zones"))
		maxOpenZones, _ = readSysUint(filepath.Join(entryDir, "queue", "max_open_zones"))
	}
	// logical_block_size 是通用块设备属性,不是"Zone 相关字段"(3.5 节:
	// type != hm-smr 时只有 Zone 相关字段清零),所以不受 isHMSMR 限制。
	logicalBlockSize, _ := readSysUint(filepath.Join(entryDir, "queue", "logical_block_size"))

	mountPoint := s.findMountPoint("/dev/" + name)

	return &ProbeResult{
		DevicePath:       "/dev/" + name,
		Type:             typ,
		DeviceID:         deviceID,
		Serial:           serial,
		Model:            model,
		Vendor:           vendor,
		CapacityBytes:    capacity,
		ZoneSizeBytes:    zoneSize,
		NrZones:          uint32(nrZones),
		MaxOpenZones:     uint32(maxOpenZones),
		LogicalBlockSize: uint32(logicalBlockSize),
		MountPoint:       mountPoint,
	}, nil
}

// resolveDeviceID 实现 3.1 节的取值规则:优先读 wwid(SCSI/ATA 在
// device/wwid,NVMe 在顶层 wwid——两条路径都尝试,顺序不影响正确性,因为
// 同一块设备只会有其中一个),取不到再回退 resolveSerial 的结果。存的是
// sysfs 原始字符串,不做任何"美化"转换(3.1 节:不重新实现 udevadm 的
// wwn-0x... 转换算法)。
func (s *Scanner) resolveDeviceID(name, entryDir string) string {
	if v, err := readSysAttr(filepath.Join(entryDir, "device", "wwid")); err == nil && v != "" {
		return v
	}
	if v, err := readSysAttr(filepath.Join(entryDir, "wwid")); err == nil && v != "" {
		return v
	}
	return s.resolveSerial(entryDir)
}

// resolveSerial 读 device/serial,为空时按 3.1/§1 节已确认的规则解析
// device/vpd_pg80(SCSI VPD page 0x80)兜底。
func (s *Scanner) resolveSerial(entryDir string) string {
	if v, err := readSysAttr(filepath.Join(entryDir, "device", "serial")); err == nil && v != "" {
		return v
	}
	return readVPDSerial(filepath.Join(entryDir, "device", "vpd_pg80"))
}

// readVPDSerial 解析 SCSI VPD page 0x80(Unit Serial Number):4 字节头部
// (byte[1] 必须是 0x80,长度在 byte[2:4]),之后紧跟 ASCII 可打印字符组成的
// 序列号。任何一步不满足就返回空字符串,交给调用方按"取不到"处理,不是
// 这个函数的错误。
func readVPDSerial(path string) string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 4 {
		return ""
	}
	if data[1] != 0x80 {
		return ""
	}
	length := int(data[2])<<8 | int(data[3])
	if length <= 0 || 4+length > len(data) {
		return ""
	}
	raw := data[4 : 4+length]
	for _, b := range raw {
		if b < 0x20 || b > 0x7e {
			return ""
		}
	}
	return strings.TrimSpace(string(raw))
}
