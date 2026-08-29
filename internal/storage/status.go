package storage

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Status 是 3.3 节定义的设备整体状态六值,每次请求实时计算,不是存储字段。
type Status string

const (
	StatusMissing     Status = "missing"      // deviceId 在 /sys/class/block 下重新定位不到任何设备节点
	StatusUnmounted   Status = "unmounted"    // 定位到了,但没有出现在 /proc/mounts 里
	StatusNotZonefs   Status = "not-zonefs"   // 挂载了,但文件系统不是 zonefs
	StatusBadLayout   Status = "bad-layout"   // 是 zonefs,但 seq/cnv 布局不对
	StatusNotWritable Status = "not-writable" // 布局正常,但 seq/ 下没有可写的文件
	StatusOK          Status = "ok"           // 以上全部通过
)

// naDetail 是"上一项未通过,不适用"这一档校验项的固定文案(3.3 节:级联
// 依赖的下游检查显示"不适用",不是"也失败了一次")。
const naDetail = "上一项未通过，暂无法判断"

// CheckItem 是校验清单的一项。OK 为 nil 表示"不适用"(对应原型的"—"图标),
// 这时 Detail 固定是 naDetail。
type CheckItem struct {
	OK     *bool
	Detail string
}

func naCheck() CheckItem { return CheckItem{Detail: naDetail} }

func boolCheck(ok bool, detail string) CheckItem {
	v := ok
	return CheckItem{OK: &v, Detail: detail}
}

// Checks 是详情页的四项校验清单(3.3 节:从原型的五项精简为四项,去掉了
// "挂载来源匹配"——本切片的探测流程从来都是按设备正着查 /proc/mounts,不
// 存在方向不一致的可能)。
type Checks struct {
	Mounted  CheckItem
	Zonefs   CheckItem
	Layout   CheckItem
	Writable CheckItem
}

// DeviceStatusResult 是 CheckDeviceStatus 的完整结果。DevicePath 在
// Status == StatusMissing 时就是调用方传入的 lastKnownPath 原样返回(设备
// 找不到,只能展示登记时的旧值);其它状态下是重新定位到的当前路径——调用方
// (internal/devices)直接把这个值当作要展示给用户的 devicePath,不再退回
// 数据库里存的登记时路径(3.2 节"设备找不到时用作兜底展示":找得到时就不是
// 兜底,应该展示真实当前路径,比如设备因为插拔顺序变化换了盘符)。
type DeviceStatusResult struct {
	Status     Status
	DevicePath string
	MountPoint *string
	Checks     Checks
}

// CheckDeviceStatus 实现 3.3 节的六值状态推导:先按 deviceID 重新定位设备
// 节点(0 级检查,不通过直接是 missing,四项校验清单全部"不适用"),再逐级
// 判定挂载、文件系统类型、zonefs 布局、写入权限,任一级不通过就停止,后面
// 的检查显示"不适用"而不是又失败一次。
func (s *Scanner) CheckDeviceStatus(deviceID, lastKnownPath string) DeviceStatusResult {
	name, _, found := s.locateByDeviceID(deviceID)
	if !found {
		return DeviceStatusResult{
			Status:     StatusMissing,
			DevicePath: lastKnownPath,
			Checks:     Checks{Mounted: naCheck(), Zonefs: naCheck(), Layout: naCheck(), Writable: naCheck()},
		}
	}
	devicePath := "/dev/" + name

	mount, mounted := s.findMount(devicePath)
	if !mounted {
		return DeviceStatusResult{
			Status:     StatusUnmounted,
			DevicePath: devicePath,
			Checks: Checks{
				Mounted:  boolCheck(false, "当前未挂载（/proc/mounts 中找不到这个设备）"),
				Zonefs:   naCheck(),
				Layout:   naCheck(),
				Writable: naCheck(),
			},
		}
	}
	mountPoint := mount.Target
	mountedCheck := boolCheck(true, "已挂载于 "+mount.Target)

	if mount.FSType != "zonefs" {
		return DeviceStatusResult{
			Status:     StatusNotZonefs,
			DevicePath: devicePath,
			MountPoint: &mountPoint,
			Checks: Checks{
				Mounted:  mountedCheck,
				Zonefs:   boolCheck(false, "检测到 "+mount.FSType+"，不是 zonefs"),
				Layout:   naCheck(),
				Writable: naCheck(),
			},
		}
	}
	zonefsCheck := boolCheck(true, "文件系统为 zonefs")

	layoutOK, layoutDetail := checkZonefsLayout(mount.Target)
	if !layoutOK {
		return DeviceStatusResult{
			Status:     StatusBadLayout,
			DevicePath: devicePath,
			MountPoint: &mountPoint,
			Checks: Checks{
				Mounted:  mountedCheck,
				Zonefs:   zonefsCheck,
				Layout:   boolCheck(false, layoutDetail),
				Writable: naCheck(),
			},
		}
	}
	layoutCheck := boolCheck(true, layoutDetail)

	writableOK, writableDetail := checkSeqWritable(mount.Target)
	status := StatusOK
	if !writableOK {
		status = StatusNotWritable
	}
	return DeviceStatusResult{
		Status:     status,
		DevicePath: devicePath,
		MountPoint: &mountPoint,
		Checks: Checks{
			Mounted:  mountedCheck,
			Zonefs:   zonefsCheck,
			Layout:   layoutCheck,
			Writable: boolCheck(writableOK, writableDetail),
		},
	}
}

// locateByDeviceID 重新扫描候选设备,找出 resolveDeviceID 结果等于
// deviceID 的那一个(3.3 节 0 级检查)。
func (s *Scanner) locateByDeviceID(deviceID string) (name, entryDir string, found bool) {
	for _, n := range s.listCandidates() {
		dir := filepath.Join(s.sysBlockRoot(), n)
		if s.resolveDeviceID(n, dir) == deviceID {
			return n, dir, true
		}
	}
	return "", "", false
}

// checkZonefsLayout 实现 3.3 节第 3 级检查:<mount>/seq 必须存在且是目录;
// <mount>/cnv 是可选的(zonefs 在全部 conventional zone 都被文件系统元数据
// 占用时会省略这个目录,见 §2 节说明),但如果存在就必须是目录。
func checkZonefsLayout(mountPoint string) (ok bool, detail string) {
	seqPath := filepath.Join(mountPoint, "seq")
	info, err := os.Stat(seqPath)
	if err != nil {
		return false, "seq/ 目录不存在"
	}
	if !info.IsDir() {
		return false, "seq/ 存在但不是目录"
	}
	cnvInfo, err := os.Stat(filepath.Join(mountPoint, "cnv"))
	if err != nil {
		return true, "seq/ 目录正常，cnv/ 未出现（预期，全部 conventional zone 已被 zonefs 元数据占用）"
	}
	if !cnvInfo.IsDir() {
		return false, "cnv/ 存在但不是目录"
	}
	return true, "seq/ 目录正常，cnv/ 目录正常"
}

// checkSeqWritable 实现 3.3 节第 4 级检查:seq/ 下至少有一个服务运行身份
// 可写的常规文件。必须用 access(2) 语义而不是 open——用 os.OpenFile 打开
// 一个 sequential zone 文件会触发隐式 Open Zone,消耗设备有限的
// max_open_zones 预算,所以这里固定用
// golang.org/x/sys/unix.Faccessat(AT_FDCWD, path, W_OK, AT_EACCESS)。
// 不排除 zone 0(3.3 节:那是另一个项目的业务规则,ZoneVault 目前没有任何
// zone 分配逻辑,不该照搬)。
func checkSeqWritable(mountPoint string) (ok bool, detail string) {
	seqPath := filepath.Join(mountPoint, "seq")
	entries, err := os.ReadDir(seqPath)
	if err != nil {
		return false, "无法读取 seq/ 目录"
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		full := filepath.Join(seqPath, e.Name())
		if unix.Faccessat(unix.AT_FDCWD, full, unix.W_OK, unix.AT_EACCESS) == nil {
			return true, "seq/ 下至少一个 zone 文件对当前服务身份可写"
		}
	}
	return false, "seq/ 下没有任何服务运行身份可写的文件"
}
