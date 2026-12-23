package fix

import (
	"path/filepath"
	"testing"
)

// DiskOf names one filesystem for two folders on it, with the free space
// FreeBytes reads, and fails for a path that is not there.
func TestDiskOf(t *testing.T) {
	dir := t.TempDir()
	a, err := DiskOf(dir)
	if err != nil || a.Free <= 0 {
		t.Fatalf("%+v, %v", a, err)
	}
	b, err := DiskOf(filepath.Dir(dir))
	if err != nil || b.Dev != a.Dev {
		t.Errorf("the folder above: %+v, %v; want device %d", b, err, a.Dev)
	}
	if _, err := DiskOf(filepath.Join(dir, "gone")); err == nil {
		t.Error("a missing path has a filesystem")
	}
}
