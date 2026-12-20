//go:build linux

package fsops

// UnlinkOwnedRebound on a real filesystem. A reboot cannot be staged in a
// test, so the journal is given the numbers the disk had before it: the
// journaled device (and inode) differ from what the file reports now,
// everything else is the file's own.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// driftFixture is the service's own undone copy, journaled with its token and
// full hash before a reboot renumbered it.
type driftFixture struct {
	dir, base, path string
	data            []byte
	tok             string
	journaled       Identity
	dirID           DirIdentity
}

// filmBytes is n bytes of a stand-in film.
func filmBytes(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}

// tokenOn gives the file at p a provenance token as a claim does; the test is
// skipped where the filesystem keeps no user attributes.
func tokenOn(t *testing.T, p string) string {
	t.Helper()
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tok, err := WriteToken(f)
	if err != nil {
		t.Skipf("this filesystem keeps no user attributes: %v", err)
	}
	return tok
}

func fullHashOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func newDrifted(t *testing.T, data []byte, inode bool) driftFixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "lib")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	d := driftFixture{dir: dir, base: ".film.mkv.dpd-undone-fx1-1", data: data}
	d.path = filepath.Join(dir, d.base)
	if err := os.WriteFile(d.path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	d.tok = tokenOn(t, d.path)
	id, err := Identify(d.path)
	if err != nil {
		t.Fatal(err)
	}
	if id.Token != d.tok {
		t.Fatalf("the token did not read back: %q", id.Token)
	}
	id.FullHash = fullHashOf(data)
	id.Device += 16
	if inode {
		id.Inode += 1000
	}
	d.journaled = id
	if d.dirID, err = IdentifyDir(dir); err != nil {
		t.Fatal(err)
	}
	return d
}

func wantKept(t *testing.T, p string, want []byte) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("the name was removed: %v", err)
	}
	if string(b) != string(want) {
		t.Fatal("the file under the name changed")
	}
}

func TestUnlinkOwnedReboundRemovesTheRenumberedCopy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		inode bool
	}{{"device", false}, {"device and inode", true}} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDrifted(t, filmBytes(5<<20+17), tc.inode)
			syncs := countSyncs(t, nil)
			got, err := UnlinkOwnedRebound(context.Background(), d.dir, d.base, d.journaled, d.dirID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(d.path); !os.IsNotExist(err) {
				t.Fatalf("the name is still there: %v", err)
			}
			if *syncs != 1 || got.FullHash != d.journaled.FullHash || got.Token != d.tok {
				t.Fatalf("syncs %d, measured %+v", *syncs, got)
			}
			if got.Device == d.journaled.Device {
				t.Fatal("the fixture did not renumber the device")
			}
		})
	}
}

// The trap from the decision: a 16 MiB variant with one changed byte at
// 4 MiB, outside every sample window, with the same size and mtime_ns, so
// the same sampled hash. Without the token it fails the token check; with a
// cloned token only the full hash refuses it. Both survive.
func TestUnlinkOwnedReboundKeepsAOneByteVariant(t *testing.T) {
	for _, tc := range []struct {
		name  string
		clone bool
		want  string
	}{
		{"no token", false, "carries no provenance token"},
		{"cloned token", true, "full SHA-256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDrifted(t, filmBytes(16<<20), true)
			variant := append([]byte(nil), d.data...)
			variant[4<<20] ^= 0xff
			if err := os.Remove(d.path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(d.path, variant, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.clone {
				raw, err := hex.DecodeString(d.tok)
				if err != nil {
					t.Fatal(err)
				}
				f, err := os.OpenFile(d.path, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				err = fsetxattr(int(f.Fd()), TokenAttr, raw, 0)
				f.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			mt := time.Unix(0, d.journaled.MTimeNanos)
			if err := os.Chtimes(d.path, mt, mt); err != nil {
				t.Fatal(err)
			}
			live, err := Identify(d.path)
			if err != nil {
				t.Fatal(err)
			}
			if live.Size != d.journaled.Size || live.MTimeNanos != d.journaled.MTimeNanos || live.SampleHash != d.journaled.SampleHash {
				t.Fatalf("the variant is not the trap: %+v vs %+v", live, d.journaled)
			}
			syncs := countSyncs(t, nil)
			_, err = UnlinkOwnedRebound(context.Background(), d.dir, d.base, d.journaled, d.dirID)
			if !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want a mismatch naming %q, got %v", tc.want, err)
			}
			wantKept(t, d.path, variant)
			if *syncs != 0 {
				t.Fatal("the folder was synced although nothing was removed")
			}
		})
	}
}

// A record without the token or the full hash never takes this route.
func TestUnlinkOwnedReboundRefusesALegacyRecord(t *testing.T) {
	for _, strip := range []func(*Identity){
		func(j *Identity) { j.Token = "" },
		func(j *Identity) { j.FullHash = "" },
	} {
		d := newDrifted(t, filmBytes(1<<20), false)
		j := d.journaled
		strip(&j)
		if _, err := UnlinkOwnedRebound(context.Background(), d.dir, d.base, j, d.dirID); !errors.Is(err, ErrMismatch) {
			t.Fatalf("a legacy record was not refused: %v", err)
		}
		wantKept(t, d.path, d.data)
	}
}

// A name that takes another file between the full hash and the unlink is
// seen by the last lstat, and stays.
func TestUnlinkOwnedReboundNameChangedAfterTheHash(t *testing.T) {
	d := newDrifted(t, filmBytes(2<<20), true)
	replacement := filmBytes(2 << 20)
	afterFullHash = func() {
		if err := os.Remove(d.path); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(d.path, replacement, 0o600); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterFullHash = nil })
	_, err := UnlinkOwnedRebound(context.Background(), d.dir, d.base, d.journaled, d.dirID)
	if !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), "between the full hash and the unlink") {
		t.Fatalf("want a mismatch, got %v", err)
	}
	wantKept(t, d.path, replacement)
}

// The branch guard runs on this route too, and a union whose members cannot
// be counted never recognises a renumbered file.
func TestUnlinkOwnedReboundOnAPool(t *testing.T) {
	t.Run("one member", func(t *testing.T) {
		fakePool(t, "fuse.mergerfs", onDisk("disk1"))
		d := newDrifted(t, filmBytes(1<<20), true)
		if _, err := UnlinkOwnedRebound(context.Background(), d.dir, d.base, d.journaled, d.dirID); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("two members", func(t *testing.T) {
		fakePool(t, "fuse.mergerfs", onDisk("disk1", "disk2"))
		d := newDrifted(t, filmBytes(1<<20), true)
		if _, err := UnlinkOwnedRebound(context.Background(), d.dir, d.base, d.journaled, d.dirID); !errors.Is(err, ErrBranches) {
			t.Fatalf("want ErrBranches, got %v", err)
		}
		wantKept(t, d.path, d.data)
	})
	t.Run("uncountable union", func(t *testing.T) {
		fakePool(t, "fuse.shfs", onDisk("disk1"))
		d := newDrifted(t, filmBytes(1<<20), true)
		if _, err := UnlinkOwnedRebound(context.Background(), d.dir, d.base, d.journaled, d.dirID); !errors.Is(err, ErrMismatch) {
			t.Fatalf("want a mismatch, got %v", err)
		}
		wantKept(t, d.path, d.data)
	})
}

// A journaled token must be on the file for the strict unlink too.
func TestUnlinkOwnedNameNeedsTheJournaledToken(t *testing.T) {
	d := newDrifted(t, filmBytes(1<<20), false)
	want := d.journaled
	want.Device -= 16 // the numbers the file has now: the strict route
	want.Token = strings.Repeat("0", len(d.tok))
	if _, err := UnlinkOwnedName(d.dir, d.base, want, d.dirID, ""); !errors.Is(err, ErrMismatch) ||
		!strings.Contains(err.Error(), "provenance token") {
		t.Fatalf("want a token mismatch, got %v", err)
	}
	wantKept(t, d.path, d.data)
	want.Token = d.tok
	if _, err := UnlinkOwnedName(d.dir, d.base, want, d.dirID, ""); err != nil {
		t.Fatal(err)
	}
}

// The caller's re-check runs after the full read and refuses with nothing
// removed.
func TestUnlinkOwnedReboundCheckedAsksAfterTheRead(t *testing.T) {
	d := newDrifted(t, filmBytes(1<<20+3), true)
	hashed := false
	old := afterFullHash
	afterFullHash = func() { hashed = true }
	t.Cleanup(func() { afterFullHash = old })
	_, err := UnlinkOwnedReboundChecked(context.Background(), d.dir, d.base, d.journaled, d.dirID, func() string {
		if !hashed {
			t.Error("asked before the full read")
		}
		return "consent withdrawn"
	})
	if !errors.Is(err, ErrRechecked) || !strings.Contains(err.Error(), "consent withdrawn") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Lstat(d.path); err != nil {
		t.Fatalf("removed: %v", err)
	}
}
