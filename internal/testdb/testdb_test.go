package testdb

import (
	"os"
	"path/filepath"
	"testing"

	"zonevault/internal/instancelock"
)

func TestCleanerSkipsActiveAndUnownedDirectories(t *testing.T) {
	root := t.TempDir()
	owned := filepath.Join(root, "zvtest-owned")
	unknown := filepath.Join(root, "zvtest-unknown")
	for _, dir := range []string{owned, unknown} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(owned, "fixture.owner"), []byte(ownerMarker), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := instancelock.Acquire(filepath.Join(owned, "fixture.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if count, err := CleanStale(root); err != nil || count != 0 {
		t.Fatalf("active cleanup: %d %v", count, err)
	}
	lock.Release()
	if count, err := CleanStale(root); err != nil || count != 1 {
		t.Fatalf("stale cleanup: %d %v", count, err)
	}
	if _, err := os.Stat(unknown); err != nil {
		t.Fatal("unowned directory was removed")
	}
}
