package fsops

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSyncDir(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "a"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LinkNoReplace(filepath.Join(d, "a"), filepath.Join(d, "b")); err != nil {
		t.Fatal(err)
	}
	if err := SyncDir(d); err != nil {
		t.Fatalf("sync of a real directory: %v", err)
	}
	if err := SyncDir(filepath.Join(d, "missing")); err == nil {
		t.Fatal("a missing directory must be an error")
	}
}
