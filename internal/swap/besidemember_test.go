package swap

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// besideLib is memberLib with a pool one can read: a second path to the disk's
// folder. Its copy is published beside the original through the disk.
type besideLib struct {
	*memberLib
	poolDir       string
	conv, sibling string // the pool's names
	on            DiskFolder
	byPath        bool // the pool numbers files by their path (inodecalc=path-hash)
	asked         int  // cache periods waited for
}

func newBesideLib(t *testing.T) *besideLib {
	t.Helper()
	l := &besideLib{memberLib: newMemberLib(t), poolDir: filepath.Join(t.TempDir(), "pool")}
	if err := os.Symlink(l.dir, l.poolDir); err != nil {
		t.Fatal(err)
	}
	l.conv = filepath.Join(l.poolDir, filepath.Base(l.memberLib.conv))
	l.sibling = filepath.Join(l.poolDir, "Film (2020) - direct play.mkv")
	l.on = DiskFolder{Dir: l.dir, ID: l.route.DirID}
	l.s.poolCachePeriod = func(string) (time.Duration, error) { l.asked++; return 0, nil }
	l.s.identify = func(p string) (fsops.Identity, error) {
		id, err := memberIdentify(p)
		if err == nil && l.byPath && filepath.Dir(p) == l.poolDir {
			id.Inode = uint64(len(filepath.Base(p)))
		}
		return id, err
	}
	return l
}

func (l *besideLib) publish() (Record, error) {
	return l.s.PublishSiblingOnDisk("a1", l.conv, l.sibling, "full", l.on)
}

func (l *besideLib) onDisk(poolName string) string {
	return filepath.Join(l.dir, filepath.Base(poolName))
}

// sideBySide asserts the original and the copy under its own name, one name each.
func (l *besideLib) sideBySide() {
	l.t.Helper()
	l.holds(map[string]string{l.path: bytesA, l.onDisk(l.sibling): bytesC})
}

// The publish renames on the disk, so the copy keeps one name there; what the
// journal holds is an ordinary keep-both in the pool's names and numbers.
func TestBesidePublishRenamesOnTheDisk(t *testing.T) {
	l := newBesideLib(t)
	r, err := l.publish()
	if err != nil || r.State != StateDone || r.Op != OpKeepBoth || r.Member != nil || r.Path != l.sibling || r.Converted != l.conv ||
		r.NewFile.FullHash != "full" || r.NewFile.Token != "ab12" || r.Via == nil || *r.Via != l.on {
		t.Fatalf("%v %+v", err, r)
	}
	l.sideBySide()
	if len(l.renames) != 2 || filepath.Dir(l.renames[0]) != l.pin.via || filepath.Dir(l.renames[1]) != l.pin.via {
		t.Fatalf("renamed %v, want one rename inside the pinned folder", l.renames)
	}
	synced := false
	for _, d := range l.other {
		synced = synced || d == l.pin.via
	}
	if !synced {
		t.Fatalf("the disk's folder was not made durable: %v", l.other)
	}
	if want := [2]string{l.conv, l.onDisk(l.conv)}; len(l.guarded) != 1 || l.guarded[0] != want {
		t.Fatalf("the pool was asked %v", l.guarded)
	}
}

// A pool that numbers files by path gives the published name a number of its
// own: the journal takes it, or an undo would find "another file".
func TestBesidePublishTakesThePoolsNewNumber(t *testing.T) {
	l := newBesideLib(t)
	l.byPath = true
	r, err := l.publish()
	at, _ := l.s.identify(l.sibling)
	if err != nil || r.State != StateDone || !r.NewFile.Same(at) || r.NewFile.FullHash != "full" {
		t.Fatalf("%v %+v, now %+v", err, r, at)
	}
}

// What stops a publish before anything is journaled or moved.
func TestBesidePublishRefusedUntouched(t *testing.T) {
	for name, c := range map[string]struct {
		change func(l *besideLib)
		want   string
	}{
		"on another disk":         {func(l *besideLib) { l.refuse[l.conv] = errors.New("it is on /disks/2") }, "/disks/2"},
		"folder changed":          {func(l *besideLib) { l.pin.changed = fsops.ErrMismatch }, FolderChanged},
		"folder cannot be opened": {func(l *besideLib) { l.pinErr = fs.ErrPermission }, "permission"},
		"the pool's own folder":   {func(l *besideLib) { l.on.Dir = l.poolDir }, "not a folder on a disk"},
		"folder not recorded":     {func(l *besideLib) { l.on.ID = fsops.DirIdentity{} }, "not a folder on a disk"},
		"another token": {func(l *besideLib) {
			was := l.s.identify
			l.s.identify = func(p string) (fsops.Identity, error) {
				id, err := was(p)
				if filepath.Dir(p) == l.poolDir {
					id.Token = "cd34"
				}
				return id, err
			}
		}, "does not show the copy"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newBesideLib(t)
			c.change(l)
			r, err := l.publish()
			if err == nil || !strings.Contains(err.Error(), c.want) || r.JobID != "" || len(l.j.recs) != 0 {
				t.Fatalf("%v %+v, journal %+v", err, r, l.j.recs)
			}
			l.untouched()
		})
	}
}

// The pool may answer from the kernel's cache right after the copy was written:
// it is asked once more, a cache period later.
func TestBesidePublishAsksThePoolAgainAfterItsCache(t *testing.T) {
	l := newBesideLib(t)
	l.refuse[l.conv] = errors.New("mergerfs named no member disk for it")
	l.s.poolCachePeriod = func(string) (time.Duration, error) { delete(l.refuse, l.conv); return 0, nil }
	if r, err := l.publish(); err != nil || r.State != StateDone {
		t.Fatalf("%v %+v", err, r)
	}
	l.sideBySide()
}

// Another program takes the copy's name first: nothing is overwritten, whether
// it did so before the last look or right at the rename.
func TestBesidePublishNeverOverwrites(t *testing.T) {
	for _, atRename := range []bool{false, true} {
		l := newBesideLib(t)
		take := func() {
			if err := os.WriteFile(l.onDisk(l.sibling), []byte(bytesX), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if atRename {
			move := l.s.MoveNoReplace
			l.s.MoveNoReplace = func(a, b string) error { take(); return move(a, b) }
		} else {
			take()
		}
		r, err := l.publish()
		if !errors.Is(err, ErrConflict) || r.State != StateConflict {
			t.Fatalf("at the rename %v: %v %+v", atRename, err, r)
		}
		l.holds(map[string]string{l.path: bytesA, l.memberLib.conv: bytesC, l.onDisk(l.sibling): bytesX})
	}
}

// stopAt is a journal that fails, as a service killed there would leave it: every
// save of the given state and after it is lost.
type stopAt struct {
	Journal
	state State
	dead  bool
}

func (j *stopAt) Save(r Record) error {
	if j.dead = j.dead || r.State == j.state; j.dead {
		return errors.New("stopped")
	}
	return j.Journal.Save(r)
}

// A stop at each point of the publish: the next start finishes it from what the
// journal and the disk say, and the copy ends with one name.
func TestBesidePublishResumesFromEveryPoint(t *testing.T) {
	killed := errors.New("killed")
	for name, c := range map[string]struct {
		stop func(l *besideLib) // how the first run ends
	}{
		"planned, nothing moved": {func(l *besideLib) {
			move, first := l.s.MoveNoReplace, true
			l.s.MoveNoReplace = func(a, b string) error {
				if first {
					first = false
					return killed
				}
				return move(a, b)
			}
		}},
		"renamed, not recorded": {func(l *besideLib) { l.s.Journal = &stopAt{Journal: l.j, state: StateDone} }},
	} {
		t.Run(name, func(t *testing.T) {
			l := newBesideLib(t)
			c.stop(l)
			if _, err := l.publish(); err == nil {
				t.Fatal("the first run was not stopped")
			}
			l.s.Journal = l.j
			move := l.s.MoveNoReplace
			l.s.MoveNoReplace = func(a, b string) error {
				if filepath.Dir(a) != l.pin.via {
					return fsops.ErrUnsupported // the pool itself refuses it
				}
				return move(a, b)
			}
			open := l.j.recs[len(l.j.recs)-1]
			if open.State != StatePlanned || open.Via == nil {
				t.Fatalf("journal %+v", open)
			}
			r, err := l.s.Resume(open)
			if err != nil || r.State != StateDone {
				t.Fatalf("%v %+v", err, r)
			}
			l.sideBySide()
		})
	}
}

// The disk cannot be entered at the restart: the pool's own route finishes the
// publish. It leaves the temp name as a second link, which the later exchange
// refuses (TestMemberReplaceRefusedWhenCopyHasTwoLinks).
func TestBesidePublishResumesThroughThePoolWithoutTheDisk(t *testing.T) {
	l := newBesideLib(t)
	open := Record{JobID: "a1", Op: OpKeepBoth, Path: l.sibling, Converted: l.conv, State: StatePlanned, Via: &l.on}
	var err error
	if open.NewFile, err = l.s.identify(l.conv); err != nil {
		t.Fatal(err)
	}
	l.pinErr = fs.ErrNotExist
	l.s.MoveNoReplace = func(string, string) error { return fsops.ErrUnsupported } // what mergerfs answers
	r, err := l.s.Resume(open)
	if err != nil || r.State != StateDone {
		t.Fatalf("%v %+v", err, r)
	}
	l.holds(map[string]string{l.path: bytesA, l.memberLib.conv: bytesC, l.onDisk(l.sibling): bytesC})
}

// The undo of a waiting copy hides it by a rename on the same disk: the pool
// refuses that rename, and the publish left no second name for its other route.
func TestUndoBesideOnTheDisk(t *testing.T) {
	for _, byPath := range []bool{false, true} {
		for _, lost := range []bool{false, true} { // the last journal write, then a restart
			l := newBesideLib(t)
			l.byPath = byPath
			move := l.s.MoveNoReplace
			l.s.MoveNoReplace = func(a, b string) error {
				if filepath.Dir(a) != l.pin.via {
					return fsops.ErrUnsupported
				}
				return move(a, b)
			}
			pub, err := l.publish()
			if err != nil {
				t.Fatal(err)
			}
			if lost {
				l.s.Journal = &stopAt{Journal: l.j, state: StateDone}
			}
			u, err := l.s.UndoKeepBoth("u1", pub, filepath.Join(l.poolDir, filepath.Base(l.path)))
			if lost {
				if err == nil {
					t.Fatal("the first run was not stopped")
				}
				l.s.Journal = l.j
				u, err = l.s.Resume(l.j.recs[len(l.j.recs)-1])
			}
			hidden := UndoneName(l.sibling, "a1")
			at, _ := l.s.identify(hidden)
			if err != nil || u.State != StateDone || !u.NewFile.Same(at) || u.NewFile.FullHash != "full" {
				t.Fatalf("by path %v, lost %v: %v %+v, now %+v", byPath, lost, err, u, at)
			}
			l.holds(map[string]string{l.path: bytesA, l.onDisk(hidden): bytesC})
		}
	}
}

// Another file under the copy's name on the disk, which the pool's cache does not
// show yet, is not moved; and a file that takes the name right at the rename is
// moved back.
func TestUndoBesideNeverHidesAnotherFile(t *testing.T) {
	for _, atRename := range []bool{false, true} {
		l := newBesideLib(t)
		pub, err := l.publish()
		if err != nil {
			t.Fatal(err)
		}
		swapIt := func() { putOver(t, l.onDisk(l.sibling), bytesX) }
		if atRename {
			move, first := l.s.MoveNoReplace, true
			l.s.MoveNoReplace = func(a, b string) error {
				if first {
					first = false
					swapIt()
				}
				return move(a, b)
			}
		} else {
			l.s.Hooks.BeforeMove = swapIt
		}
		u, err := l.s.UndoKeepBoth("u1", pub, filepath.Join(l.poolDir, filepath.Base(l.path)))
		if !errors.Is(err, ErrConflict) || u.State != StateConflict {
			t.Fatalf("at the rename %v: %v %+v", atRename, err, u)
		}
		l.holds(map[string]string{l.path: bytesA, l.onDisk(l.sibling): bytesX})
	}
}

// The whole way: beside on the disk, then in the original's place under the
// later job, then undone.
func TestLaterReplaceOnMember(t *testing.T) {
	l := newBesideLib(t)
	if _, err := l.publish(); err != nil {
		t.Fatal(err)
	}
	copyAt := l.onDisk(l.sibling)
	r, err := l.s.ReplaceOnMember(LaterReplaceJob("a1"), l.path, copyAt, l.orig, l.copyID, l.route)
	held, _ := Names(l.path, LaterReplaceJob("a1"))
	if err != nil || r.State != StateDone || r.Retention != held || r.Member == nil || r.Member.Visibility != VisibilityPending {
		t.Fatalf("%v %+v", err, r)
	}
	l.holds(map[string]string{l.path: bytesC, held: bytesA})
	u, err := l.s.UndoReplace("u1", r)
	if err != nil || u.State != StateDone {
		t.Fatalf("%v %+v", err, u)
	}
	l.holds(map[string]string{l.path: bytesA, UndoneName(l.path, r.JobID): bytesC})
}

// A stop at each point of the later exchange. The copy was a library file
// already, so no end of it may hide the copy or lose the original.
func TestLaterReplaceOnMemberResumesFromEveryPoint(t *testing.T) {
	for name, c := range map[string]struct {
		st     State
		before func(l *besideLib, copyAt, held string) error
	}{
		"planned, nothing moved": {StatePlanned, func(*besideLib, string, string) error { return nil }},
		"planned, exchanged":     {StatePlanned, func(l *besideLib, c, _ string) error { return standInExchange(c, l.path) }},
		"exchanged":              {StateExchanged, func(l *besideLib, c, _ string) error { return standInExchange(c, l.path) }},
		"exchanged, parked": {StateExchanged, func(l *besideLib, c, held string) error {
			return errors.Join(standInExchange(c, l.path), os.Rename(c, held))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			l := newBesideLib(t)
			if _, err := l.publish(); err != nil {
				t.Fatal(err)
			}
			job := LaterReplaceJob("a1")
			held, quar := Names(l.path, job)
			copyAt := l.onDisk(l.sibling)
			if err := c.before(l, copyAt, held); err != nil {
				t.Fatal(err)
			}
			r, err := l.s.Resume(Record{JobID: job, Op: OpReplace, Path: l.path, Converted: copyAt, Retention: held, Quarantine: quar,
				Original: l.orig, NewFile: l.copyID, State: c.st, Member: l.route.place()})
			if err != nil || r.State != StateDone {
				t.Fatalf("%v %+v", err, r)
			}
			l.holds(map[string]string{l.path: bytesC, held: bytesA})
		})
	}
}

// Whatever ends the later exchange before it renamed anything leaves the copy a
// library file under its own name, and the record says so: CopyLost alone would
// have the fix fail and forget a copy that is there.
func TestLaterReplaceOnMemberRefusedLeavesTheCopy(t *testing.T) {
	for name, change := range map[string]func(l *besideLib){
		"another folder on the disk": func(l *besideLib) {
			l.pinErr = &fsops.MismatchError{Name: l.dir, Reason: "folder is not the recorded one"}
		},
		"the original changed":      func(l *besideLib) { putOver(l.t, l.path, bytesX) },
		"copy also on another disk": func(l *besideLib) { l.refuse[l.pool(l.sibling)] = errors.New("it is on 2 disks") },
		"another copy put there":    func(l *besideLib) { putOver(l.t, l.onDisk(l.sibling), bytesX) },
	} {
		t.Run(name, func(t *testing.T) {
			l := newBesideLib(t)
			if _, err := l.publish(); err != nil {
				t.Fatal(err)
			}
			moved := len(l.renames)
			change(l)
			before := dirNames(t, l.dir)
			r, err := l.s.ReplaceOnMember(LaterReplaceJob("a1"), l.path, l.onDisk(l.sibling), l.orig, l.copyID, l.route)
			if err == nil || len(l.renames) != moved || strings.Join(before, "|") != strings.Join(dirNames(t, l.dir), "|") {
				t.Fatalf("%v %+v, renamed %v", err, r, l.renames[moved:])
			}
			if r.State == StateConflict && CopyLost(r) && !CopyStays(r) || OriginalAway(r) {
				t.Fatalf("the record loses a file nothing moved: %+v", r)
			}
		})
	}
}
