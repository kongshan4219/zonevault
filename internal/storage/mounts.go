package storage

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

// mountEntry 是 /proc/mounts 里的一行,只取这个包用得到的三个字段。
type mountEntry struct {
	Source string
	Target string
	FSType string
}

// parseProcMounts 解析 /proc/mounts。这个文件的字段用空白分隔,路径里的
// 空格/制表符/反斜杠按 fstab(5) 的规则转义成 \040/\011/\134 八进制序列,
// 读出来之后要按同样的规则还原,否则挂载点路径带空格时会被错误截断。
func parseProcMounts(path string) ([]mountEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var entries []mountEntry
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 {
			continue
		}
		entries = append(entries, mountEntry{
			Source: unescapeMountField(fields[0]),
			Target: unescapeMountField(fields[1]),
			FSType: fields[2],
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

// unescapeMountField 还原 \040(空格)/\011(制表符)/\134(反斜杠)这三种
// fstab(5) 规定的八进制转义。分隔字段的空白已经被 strings.Fields 处理过,
// 这里只处理字段内容自己携带的这三个特殊字符。
func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// findMount 在 /proc/mounts 里查找源设备正好是 devicePath 的那一行
// (3.3 节:"按设备正着查 /proc/mounts",不存在需要反向核实挂载点是否
// 匹配的场景——那是本切片没有的字段,见该节说明)。有多行匹配时取第一行。
func (s *Scanner) findMount(devicePath string) (mountEntry, bool) {
	entries, err := parseProcMounts(s.procMountsPath())
	if err != nil {
		return mountEntry{}, false
	}
	for _, e := range entries {
		if e.Source == devicePath {
			return e, true
		}
	}
	return mountEntry{}, false
}

// findMountPoint 是 findMount 的便利包装,只给 Probe 需要展示的挂载点用。
func (s *Scanner) findMountPoint(devicePath string) *string {
	m, ok := s.findMount(devicePath)
	if !ok {
		return nil
	}
	target := m.Target
	return &target
}
