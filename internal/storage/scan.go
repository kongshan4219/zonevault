package storage

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// BlockDeviceType 是宽松扫描判定出的设备类型
// (docs/slices/06-device-discovery.md §1 决策 4)。
type BlockDeviceType string

const (
	TypeHMSMR   BlockDeviceType = "hm-smr"
	TypeNVMe    BlockDeviceType = "nvme"
	TypeSATA    BlockDeviceType = "sata"
	TypeOther   BlockDeviceType = "other"
	TypeUnknown BlockDeviceType = "unknown"
)

// ScanItem 是宽松扫描(GET .../devices/scan)得到的一行,对应 3.4 节。
// DeviceID 只供调用方(internal/devices)按 3.4 节"registered 按 deviceId
// 而不是 devicePath 比对得出"这条规则去查已登记表,scan 接口的 JSON 响应
// 本身不下发这个字段。
type ScanItem struct {
	DevicePath    string
	Type          BlockDeviceType
	Model         string
	CapacityBytes uint64
	DeviceID      string
}

// listCandidates 列出 /sys/class/block 下"非分区整盘"的设备名,已排序。
// §1 决策 4:跳过 loop/ram/zram/dm-/md 前缀和带 partition 文件的条目(分区)。
// 目录本身列不出来时返回 nil,不返回错误——调用方(Scan)据此呈现空态,而
// 不是整体报错(§4 GET .../devices/scan 的约定)。
func (s *Scanner) listCandidates() []string {
	entries, err := os.ReadDir(s.sysBlockRoot())
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if isSkippedName(name) {
			continue
		}
		if isPartitionEntry(filepath.Join(s.sysBlockRoot(), name)) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func isPartitionEntry(entryDir string) bool {
	_, err := os.Stat(filepath.Join(entryDir, "partition"))
	return err == nil
}

// Scan 实现 §1 决策 4/3.4 节的宽松扫描:遍历一次 /sys/class/block,任一项
// 读失败只让那一行对应字段降级(型号读不到就是空字符串,容量读不到就是 0,
// 类型读不到就是 unknown),绝不中断整体扫描,不返回 error——这是
// GET .../devices/scan"目录列不出来也返回 200 { items: [] }"这条约定在
// Go 层的直接体现。
func (s *Scanner) Scan() []ScanItem {
	names := s.listCandidates()
	items := make([]ScanItem, 0, len(names))
	for _, name := range names {
		items = append(items, s.scanOne(name, filepath.Join(s.sysBlockRoot(), name)))
	}
	return items
}

func (s *Scanner) scanOne(name, entryDir string) ScanItem {
	zoned, zonedErr := readSysAttr(filepath.Join(entryDir, "queue", "zoned"))
	typ := classifyType(name, zoned, zonedErr)

	var capacity uint64
	if sectors, err := readSysUint(filepath.Join(entryDir, "size")); err == nil {
		capacity = sectors * 512
	}

	model, _ := readSysAttr(filepath.Join(entryDir, "device", "model"))
	deviceID := s.resolveDeviceID(name, entryDir)

	return ScanItem{
		DevicePath:    "/dev/" + name,
		Type:          typ,
		Model:         model,
		CapacityBytes: capacity,
		DeviceID:      deviceID,
	}
}

// classifyType 判定 §1 决策 4 的五个类型值之一。queue/zoned == "host-managed"
// 优先于总线判断;读取失败或不是 host-managed 时按设备名前缀退回
// nvme/sata/other——这是 sysfs 一定存在的信息(目录名本身),不属于"读失败"的
// 范畴,所以这里不再退到更悲观的 unknown。unknown 保留给理论上确实什么都
// 判断不出来的极端情况(目前的分类规则总能落到某个具体分支,不会主动产出
// unknown,常量仍然导出以保持类型集合和 §4 接口文档一致)。
func classifyType(name, zoned string, zonedErr error) BlockDeviceType {
	if zonedErr == nil && zoned == "host-managed" {
		return TypeHMSMR
	}
	switch {
	case strings.HasPrefix(name, "nvme"):
		return TypeNVMe
	case strings.HasPrefix(name, "sd"):
		return TypeSATA
	default:
		return TypeOther
	}
}
