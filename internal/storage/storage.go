// storage 包是这个仓库里第一段直接读操作系统的代码
// (docs/slices/06-device-discovery.md §1/§3):不执行任何外部命令(没有
// os/exec),只解析 /sys/class/block 和 /proc/mounts 这两个全局可读的伪文件
// 系统,以及用 access(2) 语义(而不是 open)检查 zonefs sequential zone
// 文件的写权限——用 os.OpenFile 做这件事会触发一次隐式 Open Zone,消耗设备
// 有限的 max_open_zones 预算,所以这里固定用
// golang.org/x/sys/unix.Faccessat。
//
// 这个包分两层:Scan(宽松扫描,任一项读失败就让那一行的字段降级,不中断整体
// 扫描)和 Probe(严格探测单个设备)。哪些字段来自哪个 sysfs 路径、总线差异
// 怎么处理,都是 docs/slices/06-device-discovery.md §1/§3 已确认的技术决策,
// 不在这里重新推导。
package storage

import (
	"os"
	"strconv"
	"strings"
)

const (
	defaultSysBlockRoot   = "/sys/class/block"
	defaultProcMountsPath = "/proc/mounts"
)

// skipNamePrefixes 是扫描时直接跳过的设备名前缀(§1 决策 4 的扫描范围只看
// "非分区整盘"):回环设备、内存盘、zram、device-mapper 和 software RAID
// 都不是这个产品关心的物理存储。
var skipNamePrefixes = []string{"loop", "ram", "zram", "dm-", "md"}

// Scanner 是 internal/storage 的入口。SysBlockRoot 和 ProcMountsPath 默认
// 分别是 /sys/class/block 和 /proc/mounts;测试把它们指向 t.TempDir() 搭建的
// 合成目录树,不碰真实硬件——这个包的测试必须是零真实设备的
// (docs/slices/06-device-discovery.md 第 1 节)。
type Scanner struct {
	SysBlockRoot   string
	ProcMountsPath string
}

func (s *Scanner) sysBlockRoot() string {
	if s.SysBlockRoot != "" {
		return s.SysBlockRoot
	}
	return defaultSysBlockRoot
}

func (s *Scanner) procMountsPath() string {
	if s.ProcMountsPath != "" {
		return s.ProcMountsPath
	}
	return defaultProcMountsPath
}

// readSysAttr 读取一个单行 sysfs 属性文件,去掉首尾空白(sysfs 惯例地在值
// 后面带一个换行符;像 device/model 这类定长 ATA 字段还会带对齐用的尾部
// 空格)。这只是去掉格式噪音,不是 3.1 节明确拒绝的"udevadm 那种 wwn-0x
// 美化转换"——后者是改写内容本身的编码规则,这里没有改写任何字符。
func readSysAttr(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// readSysUint 读取一个 sysfs 整数属性。
func readSysUint(path string) (uint64, error) {
	v, err := readSysAttr(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(v, 10, 64)
}

func isSkippedName(name string) bool {
	for _, p := range skipNamePrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
