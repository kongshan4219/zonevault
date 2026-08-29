package storage

import "testing"

func TestParseProcMountsUnescapesOctalSequences(t *testing.T) {
	path := writeMounts(t, `/dev/sda /mnt/smr/sda zonefs rw,noatime,errors=remount-ro 0 0
/dev/sdc /mnt/my\040drive ext4 rw 0 0
tmpfs /tmp tmpfs rw 0 0
`)
	entries, err := parseProcMounts(path)
	if err != nil {
		t.Fatalf("parseProcMounts: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3", len(entries))
	}
	if entries[0].Source != "/dev/sda" || entries[0].Target != "/mnt/smr/sda" || entries[0].FSType != "zonefs" {
		t.Errorf("entries[0] = %+v", entries[0])
	}
	if entries[1].Target != "/mnt/my drive" {
		t.Errorf("entries[1].Target = %q, want unescaped space", entries[1].Target)
	}
}

func TestUnescapeMountFieldHandlesTabAndBackslash(t *testing.T) {
	cases := map[string]string{
		"plain":             "plain",
		`with\040space`:     "with space",
		`with\011tab`:       "with\ttab",
		`with\134backslash`: `with\backslash`,
		`/dev/sda`:          "/dev/sda",
	}
	for in, want := range cases {
		if got := unescapeMountField(in); got != want {
			t.Errorf("unescapeMountField(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFindMountReturnsFalseWhenSourceAbsent(t *testing.T) {
	path := writeMounts(t, "/dev/sdb /mnt/other ext4 rw 0 0\n")
	s := &Scanner{ProcMountsPath: path}
	if _, ok := s.findMount("/dev/sda"); ok {
		t.Error("findMount found a match that should not exist")
	}
}

func TestFindMountPointReturnsNilWhenMountsFileMissing(t *testing.T) {
	s := &Scanner{ProcMountsPath: "/nonexistent/proc/mounts"}
	if mp := s.findMountPoint("/dev/sda"); mp != nil {
		t.Errorf("findMountPoint = %v, want nil", mp)
	}
}
