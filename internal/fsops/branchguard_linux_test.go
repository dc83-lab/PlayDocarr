//go:build linux

package fsops

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// fakePool makes every folder look like a mergerfs pool and answers the
// allpaths xattr from member, recording each read.
type xattrRead struct{ path, attr string }

func fakePool(t *testing.T, fstype string, member func(path string) ([]byte, error)) *[]xattrRead {
	t.Helper()
	var reads []xattrRead
	oldType, oldX := mountTypeOf, getxattr
	mountTypeOf = func(string) (string, error) { return fstype, nil }
	getxattr = func(path, attr string) ([]byte, error) {
		reads = append(reads, xattrRead{path, attr})
		return member(path)
	}
	t.Cleanup(func() { mountTypeOf, getxattr = oldType, oldX })
	return &reads
}

// onDisk answers as if every name sat on /mnt/diskN at the same relative
// path, for each N given.
func onDisk(disks ...string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		var out []string
		for _, d := range disks {
			out = append(out, "/mnt/"+d+"/lib/"+filepath.Base(path))
		}
		return []byte(strings.Join(out, "\x00") + "\x00"), nil
	}
}

func TestUnlinkSecondNameAsksMergerfsForBothNames(t *testing.T) {
	reads := fakePool(t, "fuse.mergerfs", onDisk("disk1"))
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, ".b")
	write(t, a, "copy")
	if err := LinkNoReplace(a, b); err != nil {
		t.Fatal(err)
	}
	if err := UnlinkSecondName(a, b); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(a); !os.IsNotExist(err) {
		t.Fatalf("%s should be gone", a)
	}
	want := []xattrRead{{a, "user.mergerfs.allpaths"}, {b, "user.mergerfs.allpaths"}}
	if len(*reads) != 2 || (*reads)[0] != want[0] || (*reads)[1] != want[1] {
		t.Fatalf("xattr reads %v, want %v", *reads, want)
	}
}

func TestUnlinkSecondNameRefusedByBranchGuard(t *testing.T) {
	cases := map[string]func(string) ([]byte, error){
		"two member disks": onDisk("disk1", "disk2"),
		"no xattr":         func(string) ([]byte, error) { return nil, syscall.ENODATA },
		"xattrs off":       func(string) ([]byte, error) { return nil, syscall.ENOTSUP },
		"pair on two members": func(p string) ([]byte, error) {
			if filepath.Base(p) == "a" {
				return onDisk("disk1")(p)
			}
			return onDisk("disk2")(p)
		},
	}
	for name, member := range cases {
		t.Run(name, func(t *testing.T) {
			fakePool(t, "fuse.mergerfs", member)
			d := t.TempDir()
			a, b := filepath.Join(d, "a"), filepath.Join(d, ".b")
			write(t, a, "copy")
			if err := LinkNoReplace(a, b); err != nil {
				t.Fatal(err)
			}
			if err := UnlinkSecondName(a, b); !errors.Is(err, ErrBranches) {
				t.Fatalf("want ErrBranches, got %v", err)
			}
			if readString(a) != "copy" || readString(b) != "copy" {
				t.Fatal("a name was removed")
			}
		})
	}
}

// The guard runs before the last check of the names: a file that takes the
// visible name while the guard reads is seen by that check, and stays.
func TestUnlinkSecondNameChecksAfterTheBranchGuard(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, ".b")
	swapped := false
	fakePool(t, "fuse.mergerfs", func(p string) ([]byte, error) {
		if p == a && !swapped {
			swapped = true
			if err := os.Remove(a); err != nil {
				t.Fatal(err)
			}
			write(t, a, "someone else's")
		}
		return onDisk("disk1")(p)
	})
	write(t, a, "copy")
	if err := LinkNoReplace(a, b); err != nil {
		t.Fatal(err)
	}
	if err := UnlinkSecondName(a, b); !errors.Is(err, ErrNotSecondName) {
		t.Fatalf("want ErrNotSecondName, got %v", err)
	}
	if !swapped || readString(a) != "someone else's" || readString(b) != "copy" {
		t.Fatal("the file that took the name was removed")
	}
}

func TestUnlinkSecondNameUnknownMountIsRefused(t *testing.T) {
	old := mountTypeOf
	mountTypeOf = func(string) (string, error) { return "", errors.New("no mount table") }
	t.Cleanup(func() { mountTypeOf = old })
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, ".b")
	write(t, a, "copy")
	if err := LinkNoReplace(a, b); err != nil {
		t.Fatal(err)
	}
	if err := UnlinkSecondName(a, b); !errors.Is(err, ErrBranches) || readString(a) != "copy" {
		t.Fatalf("want ErrBranches and nothing removed, got %v", err)
	}
}

func TestUncountableUnionAsksNothing(t *testing.T) {
	reads := fakePool(t, "fuse.shfs", onDisk("disk1", "disk2"))
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, ".b")
	write(t, a, "copy")
	if err := LinkNoReplace(a, b); err != nil {
		t.Fatal(err)
	}
	if err := UnlinkSecondName(a, b); err != nil {
		t.Fatal(err)
	}
	if len(*reads) != 0 {
		t.Fatalf("asked %v on an uncountable union", *reads)
	}
}

func TestUnlinkOwnedNameReadsXattrThroughTheFolderDescriptor(t *testing.T) {
	reads := fakePool(t, "fuse.mergerfs", onDisk("disk1"))
	o := newOwned(t, "copy data")
	if _, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, ""); err != nil {
		t.Fatal(err)
	}
	if len(*reads) != 1 || (*reads)[0].attr != "user.mergerfs.allpaths" ||
		!strings.HasPrefix((*reads)[0].path, "/proc/self/fd/") || !strings.HasSuffix((*reads)[0].path, "/"+o.base) {
		t.Fatalf("xattr reads %v", *reads)
	}
}

func TestUnlinkOwnedNameRefusedByBranchGuard(t *testing.T) {
	fakePool(t, "fuse.mergerfs", onDisk("disk1", "disk2"))
	o := newOwned(t, "copy data")
	syncs := countSyncs(t, nil)
	if _, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, ""); !errors.Is(err, ErrBranches) {
		t.Fatalf("want ErrBranches, got %v", err)
	}
	if readString(o.path) != "copy data" || *syncs != 0 {
		t.Fatal("the name was removed")
	}
}

// The guard runs before the late identity re-check: a file that takes the
// name while the guard reads is seen by that re-check, and stays.
func TestUnlinkOwnedNameRechecksAfterTheBranchGuard(t *testing.T) {
	var o ownedFixture
	swapped := false
	fakePool(t, "fuse.mergerfs", func(p string) ([]byte, error) {
		if !swapped {
			// Another file, same bytes, takes the name; it is created before
			// the old one goes, so it cannot reuse the old inode number.
			swapped = true
			other := filepath.Join(o.dir, "other")
			write(t, other, "copy data")
			if err := os.Rename(other, o.path); err != nil {
				t.Fatal(err)
			}
		}
		return onDisk("disk1")(p)
	})
	o = newOwned(t, "copy data")
	if _, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, ""); !errors.Is(err, ErrMismatch) {
		t.Fatalf("want ErrMismatch, got %v", err)
	}
	if !swapped || readString(o.path) != "copy data" {
		t.Fatal("the file that took the name was removed")
	}
}

// The kept name is re-checked after the guard too: a kept name that stops
// being the same file while the guard reads refuses, and nothing is removed.
func TestUnlinkOwnedNameRechecksTheKeptNameAfterTheBranchGuard(t *testing.T) {
	keep := ".film.dpd-partial.mkv"
	var o ownedFixture
	swapped := false
	fakePool(t, "fuse.mergerfs", func(p string) ([]byte, error) {
		if !swapped {
			// Another file, same bytes, takes the kept name.
			swapped = true
			other := filepath.Join(o.dir, "other")
			write(t, other, "copy data")
			if err := os.Rename(other, filepath.Join(o.dir, keep)); err != nil {
				t.Fatal(err)
			}
		}
		return onDisk("disk1")(p)
	})
	o = newOwned(t, "copy data")
	if err := LinkNoReplace(o.path, filepath.Join(o.dir, keep)); err != nil {
		t.Fatal(err)
	}
	if _, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, keep); !errors.Is(err, ErrMismatch) {
		t.Fatalf("want ErrMismatch, got %v", err)
	}
	if !swapped || readString(o.path) != "copy data" {
		t.Fatal("the name was removed")
	}
}

func TestUnlinkOwnedNameKeptNameOnAnotherMember(t *testing.T) {
	keep := ".film.dpd-partial.mkv"
	fakePool(t, "fuse.mergerfs", func(p string) ([]byte, error) {
		if strings.HasSuffix(p, keep) {
			return onDisk("disk2")(p)
		}
		return onDisk("disk1")(p)
	})
	o := newOwned(t, "copy data")
	if err := LinkNoReplace(o.path, filepath.Join(o.dir, keep)); err != nil {
		t.Fatal(err)
	}
	if _, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, keep); !errors.Is(err, ErrBranches) {
		t.Fatalf("want ErrBranches, got %v", err)
	}
	if readString(o.path) != "copy data" {
		t.Fatal("the name was removed")
	}
}

// The real lookups on the test's own filesystem: a plain folder passes the
// guard without an xattr read, its mount is found, and lgetxattr reports a
// missing attribute as an error.
func TestBranchGuardOnTheRealFilesystem(t *testing.T) {
	d := t.TempDir()
	kind, fstype, err := MountKind(d)
	if err != nil || fstype == "" {
		t.Fatalf("mount kind of %s: %v %q %v", d, kind, fstype, err)
	}
	// Twice: the second answer may come from the cache.
	if k2, t2, err := MountKind(d); err != nil || k2 != kind || t2 != fstype {
		t.Fatalf("second lookup: %v %q %v", k2, t2, err)
	}
	p := filepath.Join(d, "f")
	write(t, p, "x")
	if kind != UnionMergerfs {
		if err := CheckUnlinkBranches(p); err != nil {
			t.Fatalf("plain %s refused: %v", fstype, err)
		}
	}
	if _, err := lgetxattr(p, "user.mergerfs.allpaths"); err == nil {
		t.Fatal("a missing xattr must be an error")
	}
	if id, ok := statxMountID(d); ok {
		f, err := os.Open("/proc/self/mountinfo")
		if err != nil {
			t.Fatal(err)
		}
		es, err := ParseMountinfo(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		e, found := MountByID(es, int(id))
		if !found || e.FSType != fstype {
			t.Fatalf("statx mount id %d: %+v %v, want type %s", id, e, found, fstype)
		}
	}
}

func TestLgetxattrGrowsTheBuffer(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	write(t, p, "x")
	val := strings.Repeat("v", 6000) // more than the first 4 KiB buffer
	if err := syscall.Setxattr(p, "user.dpd.test", []byte(val), 0); err != nil {
		t.Skipf("no user xattrs here: %v", err)
	}
	got, err := lgetxattr(p, "user.dpd.test")
	if err != nil || string(got) != val {
		t.Fatalf("got %d bytes, %v", len(got), err)
	}
}

// MemberLinks reads the link count on each member disk the pool names and
// returns the highest; with no pool answer, or no member readable, it errors.
func TestMemberLinksReadsTheMemberDisks(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.mkv"), filepath.Join(dir, "b.mkv")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(b, filepath.Join(dir, "b-seed.mkv")); err != nil {
		t.Fatal(err)
	}
	fakePool(t, "fuse.mergerfs", func(string) ([]byte, error) {
		return []byte(a + "\x00" + b + "\x00" + filepath.Join(dir, "gone.mkv") + "\x00"), nil
	})
	if n, err := MemberLinks("/pool/lib/f.mkv"); err != nil || n != 2 {
		t.Fatalf("got %d, %v; want 2", n, err)
	}
	fakePool(t, "fuse.mergerfs", func(string) ([]byte, error) {
		return []byte(filepath.Join(dir, "gone.mkv") + "\x00"), nil
	})
	if _, err := MemberLinks("/pool/lib/f.mkv"); err == nil {
		t.Fatal("no member could be read, yet a count came back")
	}
	fakePool(t, "ext4", func(string) ([]byte, error) { return nil, syscall.ENODATA })
	if _, err := MemberLinks("/lib/f.mkv"); !errors.Is(err, syscall.ENODATA) {
		t.Fatalf("off a pool: %v", err)
	}
}
