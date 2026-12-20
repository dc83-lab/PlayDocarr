package analysis

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestScratchIsCreatedPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data", "scratch")
	if err := PrepareScratch(dir, nil); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		t.Fatalf("%v %v", fi, err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("scratch must be private to the service: %v", fi.Mode().Perm())
	}
}

func TestScratchLeftoversAreRemovedAndNothingElse(t *testing.T) {
	dir := t.TempDir()
	keep := []string{"notes.txt", "dpd-x.rpu.bin.keep", "other.rpu.bin"}
	gone := []string{"dpd-0123abcd.rpu.bin", "dpd-ffff.rpu.bin"}
	for _, n := range append(append([]string{}, keep...), gone...) {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A directory that matches the pattern is not ours to remove.
	sub := filepath.Join(dir, "dpd-dir.rpu.bin")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := PrepareScratch(dir, nil); err != nil {
		t.Fatal(err)
	}
	for _, n := range gone {
		if _, err := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Fatalf("%s survived", n)
		}
	}
	for _, n := range append(keep, "dpd-dir.rpu.bin") {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Fatalf("%s was removed: %v", n, err)
		}
	}
}

func TestScratchInsideALibraryRootIsRefusedBeforeAnythingIsCreated(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "library")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{root, filepath.Join(root, "a", "scratch")} {
		if err := PrepareScratch(dir, []string{root}); err == nil {
			t.Fatalf("%s: accepted inside a library root", dir)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "a")); !os.IsNotExist(err) {
		t.Fatal("a refused scratch directory was created inside the library")
	}

	// Reached through a symlink that points into the library.
	link := filepath.Join(base, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if err := PrepareScratch(filepath.Join(link, "scratch"), []string{root}); err == nil {
		t.Fatal("accepted a scratch directory reached through a symlink into the library")
	}
	if _, err := os.Stat(filepath.Join(root, "scratch")); !os.IsNotExist(err) {
		t.Fatal("created inside the library through a symlink")
	}
	// A library root reached through a symlink is caught too.
	if err := PrepareScratch(filepath.Join(root, "s"), []string{link}); err == nil {
		t.Fatal("accepted a scratch directory inside a symlinked root")
	}
	// Beside the library is fine.
	if err := PrepareScratch(filepath.Join(base, "library-scratch"), []string{root}); err != nil {
		t.Fatalf("a sibling whose name shares a prefix is not inside: %v", err)
	}
}

func TestScratchMustBeADirectory(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	os.WriteFile(f, []byte("x"), 0o600)
	if err := PrepareScratch(f, nil); err == nil {
		t.Fatal("a file accepted as scratch directory")
	}
	if err := PrepareScratch("", nil); err == nil {
		t.Fatal("an empty scratch path accepted")
	}
}
