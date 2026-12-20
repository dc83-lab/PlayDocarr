//go:build linux

package fsops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pinned(t *testing.T, dir string) *PinnedDir {
	t.Helper()
	id, err := IdentifyDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := PinDir(dir, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func TestPinnedDirFollowsRenamedFolder(t *testing.T) {
	top := t.TempDir()
	dir, moved := filepath.Join(top, "films"), filepath.Join(top, "moved")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := pinned(t, dir)
	if err := p.Recheck(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, p.Path("a"), "one")
	write(t, p.Path("b"), "two")
	if err := Exchange(p.Path("a"), p.Path("b")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(moved, "a")); err != nil || string(b) != "two" {
		t.Fatalf("%q %v", b, err)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Fatal("a name landed in the folder that took the path")
	}
	if err := SyncDir(p.Path(".")); err != nil {
		t.Fatal(err)
	}
	if err := p.Recheck(); !errors.Is(err, ErrMismatch) {
		t.Fatalf("the path leads to another folder now: %v", err)
	}
}

func TestPinnedDirNamesNothingElse(t *testing.T) {
	p := pinned(t, t.TempDir())
	for _, base := range []string{"", "..", "../x", "a/b", "/etc"} {
		if _, err := os.Lstat(p.Path(base)); !os.IsNotExist(err) {
			t.Errorf("Path(%q) = %s reaches something: %v", base, p.Path(base), err)
		}
	}
	if err := errors.Join(p.Close(), p.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Path(".")); !os.IsNotExist(err) {
		t.Fatalf("a closed pin still names a folder: %v", err)
	}
	if p.Recheck() == nil {
		t.Fatal("a closed pin passed its check")
	}
}

func TestPinDirRefusesOtherFolder(t *testing.T) {
	top := t.TempDir()
	dir, other, link := filepath.Join(top, "films"), filepath.Join(top, "other"), filepath.Join(top, "link")
	for _, d := range []string{dir, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	id, err := IdentifyDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{other, link, filepath.Join(top, "absent")} {
		p, err := PinDir(d, id)
		var m *MismatchError
		if !errors.As(err, &m) || !errors.Is(err, ErrMismatch) || p != nil || m.Absent != (d != other && d != link) {
			t.Errorf("%s: %v", d, err)
		}
	}
}

func TestOwnHandlesUnderFindsOpenFile(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "a.mkv")
	write(t, path, "film")
	write(t, path+"2", "another film")
	other, err := os.Open(path + "2")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if got := OwnHandlesUnder(path); len(got) != 0 {
		t.Fatal(got)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := OwnHandlesUnder(path); len(got) != 1 {
		t.Fatal(got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := OwnHandlesUnder(path); len(got) != 1 {
		t.Fatalf("a removed file still held open: %v", got)
	}
	f.Close()
	if got := OwnHandlesUnder(path); len(got) != 0 {
		t.Fatal(got)
	}
}

// The exported functions over the real descriptor reads, with only mergerfs's
// own answers, the tokens and the mount table scripted.
func TestMemberReadsWithRealDescriptors(t *testing.T) {
	r := newMemberRig(t)
	o := r.ops()
	oldMount, oldX, oldFd := mountOf, getxattr, getxattrFd
	mountOf, getxattr = o.mountOf, o.getAttr
	getxattrFd = func(int, string) ([]byte, error) { return []byte(strings.Repeat("t", tokenBytes)), nil }
	t.Cleanup(func() { mountOf, getxattr, getxattrFd = oldMount, oldX, oldFd })
	r.attrs["cache.attr"], r.attrs["cache.entry"] = "0", "0"

	ctx := context.Background()
	got, err := ResolveMember(ctx, r.pool, time.Millisecond)
	if err != nil || got.Path != r.member {
		t.Fatalf("%+v %v", got, err)
	}
	if h := append(OwnHandlesUnder(r.pool), OwnHandlesUnder(r.member)...); len(h) != 0 {
		t.Fatalf("left open: %v", h)
	}
	if err := PoolGuard(r.pool, r.member); err != nil {
		t.Fatal(err)
	}
	want := got.Member
	if want.FullHash, err = HashOwned(ctx, r.member, want); err != nil {
		t.Fatal(err)
	}
	if ok, why := PoolShows(ctx, r.pool, r.member, want); !ok {
		t.Fatal(why)
	}
	r.put(t, r.pool, strings.ToUpper(rigBytes))
	if ok, _ := PoolShows(ctx, r.pool, r.member, want); ok {
		t.Fatal("old bytes passed under a new token")
	}

	// A symlink at the pool name is never followed.
	r.put(t, r.pool, rigBytes)
	if err := os.Rename(r.pool, r.pool+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.pool+".real", r.pool); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveMember(ctx, r.pool, 0); !errors.Is(err, ErrMemberUnresolved) || !strings.Contains(err.Error(), "symlink") {
		t.Fatal(err)
	}
}
