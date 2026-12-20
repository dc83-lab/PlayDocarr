//go:build linux

package fsops

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// ownedFixture is a folder holding one hidden file the purge may remove.
type ownedFixture struct {
	dir   string
	base  string
	path  string
	id    Identity
	dirID DirIdentity
}

func newOwned(t *testing.T, content string) ownedFixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "lib")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	o := ownedFixture{dir: dir, base: ".film.dpd-undone-1.mkv"}
	o.path = filepath.Join(dir, o.base)
	write(t, o.path, content)
	var err error
	if o.id, err = Identify(o.path); err != nil {
		t.Fatal(err)
	}
	if o.dirID, err = IdentifyDir(dir); err != nil {
		t.Fatal(err)
	}
	return o
}

// countSyncs replaces the folder sync with a counter for one test.
func countSyncs(t *testing.T, ret error) *int {
	t.Helper()
	n := 0
	old := syncFD
	syncFD = func(fd int) error { n++; return ret }
	t.Cleanup(func() { syncFD = old })
	return &n
}

func TestUnlinkOwnedNameRemovesSingleNameAndSyncs(t *testing.T) {
	o := newOwned(t, "copy data")
	syncs := countSyncs(t, nil)
	got, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, "")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Same(o.id) {
		t.Fatalf("returned identity %+v, want %+v", got, o.id)
	}
	if _, err := os.Lstat(o.path); !os.IsNotExist(err) {
		t.Fatalf("name should be gone, lstat: %v", err)
	}
	if *syncs != 1 {
		t.Fatalf("folder synced %d times, want 1", *syncs)
	}
	// A second call finds the name gone and says so.
	if _, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, ""); !errors.Is(err, ErrNameGone) {
		t.Fatalf("second call: want ErrNameGone, got %v", err)
	}
	if *syncs != 1 {
		t.Fatal("a call that removed nothing must not sync")
	}
}

func TestUnlinkOwnedNameRealSync(t *testing.T) {
	o := newOwned(t, "copy data")
	if _, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, ""); err != nil {
		t.Fatal(err)
	}
}

func TestUnlinkOwnedNameSyncEINVALIsSuccess(t *testing.T) {
	o := newOwned(t, "copy data")
	countSyncs(t, syscall.EINVAL)
	if _, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, ""); err != nil {
		t.Fatalf("EINVAL from the folder sync must count as success, got %v", err)
	}
}

func TestUnlinkOwnedNameSyncFailureIsReported(t *testing.T) {
	o := newOwned(t, "copy data")
	countSyncs(t, syscall.EIO)
	got, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, "")
	if !errors.Is(err, ErrUnlinkedNotSynced) {
		t.Fatalf("want ErrUnlinkedNotSynced, got %v", err)
	}
	if !got.Same(o.id) {
		t.Fatal("the removed file's identity must be returned with the sync error")
	}
}

func TestUnlinkOwnedNameKeepsSecondName(t *testing.T) {
	o := newOwned(t, "copy data")
	keep := ".film.dpd-partial.mkv"
	if err := LinkNoReplace(o.path, filepath.Join(o.dir, keep)); err != nil {
		t.Fatal(err)
	}
	if _, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, keep); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(o.path); !os.IsNotExist(err) {
		t.Fatalf("name should be gone, lstat: %v", err)
	}
	if readString(filepath.Join(o.dir, keep)) != "copy data" {
		t.Fatal("the kept name lost the data")
	}
}

// A link count of 1, 2 or 3 never decides anything: a third name elsewhere
// does not stop the removal of a matching name, and is left alone.
func TestUnlinkOwnedNameIgnoresLinkCount(t *testing.T) {
	o := newOwned(t, "copy data")
	other := filepath.Join(o.dir, ".other")
	if err := LinkNoReplace(o.path, other); err != nil {
		t.Fatal(err)
	}
	if _, err := UnlinkOwnedName(o.dir, o.base, o.id, o.dirID, ""); err != nil {
		t.Fatal(err)
	}
	if readString(other) != "copy data" {
		t.Fatal("another name of the file was touched")
	}
}

func TestUnlinkOwnedNameRefuses(t *testing.T) {
	type call struct {
		dir, base, keep string
		want            Identity
		dirID           DirIdentity
	}
	cases := map[string]func(t *testing.T, o ownedFixture) call{
		"a symlink at the name": func(t *testing.T, o ownedFixture) call {
			target := filepath.Join(o.dir, ".target")
			if err := os.Rename(o.path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, o.path); err != nil {
				t.Fatal(err)
			}
			return call{o.dir, o.base, "", o.id, o.dirID}
		},
		"a symlink at the folder": func(t *testing.T, o ownedFixture) call {
			link := filepath.Join(filepath.Dir(o.dir), "linked")
			if err := os.Symlink(o.dir, link); err != nil {
				t.Fatal(err)
			}
			return call{link, o.base, "", o.id, o.dirID}
		},
		"a swapped folder": func(t *testing.T, o ownedFixture) call {
			if err := os.Rename(o.dir, o.dir+".away"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(o.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			// Same name, same content, but a different folder: refused.
			write(t, o.path, "copy data")
			return call{o.dir, o.base, "", o.id, o.dirID}
		},
		"a missing folder": func(t *testing.T, o ownedFixture) call {
			return call{o.dir + ".missing", o.base, "", o.id, o.dirID}
		},
		"another file at the name": func(t *testing.T, o ownedFixture) call {
			tmp := filepath.Join(o.dir, ".tmp")
			write(t, tmp, "copy data")
			if err := os.Rename(tmp, o.path); err != nil {
				t.Fatal(err)
			}
			return call{o.dir, o.base, "", o.id, o.dirID}
		},
		"a changed size": func(t *testing.T, o ownedFixture) call {
			f, err := os.OpenFile(o.path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			f.WriteString("more")
			f.Close()
			restoreMTime(t, o)
			return call{o.dir, o.base, "", o.id, o.dirID}
		},
		"a changed mtime": func(t *testing.T, o ownedFixture) call {
			when := time.Unix(0, o.id.MTimeNanos).Add(-time.Hour)
			if err := os.Chtimes(o.path, when, when); err != nil {
				t.Fatal(err)
			}
			return call{o.dir, o.base, "", o.id, o.dirID}
		},
		"changed sample bytes": func(t *testing.T, o ownedFixture) call {
			// Same length, same inode, mtime put back: only the hash differs.
			f, err := os.OpenFile(o.path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			f.WriteAt([]byte("C"), 0)
			f.Close()
			restoreMTime(t, o)
			return call{o.dir, o.base, "", o.id, o.dirID}
		},
		"a missing kept name": func(t *testing.T, o ownedFixture) call {
			return call{o.dir, o.base, ".film.dpd-partial.mkv", o.id, o.dirID}
		},
		"a different kept file": func(t *testing.T, o ownedFixture) call {
			write(t, filepath.Join(o.dir, ".film.dpd-partial.mkv"), "copy data")
			return call{o.dir, o.base, ".film.dpd-partial.mkv", o.id, o.dirID}
		},
		"a kept name that is a symlink": func(t *testing.T, o ownedFixture) call {
			if err := os.Symlink(o.path, filepath.Join(o.dir, ".film.dpd-partial.mkv")); err != nil {
				t.Fatal(err)
			}
			return call{o.dir, o.base, ".film.dpd-partial.mkv", o.id, o.dirID}
		},
		"the kept name is the name": func(t *testing.T, o ownedFixture) call {
			return call{o.dir, o.base, o.base, o.id, o.dirID}
		},
		"a kept name with a slash": func(t *testing.T, o ownedFixture) call {
			return call{o.dir, o.base, "../x", o.id, o.dirID}
		},
		"a visible name": func(t *testing.T, o ownedFixture) call {
			visible := filepath.Join(o.dir, "film.mkv")
			if err := os.Rename(o.path, visible); err != nil {
				t.Fatal(err)
			}
			return call{o.dir, "film.mkv", "", o.id, o.dirID}
		},
		"a name with a slash": func(t *testing.T, o ownedFixture) call {
			return call{filepath.Dir(o.dir), filepath.Base(o.dir) + "/" + o.base, "", o.id, o.dirID}
		},
		"dot": func(t *testing.T, o ownedFixture) call {
			return call{o.dir, ".", "", o.id, o.dirID}
		},
		"dot dot": func(t *testing.T, o ownedFixture) call {
			return call{o.dir, "..", "", o.id, o.dirID}
		},
		"an empty name": func(t *testing.T, o ownedFixture) call {
			return call{o.dir, "", "", o.id, o.dirID}
		},
		"a folder at the name": func(t *testing.T, o ownedFixture) call {
			sub := filepath.Join(o.dir, ".sub")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			return call{o.dir, ".sub", "", o.id, o.dirID}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			o := newOwned(t, "copy data")
			syncs := countSyncs(t, nil)
			c := setup(t, o)
			mid := snapshot(t, filepath.Dir(o.dir))
			_, err := UnlinkOwnedName(c.dir, c.base, c.want, c.dirID, c.keep)
			if !errors.Is(err, ErrMismatch) {
				t.Fatalf("want ErrMismatch, got %v", err)
			}
			var me *MismatchError
			if !errors.As(err, &me) || me.Reason == "" {
				t.Fatalf("want a *MismatchError with a reason, got %#v", err)
			}
			after := snapshot(t, filepath.Dir(o.dir))
			if len(after) != len(mid) {
				t.Fatalf("names changed: before %v, after %v", mid, after)
			}
			for p := range mid {
				if _, ok := after[p]; !ok {
					t.Fatalf("%s was removed", p)
				}
			}
			if *syncs != 0 {
				t.Fatal("a refused call must not sync")
			}
		})
	}
}

// restoreMTime puts the recorded mtime back so only the intended field differs.
func restoreMTime(t *testing.T, o ownedFixture) {
	t.Helper()
	when := time.Unix(0, o.id.MTimeNanos)
	if err := os.Chtimes(o.path, when, when); err != nil {
		t.Fatal(err)
	}
}

// snapshot lists every name under root.
func snapshot(t *testing.T, root string) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	err := filepath.Walk(root, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		names[p] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func TestIdentifyDirRefusesSymlink(t *testing.T) {
	d := t.TempDir()
	link := filepath.Join(d, "link")
	if err := os.Symlink(d, link); err != nil {
		t.Fatal(err)
	}
	if _, err := IdentifyDir(link); err == nil {
		t.Fatal("a symlinked folder must not be identified")
	}
	if _, err := IdentifyDir(d); err != nil {
		t.Fatal(err)
	}
}

// Identify and the descriptor-based reading agree, so a recorded identity
// matches what UnlinkOwnedName measures.
func TestIdentifyMatchesIdentifyFile(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "f")
	big := make([]byte, 3*sampleSize+17)
	for i := range big {
		big[i] = byte(i * 7)
	}
	if err := os.WriteFile(p, big, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Identify(p)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := identifyFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("Identify %+v, identifyFile %+v", a, b)
	}
}

// IdentifyOwned measures a regular file as Identify does, and never follows a
// symlink or blocks on a FIFO: every non-regular entry is a mismatch, and only
// an absent name (or folder) is "not exist".
func TestIdentifyOwnedReadsOnlyARegularFile(t *testing.T) {
	o := newOwned(t, "A' converted")
	got, err := IdentifyOwned(o.path)
	if err != nil || got != o.id {
		t.Fatalf("regular file: %+v %v, want %+v", got, err, o.id)
	}

	target := filepath.Join(o.dir, "target.mkv")
	write(t, target, "A' converted")
	link := filepath.Join(o.dir, ".link.dpd-undone-2.mkv")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(o.dir, ".dangling.dpd-undone-3.mkv")
	if err := os.Symlink(filepath.Join(o.dir, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(o.dir, ".fifo.dpd-undone-4.mkv")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(o.dir, ".dir.dpd-undone-5.mkv")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	// Entries a plain open refuses: a socket (ENXIO) and a folder with no
	// permission at all (EACCES unless the test runs as root).
	sock := filepath.Join(o.dir, ".sock.dpd-undone-7.mkv")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	locked := filepath.Join(o.dir, ".locked.dpd-undone-8.mkv")
	if err := os.Mkdir(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o700)
	for name, p := range map[string]string{"symlink": link, "dangling symlink": dangling, "fifo": fifo, "directory": sub,
		"socket": sock, "folder with no permission": locked} {
		done := make(chan error, 1)
		go func() { _, err := IdentifyOwned(p); done <- err }()
		select {
		case err := <-done:
			if !errors.Is(err, ErrMismatch) || errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: want a mismatch, got %v", name, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s: the read blocked", name)
		}
	}

	for name, p := range map[string]string{
		"absent name":   filepath.Join(o.dir, ".gone.dpd-undone-6.mkv"),
		"absent folder": filepath.Join(o.dir, "missing", ".gone.dpd-undone-6.mkv"),
	} {
		if _, err := IdentifyOwned(p); !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrMismatch) {
			t.Errorf("%s: want not-exist, got %v", name, err)
		}
	}
}
