package realfault

import "testing"

// TestRejectsNonDedicatedRoots 确认普通配置、模拟目录或规范化逃逸都不能进入真盘入口。
func TestRejectsNonDedicatedRoots(t *testing.T) {
	for _, root := range []string{"", "/", "/srv/cache", "/srv/cache/zonevault-sqlite-tests/zvtest-fault-example", "/srv/cache/zonevault-sqlite-tests/zvtest-real-fault-example/../other"} {
		if _, err := Validate(root); err == nil {
			t.Errorf("accepted %q", root)
		}
	}
}
