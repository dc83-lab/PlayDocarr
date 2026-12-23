package fix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// fakePin is a pinned folder whose names go through a second path to the same
// folder (a symlink beside it), so a test can tell what used the pin.
type fakePin struct {
	dir, via string
	changed  error
}

func (p *fakePin) ID() fsops.DirIdentity   { return fsops.DirIdentity{Device: 7, Inode: 9} }
func (p *fakePin) Path(base string) string { return filepath.Join(p.via, base) }
func (p *fakePin) Recheck() error          { return p.changed }

const poolDir = "/pool/films/Film (2020)"

// asMember turns a replace job into one on the pool's disk. It returns the
// pin and the calls of the pool guard, which passes unless refuse is set.
func asMember(t *testing.T, j *Job) (pin *fakePin, guarded *[][2]string, refuse *error) {
	t.Helper()
	statCopyIdentity(t)
	stubToken(t, func(*os.File) (string, error) { return "ab12", nil })
	dir := filepath.Dir(j.Original)
	via := filepath.Join(t.TempDir(), "pinned")
	if err := os.Symlink(dir, via); err != nil {
		t.Fatal(err)
	}
	pin, guarded, refuse = &fakePin{dir: dir, via: via}, new([][2]string), new(error)
	old := poolGuard
	poolGuard = func(pool, member string) error {
		*guarded = append(*guarded, [2]string{pool, member})
		return *refuse
	}
	t.Cleanup(func() { poolGuard = old })
	// The disk is no pool: its plain guard must never be what lets a name pass.
	oldBranches := checkUnlinkBranches
	checkUnlinkBranches = func(...string) error { t.Error("the plain branch guard was asked"); return nil }
	t.Cleanup(func() { checkUnlinkBranches = oldBranches })

	j.Replace = true
	j.Member = &MemberJob{PoolOriginal: filepath.Join(poolDir, filepath.Base(j.Original)), Pin: pin}
	j.BeforeClaim = func(string) error { return nil }
	j.Publish = func(_, partial, final string, _ fsops.Identity) (bool, error) {
		return false, os.Rename(partial, final)
	}
	return pin, guarded, refuse
}

func partialOf(t *testing.T, j Job) string {
	t.Helper()
	p, err := PartialPath(j.Original, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// assertLeft: the attempt failed, its partial stays with its bytes, and the
// error names it as a conflict.
func assertLeft(t *testing.T, err error, partial, bytes string) {
	t.Helper()
	var pl *PartialLeftError
	if !errors.As(err, &pl) || pl.Path != partial || !strings.Contains(pl.Error(), "conflict") {
		t.Fatalf("err %v; want the partial %s named as left in a conflict", err, partial)
	}
	if b, rerr := os.ReadFile(partial); rerr != nil || string(b) != bytes {
		t.Fatalf("the partial: %q %v, want %q", b, rerr, bytes)
	}
}

func TestMemberJobClaimsPartialInPinnedFolder(t *testing.T) {
	f, j := setup(t)
	pin, guarded, _ := asMember(t, &j)
	partial := partialOf(t, j)
	var claimedAs string
	stubToken(t, func(f *os.File) (string, error) { claimedAs = f.Name(); return "ab12", nil })
	var stored *MemberPartial
	j.BeforeClaim = func(p string) error {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("claimed before it was stored: %v", err)
		}
		stored = j.Member.Partial(p)
		return nil
	}
	f.onMux = func() {
		if len(*guarded) != 1 {
			t.Errorf("the pool was asked %d times before the first write, want once", len(*guarded))
		}
	}
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	if want := pin.Path(filepath.Base(partial)); claimedAs != want {
		t.Fatalf("claimed as %s, want it through the pin: %s", claimedAs, want)
	}
	pool := filepath.Join(poolDir, filepath.Base(partial))
	if stored == nil || *stored != (MemberPartial{Path: partial, Pool: pool, Dir: pin.ID()}) {
		t.Fatalf("stored %+v", stored)
	}
	if !slices.Equal(*guarded, [][2]string{{pool, partial}}) {
		t.Fatalf("the pool guard was asked %v", *guarded)
	}
	// The tools, other processes, get the disk's plain paths, never the pool's.
	if f.muxed.Original != j.Original || f.muxed.Out != partial {
		t.Fatalf("mux read %s and wrote %s", f.muxed.Original, f.muxed.Out)
	}
	if b, _ := os.ReadFile(j.Original); !res.Replaced || string(b) != "converted film" {
		t.Fatalf("%+v, the film holds %q", res, b)
	}
}

// The pool does not serve the new name from this disk alone: the attempt
// stops before anything is written, and the partial is not removed either.
func TestMemberPartialNotDiscardedWhenPoolGuardFails(t *testing.T) {
	f, j := setup(t)
	_, guarded, refuse := asMember(t, &j)
	*refuse = &fsops.BranchError{Name: "/pool/x", Reason: "mergerfs reports it on 2 member disks"}
	f.onMux = func() { t.Error("written after the guard refused") }
	_, err := Run(context.Background(), f, j)
	if !errors.Is(err, fsops.ErrBranches) {
		t.Fatalf("got %v", err)
	}
	assertLeft(t, err, partialOf(t, j), "")
	if len(*guarded) != 2 {
		t.Fatalf("guard asked %d times, want after the claim and before the discard", len(*guarded))
	}
	if b, _ := os.ReadFile(j.Original); string(b) != "original film" {
		t.Fatalf("original changed: %q", b)
	}
}

// A partial that gains a second name is left, also when it gains it while the
// pool is being asked.
func TestMemberPartialNotDiscardedWhenClaimChanged(t *testing.T) {
	for _, when := range []string{"before the guard", "during the guard"} {
		t.Run(when, func(t *testing.T) {
			f, j := setup(t)
			asMember(t, &j)
			partial := partialOf(t, j)
			link := func() {
				if err := os.Link(partial, partial+".second"); err != nil {
					t.Error(err)
				}
			}
			f.muxErr = errors.New("mkvmerge: exit status 2")
			if when == "before the guard" {
				f.onMux = link
			} else {
				asked := 0
				poolGuard = func(string, string) error {
					if asked++; asked == 2 {
						link()
					}
					return nil
				}
			}
			_, err := Run(context.Background(), f, j)
			if !errors.Is(err, ErrClaimChanged) {
				t.Fatalf("got %v", err)
			}
			assertLeft(t, err, partial, "HALF")
		})
	}
}

func TestMemberPartialNotDiscardedWhenFolderPinChanged(t *testing.T) {
	f, j := setup(t)
	pin, guarded, _ := asMember(t, &j)
	f.onMux = func() { pin.changed = fsops.ErrMismatch }
	_, err := Run(context.Background(), f, j) // the mux itself succeeds
	if !errors.Is(err, fsops.ErrMismatch) {
		t.Fatalf("got %v", err)
	}
	assertLeft(t, err, partialOf(t, j), "converted film")
	if len(*guarded) != 1 {
		t.Fatalf("guard asked %d times; a changed folder is refused before it", len(*guarded))
	}
}

func TestMemberJobDiscardsItsOwnFailedPartial(t *testing.T) {
	f, j := setup(t)
	_, guarded, _ := asMember(t, &j)
	f.muxErr = errors.New("mkvmerge: exit status 2")
	_, err := Run(context.Background(), f, j)
	if err == nil || errors.As(err, new(*PartialLeftError)) {
		t.Fatalf("got %v", err)
	}
	assertClean(t, j)
	if names := libraryNames(t, j); len(names) != 1 || len(*guarded) != 2 {
		t.Fatalf("names %v, guard asked %d times", names, len(*guarded))
	}
}

func TestMemberJobNeedsAToken(t *testing.T) {
	f, j := setup(t)
	asMember(t, &j)
	stubToken(t, func(*os.File) (string, error) { return "", syscall.EOPNOTSUPP })
	f.onMux = func() { t.Error("written without a token") }
	if _, err := Run(context.Background(), f, j); !errors.Is(err, syscall.EOPNOTSUPP) {
		t.Fatalf("got %v", err)
	}
	if names := libraryNames(t, j); len(names) != 1 {
		t.Fatalf("names %v", names)
	}
}

func TestMemberJobChecksSpaceOnMember(t *testing.T) {
	f, j := setup(t)
	asMember(t, &j)
	dir := filepath.Dir(j.Original)
	oldFree, oldSame := freeBytes, sameFilesystem
	t.Cleanup(func() { freeBytes, sameFilesystem = oldFree, oldSame })
	var asked []string
	sameFilesystem = func(_, b string) (bool, error) { asked = append(asked, b); return false, nil }
	freeBytes = func(p string) (int64, error) {
		asked = append(asked, p)
		if p == dir {
			return 1, nil // the disk is full, whatever the pool as a whole has
		}
		return 1 << 40, nil
	}
	var room *ErrNoRoom
	if _, err := Run(context.Background(), f, j); !errors.As(err, &room) || room.Where != "the library disk" {
		t.Fatalf("got %v", err)
	}
	if want := []string{dir, j.ScratchRoot, dir}; !slices.Equal(asked, want) {
		t.Fatalf("space asked of %v, want %v", asked, want)
	}
	assertClean(t, j)
}

func TestMemberJobRefusesPartsThatDoNotBelong(t *testing.T) {
	for name, breakIt := range map[string]func(*Job, *fakePin){
		"no pin":              func(j *Job, _ *fakePin) { j.Member.Pin = nil },
		"nothing stores it":   func(j *Job, _ *fakePin) { j.BeforeClaim = nil },
		"another film's name": func(j *Job, _ *fakePin) { j.Member.PoolOriginal = poolDir + "/Other.mkv" },
		"pool path as disk":   func(j *Job, _ *fakePin) { j.Member.PoolOriginal = j.Original },
		"folder changed":      func(_ *Job, p *fakePin) { p.changed = fsops.ErrMismatch },
		"another folder":      func(j *Job, p *fakePin) { p.via = j.ScratchRoot },
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setup(t)
			pin, guarded, _ := asMember(t, &j)
			breakIt(&j, pin)
			if _, err := Run(context.Background(), f, j); err == nil {
				t.Fatal("accepted")
			}
			assertClean(t, j)
			if names := libraryNames(t, j); len(names) != 1 || len(*guarded) != 0 {
				t.Fatalf("names %v, guard %v", names, *guarded)
			}
		})
	}
}

// A side-by-side copy that is to replace its original later is built and named on
// the original's disk, by the pool's own folder names; a name taken anywhere in
// the pool, on another disk too, is taken.
func TestMemberJobSideBySide(t *testing.T) {
	f, j := setup(t)
	pool := filepath.Join(t.TempDir(), "Film (2020)")
	if err := os.Mkdir(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	pin, _, _ := asMember(t, &j)
	j.Replace = false
	j.Member = &MemberJob{PoolOriginal: filepath.Join(pool, filepath.Base(j.Original)), Pin: pin}
	want, err := SiblingPath(j.Member.PoolOriginal, j.Kind, j.Label, ".mkv")
	if err != nil {
		t.Fatal(err)
	}
	want = filepath.Join(filepath.Dir(j.Original), filepath.Base(want))
	res, err := Run(context.Background(), f, j)
	if err != nil || res.Sibling != want || res.Replaced {
		t.Fatalf("%v %+v, want %s", err, res, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatal(err)
	}

	f, j2 := setup(t)
	pin, _, _ = asMember(t, &j2)
	j2.Replace = false
	j2.Member = &MemberJob{PoolOriginal: filepath.Join(pool, filepath.Base(j2.Original)), Pin: pin}
	if err := os.WriteFile(filepath.Join(pool, filepath.Base(want)), nil, 0o644); err != nil { // on another disk
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), f, j2); !errors.Is(err, ErrTaken) {
		t.Fatalf("got %v", err)
	}
	if names := libraryNames(t, j2); len(names) != 1 {
		t.Fatalf("names %v", names)
	}
}

// A job without Member never asks the pool, keeps the plain branch guard, and
// goes on without a token.
func TestPlainJobUnchanged(t *testing.T) {
	stubToken(t, func(*os.File) (string, error) { return "", syscall.EOPNOTSUPP })
	old := poolGuard
	poolGuard = func(string, string) error { t.Error("a plain job asked the pool guard"); return nil }
	t.Cleanup(func() { poolGuard = old })

	f, j := setup(t)
	if _, err := Run(context.Background(), f, j); err != nil {
		t.Fatal(err)
	}
	asked := refuseBranches(t)
	f, j = setup(t)
	f.muxErr = errors.New("mkvmerge: exit status 2")
	j.Replace = true
	_, err := Run(context.Background(), f, j)
	var pl *PartialLeftError
	if !errors.As(err, &pl) || !errors.Is(err, fsops.ErrBranches) || strings.Contains(pl.Error(), "conflict") {
		t.Fatalf("got %v", err)
	}
	if !slices.Equal(*asked, []string{partialOf(t, j)}) {
		t.Fatalf("the plain guard was asked %v", *asked)
	}
}

// After a restart the partial goes only through the folder it was claimed in,
// with the pool's answer in between; every doubt leaves it.
func TestDiscardMemberLeftover(t *testing.T) {
	refusal := &fsops.BranchError{Name: "/pool/x", Reason: "mergerfs reports it on 2 member disks"}
	for name, tc := range map[string]struct {
		pinErr, changed error
		guard           func(partial string) error
		prepare         func(t *testing.T, partial string)
		removed         bool
		want            error
	}{
		"its own":     {removed: true},
		"pin refused": {pinErr: fsops.ErrMismatch, want: fsops.ErrMismatch},
		"folder gone": {changed: fsops.ErrMismatch, want: fsops.ErrMismatch},
		"pool guard":  {guard: func(string) error { return refusal }, want: fsops.ErrBranches},
		"second name": {prepare: func(t *testing.T, p string) {
			if err := os.Link(p, p+".second"); err != nil {
				t.Fatal(err)
			}
		}, want: ErrClaimChanged},
		"swapped while the pool was asked": {guard: func(p string) error {
			if err := os.WriteFile(p+".new", []byte("half a copy"), 0o644); err != nil {
				return err
			}
			return os.Rename(p+".new", p)
		}, want: ErrClaimChanged},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			p := MemberPartial{Path: filepath.Join(dir, ".F.mkv.j1.dpd-partial"), Pool: poolDir + "/.F.mkv.j1.dpd-partial",
				Dir: fsops.DirIdentity{Device: 7, Inode: 9}}
			if err := os.WriteFile(p.Path, []byte("half a copy"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.prepare != nil {
				tc.prepare(t, p.Path)
			}
			oldPin, oldGuard := pinFolder, poolGuard
			t.Cleanup(func() { pinFolder, poolGuard = oldPin, oldGuard })
			closed := 0
			pinFolder = func(d string, want fsops.DirIdentity) (PinnedFolder, func() error, error) {
				if d != dir || want != p.Dir {
					t.Errorf("pinned %s %v", d, want)
				}
				return &fakePin{dir: d, via: d, changed: tc.changed}, func() error { closed++; return nil }, tc.pinErr
			}
			poolGuard = func(pool, member string) error {
				if pool != p.Pool || member != p.Path {
					t.Errorf("guard asked %s %s", pool, member)
				}
				if tc.guard != nil {
					return tc.guard(p.Path)
				}
				return nil
			}
			removed, err := DiscardMemberLeftover(p)
			if removed != tc.removed || !errors.Is(err, tc.want) {
				t.Fatalf("removed %v, err %v", removed, err)
			}
			if tc.want != nil {
				assertLeft(t, err, p.Path, "half a copy")
			} else if _, err := os.Lstat(p.Path); !os.IsNotExist(err) {
				t.Fatal("still there")
			} else if removed, err := DiscardMemberLeftover(p); removed || err != nil {
				t.Fatalf("nothing there: removed %v, err %v", removed, err)
			}
			if tc.pinErr == nil && closed == 0 {
				t.Fatal("the pin was not closed")
			}
		})
	}
}
