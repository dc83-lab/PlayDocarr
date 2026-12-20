package fsops

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
)

var journaledCopy = Identity{Device: 2049, Inode: 77, Size: 4 << 20, MTimeNanos: 1_700_000_000_123_456_789, Links: 2, SampleHash: "abc"}

func plainFS(string) (UnionKind, string, error) { return UnionNone, "ext4", nil }

func readAs(id Identity, err error) func(string) (Identity, error) {
	return func(string) (Identity, error) { return id, err }
}

func TestRebindDrift(t *testing.T) {
	devOnly, inoOnly, both := journaledCopy, journaledCopy, journaledCopy
	devOnly.Device = 2065
	inoOnly.Inode = 91
	both.Device, both.Inode = 2065, 91
	for _, tc := range []struct {
		name string
		live Identity
		want string
	}{
		{"device only", devOnly, "device"},
		{"inode only", inoOnly, "inode"},
		{"device and inode", both, "device and inode"},
		{"none", journaledCopy, "nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live, ok, why := rebind(journaledCopy, "/lib/Film/a.mkv", readAs(tc.live, nil), plainFS)
			if !ok || why != "" || live != tc.live {
				t.Fatalf("want a pass, got %v %q", ok, why)
			}
			if got := RebindDrift(journaledCopy, live); got != tc.want {
				t.Fatalf("drift %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRebindRefusesOtherContent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*Identity)
		field string
	}{
		{"size", func(i *Identity) { i.Size++ }, "size"},
		{"mtime", func(i *Identity) { i.MTimeNanos++ }, "mtime"},
		{"sample", func(i *Identity) { i.SampleHash = "abd" }, "sample hash"},
		{"size and device", func(i *Identity) { i.Size++; i.Device++ }, "size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := journaledCopy
			tc.alter(&live)
			_, ok, why := rebind(journaledCopy, "/lib/Film/a.mkv", readAs(live, nil), plainFS)
			if ok || !strings.Contains(why, tc.field) {
				t.Fatalf("want a refusal naming %s, got %v %q", tc.field, ok, why)
			}
		})
	}
}

func TestRebindRefusesAnIncompleteJournal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		clear func(*Identity)
		field string
	}{
		{"device", func(i *Identity) { i.Device = 0 }, "device"},
		{"inode", func(i *Identity) { i.Inode = 0 }, "inode"},
		{"size", func(i *Identity) { i.Size = 0 }, "size"},
		{"mtime", func(i *Identity) { i.MTimeNanos = 0 }, "mtime"},
		{"sample", func(i *Identity) { i.SampleHash = "" }, "sample hash"},
		{"zero", func(i *Identity) { *i = Identity{} }, "device, inode, size, mtime, sample hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := journaledCopy
			tc.clear(&j)
			_, ok, why := rebind(j, "/lib/Film/a.mkv", readAs(journaledCopy, nil), plainFS)
			if ok || !strings.Contains(why, "does not hold the file's "+tc.field) {
				t.Fatalf("want a refusal naming %s, got %v %q", tc.field, ok, why)
			}
		})
	}
}

func TestRebindRefusesWhatItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"gone", fs.ErrNotExist, "is gone"},
		{"symlink", &MismatchError{Name: "a.mkv", Reason: "is a symlink"}, "not a regular file"},
		{"io", errors.New("input/output error"), "could not be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok, why := rebind(journaledCopy, "/lib/Film/a.mkv", readAs(Identity{}, tc.err), plainFS)
			if ok || !strings.Contains(why, tc.want) {
				t.Fatalf("got %v %q, want %q", ok, why, tc.want)
			}
		})
	}
	t.Run("partial live identity", func(t *testing.T) {
		live := journaledCopy
		live.SampleHash = ""
		if _, ok, _ := rebind(journaledCopy, "/lib/Film/a.mkv", readAs(live, nil), plainFS); ok {
			t.Fatal("a live identity without a sample hash passed")
		}
	})
	t.Run("relative path", func(t *testing.T) {
		if _, ok, _ := rebind(journaledCopy, "Film/a.mkv", readAs(journaledCopy, nil), plainFS); ok {
			t.Fatal("a relative path passed")
		}
	})
}

func TestRebindFollowsTheFilesystemKind(t *testing.T) {
	moved := journaledCopy
	moved.Device++
	for _, tc := range []struct {
		name string
		kind func(string) (UnionKind, string, error)
		ok   bool
	}{
		{"plain", plainFS, true},
		{"mergerfs", func(string) (UnionKind, string, error) { return UnionMergerfs, "fuse.mergerfs", nil }, true},
		{"shfs", func(string) (UnionKind, string, error) { return UnionUncountable, "fuse.shfs", nil }, false},
		{"other fuse", func(string) (UnionKind, string, error) { return UnionUncountable, "fuse.sshfs", nil }, false},
		{"unknown", func(string) (UnionKind, string, error) { return UnionNone, "", errors.New("no mount table") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			read := func(string) (Identity, error) { reads++; return moved, nil }
			_, ok, why := rebind(journaledCopy, "/lib/Film/a.mkv", read, tc.kind)
			if ok != tc.ok {
				t.Fatalf("ok %v, want %v (%q)", ok, tc.ok, why)
			}
			if !tc.ok && reads != 0 {
				t.Fatal("the file was read on a filesystem where a rebind is never allowed")
			}
		})
	}
}

// Same stays strict: a rebind that passes does not make Same hold.
func TestSameStaysStrictAfterARebind(t *testing.T) {
	moved := journaledCopy
	moved.Device++
	if _, ok, _ := rebind(journaledCopy, "/lib/Film/a.mkv", readAs(moved, nil), plainFS); !ok {
		t.Fatal("rebind refused a device-only drift")
	}
	if moved.Same(journaledCopy) {
		t.Fatal("Same accepted a renumbered device")
	}
}
