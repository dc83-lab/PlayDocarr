package swap

// The check of the published name after a replace's exchange, and of a
// journaled exchange a restart finds. Real files in a temporary folder; only
// the identity read, the exchange and the no-replace move are stood in for,
// so it runs on every platform. swap_linux_test.go repeats the main cases with
// the real operations.

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

const (
	bytesA = "A original"
	bytesC = "A' converted"
	bytesX = "X another program's file"
)

func standInIdentify(p string) (fsops.Identity, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return fsops.Identity{}, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return fsops.Identity{}, err
	}
	st := fi.Sys().(*syscall.Stat_t)
	return fsops.Identity{Device: 1, Inode: st.Ino, Size: fi.Size(), MTimeNanos: fi.ModTime().UnixNano(), SampleHash: string(b)}, nil
}

func standInMove(src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return fsops.ErrExists
	}
	return os.Rename(src, dst)
}

func standInExchange(a, b string) error {
	for _, p := range []string{a, b} {
		if _, err := os.Lstat(p); err != nil {
			return err
		}
	}
	aside := a + ".aside"
	return errors.Join(os.Rename(a, aside), os.Rename(b, a), os.Rename(aside, b))
}

// putOver is another program's own act: a new file renamed over name.
func putOver(t *testing.T, name, content string) {
	t.Helper()
	in := filepath.Join(filepath.Dir(name), "incoming")
	if err := errors.Join(os.WriteFile(in, []byte(content), 0o644), os.Rename(in, name)); err != nil {
		t.Fatal(err)
	}
}

// fakeLib is a library folder with the original, the verified copy and a
// Swapper on the stand-ins.
type fakeLib struct {
	t            *testing.T
	dir          string
	path, conv   string
	held, quar   string
	orig, copyID fsops.Identity
	j            *purgeJournal
	s            *Swapper
}

func newFakeLib(t *testing.T) *fakeLib {
	t.Helper()
	l := &fakeLib{t: t, j: &purgeJournal{}}
	l.dir, l.path, l.conv, _, _ = replaceDir(t)
	l.held, l.quar = Names(l.path, "a1")
	var errA, errC error
	l.orig, errA = standInIdentify(l.path)
	l.copyID, errC = standInIdentify(l.conv)
	if err := errors.Join(errA, errC); err != nil {
		t.Fatal(err)
	}
	l.s = &Swapper{Journal: l.j, MoveNoReplace: standInMove, identify: standInIdentify, exchangeNames: standInExchange}
	return l
}

func (l *fakeLib) replace() (Record, error) {
	return l.s.Replace("a1", l.path, l.conv, l.orig, l.copyID)
}

// record is the journal entry an interrupted replace left in state st.
func (l *fakeLib) record(st State) Record {
	return Record{JobID: "a1", Op: OpReplace, Path: l.path, Converted: l.conv, Retention: l.held, Quarantine: l.quar,
		Original: l.orig, NewFile: l.copyID, State: st}
}

// holds compares the whole folder: name → content.
func (l *fakeLib) holds(want map[string]string) {
	l.t.Helper()
	got := map[string]string{}
	for _, n := range dirNames(l.t, l.dir) {
		p := filepath.Join(l.dir, n)
		b, err := os.ReadFile(p)
		if err != nil {
			l.t.Fatal(err)
		}
		got[p] = string(b)
	}
	if !maps.Equal(got, want) {
		l.t.Fatalf("folder\n got %q\nwant %q", got, want)
	}
}

// conflict asserts the job ended in a journaled conflict whose note begins
// with why, and that the journal never called the exchange good.
func (l *fakeLib) conflict(r Record, err error, why string) {
	l.t.Helper()
	if !errors.Is(err, ErrConflict) || r.State != StateConflict || !strings.HasPrefix(r.Note, why) {
		l.t.Fatalf("want a conflict (%s), got %v %s %q", why, err, r.State, r.Note)
	}
	if last := l.j.recs[len(l.j.recs)-1]; last.State != StateConflict || last.Note != r.Note {
		l.t.Fatalf("journal ends with %s %q", last.State, last.Note)
	}
	for _, rec := range l.j.recs {
		if rec.State == StateExchanged || rec.State == StateDone {
			l.t.Fatalf("the journal called the exchange good: %+v", rec)
		}
	}
}

func TestReplaceNormalPathOnStandIns(t *testing.T) {
	l := newFakeLib(t)
	r, err := l.replace()
	if err != nil || r.State != StateDone || CopyLost(r) {
		t.Fatalf("%v %+v", err, r)
	}
	l.holds(map[string]string{l.path: bytesC, l.held: bytesA})
	if len(l.j.recs) != 3 || l.j.recs[0].State != StatePlanned || l.j.recs[1].State != StateExchanged || l.j.recs[2].State != StateDone {
		t.Fatalf("journal %+v", l.j.recs)
	}
}

// Another program replaces the copy's name after the last check and before
// the exchange: its file is not published, both names get their files back.
func TestReplacePublishesNoForeignFile(t *testing.T) {
	l := newFakeLib(t)
	l.s.Hooks.BeforeExchange = func() { putOver(t, l.conv, bytesX) }
	r, err := l.replace()
	l.conflict(r, err, CopySwapped+"; both files were put back")
	if !CopyLost(r) {
		t.Fatal("the file under the temp name would be presented as the copy")
	}
	l.holds(map[string]string{l.path: bytesA, l.conv: bytesX})

	// The outcome is final: a restart changes nothing.
	if again, err := l.s.Resume(r); err != nil || again.State != StateConflict {
		t.Fatalf("%v %s", err, again.State)
	}
	l.holds(map[string]string{l.path: bytesA, l.conv: bytesX})
}

// The copy rewritten in place between the check and the exchange is not the
// verified copy either.
func TestReplacePublishesNoRewrittenCopy(t *testing.T) {
	l := newFakeLib(t)
	l.s.Hooks.BeforeExchange = func() {
		if err := os.WriteFile(l.conv, []byte("A' changed"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, err := l.replace()
	l.conflict(r, err, CopySwapped)
	l.holds(map[string]string{l.path: bytesA, l.conv: "A' changed"})
}

// Both names changed hands before the exchange: both foreign files get their
// names back, and the one under the temp name is not moved to quarantine.
func TestReplaceReversesWhenBothNamesChanged(t *testing.T) {
	l := newFakeLib(t)
	l.s.Hooks.BeforeExchange = func() {
		putOver(t, l.path, "B upgrade")
		putOver(t, l.conv, bytesX)
	}
	r, err := l.replace()
	l.conflict(r, err, CopySwapped)
	l.holds(map[string]string{l.path: "B upgrade", l.conv: bytesX})
}

// Only the library name changed: as before, the importer's file gets its name
// back and the verified copy goes to quarantine.
func TestReplaceReversalStillQuarantinesTheCopy(t *testing.T) {
	l := newFakeLib(t)
	l.s.Hooks.BeforeExchange = func() { putOver(t, l.path, "B upgrade") }
	r, err := l.replace()
	l.conflict(r, err, "another file took the library name before the exchange; exchange reversed; converted file moved to ")
	if CopyLost(r) {
		t.Fatal("the quarantined copy is known")
	}
	l.holds(map[string]string{l.path: "B upgrade", l.quar: bytesC})
}

// The published name cannot be read right after the exchange: refused, the
// exchange is reversed, and the copy, readable again, is set aside.
func TestReplaceRefusesAnUnreadablePublishedFile(t *testing.T) {
	l := newFakeLib(t)
	exchanged := false
	l.s.exchangeNames = func(a, b string) error {
		exchanged = !exchanged
		return standInExchange(a, b)
	}
	l.s.identify = func(p string) (fsops.Identity, error) {
		if exchanged && p == l.path {
			return fsops.Identity{}, fs.ErrPermission
		}
		return standInIdentify(p)
	}
	r, err := l.replace()
	l.conflict(r, err, CopyUnread)
	l.holds(map[string]string{l.path: bytesA, l.quar: bytesC})
}

// The same for a copy that was already published beside the original: once the
// reversal has put it back under its own name it stays there, never hidden. A
// copy that cannot be confirmed there is not moved either.
func TestReplaceLeavesAPublishedCopyItCouldNotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		unreadable func(l *fakeLib, p string, exchanged, reversed bool) bool
		why        string
		back       bool // the note says the copy is back
	}{
		"published name unreadable": {func(l *fakeLib, p string, exchanged, _ bool) bool { return exchanged && p == l.path }, CopyUnread, true},
		"displaced original unreadable": {func(l *fakeLib, p string, exchanged, _ bool) bool { return exchanged && p == l.conv },
			"the file the exchange displaced could not be read", true},
		"both names unreadable": {func(_ *fakeLib, _ string, exchanged, _ bool) bool { return exchanged },
			"the file the exchange displaced could not be read", true},
		"displaced original, then the copy unreadable": {func(l *fakeLib, p string, exchanged, reversed bool) bool {
			return (exchanged || reversed) && p == l.conv
		}, CopyUnread, false},
		"copy unreadable after the reversal": {func(l *fakeLib, p string, exchanged, reversed bool) bool {
			return exchanged && p == l.path || reversed && p == l.conv
		}, CopyUnread, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newFakeLib(t)
			calls := 0
			l.s.exchangeNames = func(a, b string) error { calls++; return standInExchange(a, b) }
			l.s.identify = func(p string) (fsops.Identity, error) {
				if tc.unreadable(l, p, calls == 1, calls == 2) {
					return fsops.Identity{}, fs.ErrPermission
				}
				return standInIdentify(p)
			}
			r, err := l.s.Replace(LaterReplaceJob("a1"), l.path, l.conv, l.orig, l.copyID)
			l.conflict(r, err, tc.why)
			if strings.Contains(r.Note, "the copy is back under its own name "+l.conv) != tc.back {
				t.Fatalf("note %q", r.Note)
			}
			if !CopyStays(r) {
				t.Fatalf("the copy would be taken for lost: %q", r.Note)
			}
			l.holds(map[string]string{l.path: bytesA, l.conv: bytesC})
		})
	}
}

// A displaced file that cannot be read is called unreadable, not another file,
// and a copy that was never published is set aside as before.
func TestReplaceRefusesAnUnreadableDisplacedFile(t *testing.T) {
	l := newFakeLib(t)
	calls := 0
	l.s.exchangeNames = func(a, b string) error { calls++; return standInExchange(a, b) }
	l.s.identify = func(p string) (fsops.Identity, error) {
		if calls == 1 && p == l.conv {
			return fsops.Identity{}, fs.ErrPermission
		}
		return standInIdentify(p)
	}
	r, err := l.replace()
	l.conflict(r, err, "the file the exchange displaced could not be read")
	if CopyLost(r) || CopyStays(r) {
		t.Fatalf("the copy is under its quarantine name: %q", r.Note)
	}
	l.holds(map[string]string{l.path: bytesA, l.quar: bytesC})
}

// A restart that cannot read one of the two names leaves a copy published
// beside its original where it is, and says so. Only a copy that was never
// published is set aside.
func TestResumeLeavesAPublishedCopyWhenANameCannotBeRead(t *testing.T) {
	for name, tc := range map[string]struct {
		strike func(l *fakeLib)
		states []State
		why    string
		want   func(l *fakeLib) map[string]string
	}{
		"library name unreadable": {func(l *fakeLib) { l.unreadable(l.path) }, []State{StatePlanned, StateExchanged},
			"the library file could not be read",
			func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesA, l.conv: bytesC} }},
		"library name gone": {func(l *fakeLib) { _ = os.Remove(l.path) }, []State{StatePlanned, StateExchanged},
			"the library file could not be read",
			func(l *fakeLib) map[string]string { return map[string]string{l.conv: bytesC} }},
		// Once the journal says "exchanged" the copy has left its own name, so
		// nothing says it may still be there.
		"copy's name unreadable": {func(l *fakeLib) { l.unreadable(l.conv) }, []State{StatePlanned}, NeitherMatches,
			func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesA, l.conv: bytesC} }},
		"both names unreadable": {func(l *fakeLib) { l.unreadable(l.path, l.conv) }, []State{StatePlanned}, NeitherMatches,
			func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesA, l.conv: bytesC} }},
	} {
		for _, st := range tc.states {
			t.Run(name+", "+string(st), func(t *testing.T) {
				l := newFakeLib(t)
				tc.strike(l)
				rec := l.record(st)
				rec.JobID = LaterReplaceJob("a1")
				r, err := l.s.Resume(rec)
				l.conflict(r, err, tc.why)
				if !CopyStays(r) || !strings.HasSuffix(r.Note, "under its own name "+l.conv) {
					t.Fatalf("the note does not say where the copy is: %q", r.Note)
				}
				l.holds(tc.want(l))
			})
		}
	}

	l := newFakeLib(t)
	l.unreadable(l.path)
	r, err := l.s.Resume(l.record(StatePlanned))
	l.conflict(r, err, "library file differs from the planned original")
	if CopyStays(r) {
		t.Fatalf("note %q", r.Note)
	}
	l.holds(map[string]string{l.path: bytesA, l.quar: bytesC})
}

// The library name is read and holds another program's file: a copy published
// beside the original is never hidden for that, neither at the exchange nor
// after a restart, whatever the journal says.
func TestAMismatchNeverHidesAPublishedCopy(t *testing.T) {
	const upgrade = "B upgrade"
	inPlace := func(l *fakeLib) map[string]string { return map[string]string{l.path: upgrade, l.conv: bytesC} }
	check := func(l *fakeLib, r Record, err error, why string, want map[string]string) {
		l.t.Helper()
		l.conflict(r, err, why)
		if !CopyStays(r) || CopyLost(r) {
			l.t.Fatalf("stays %v, lost %v: %q", CopyStays(r), CopyLost(r), r.Note)
		}
		l.holds(want)
	}
	later := func(l *fakeLib, st State) Record {
		rec := l.record(st)
		rec.JobID = LaterReplaceJob("a1")
		return rec
	}
	t.Run("at the exchange", func(t *testing.T) {
		l := newFakeLib(t)
		l.s.Hooks.BeforeExchange = func() { putOver(t, l.path, upgrade) }
		r, err := l.s.Replace(LaterReplaceJob("a1"), l.path, l.conv, l.orig, l.copyID)
		check(l, r, err, "another file took the library name before the exchange; exchange reversed; the copy is back", inPlace(l))
	})
	t.Run("restart before the exchange", func(t *testing.T) {
		l := newFakeLib(t)
		putOver(t, l.path, upgrade)
		r, err := l.s.Resume(later(l, StatePlanned))
		check(l, r, err, "library file differs from the planned original", inPlace(l))
	})
	t.Run("restart after an unchecked exchange", func(t *testing.T) {
		l := newFakeLib(t)
		putOver(t, l.path, upgrade)
		if err := standInExchange(l.conv, l.path); err != nil {
			t.Fatal(err)
		}
		r, err := l.s.Resume(later(l, StatePlanned))
		check(l, r, err, "recovered from disk: another file took the library name", inPlace(l))
	})
	for _, unread := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart, the copy moved back since, held name unreadable %v", unread), func(t *testing.T) {
			l := newFakeLib(t)
			if err := errors.Join(standInExchange(l.conv, l.path), standInMove(l.conv, l.held), os.Rename(l.path, l.conv)); err != nil {
				t.Fatal(err)
			}
			putOver(t, l.path, upgrade)
			if unread {
				l.unreadable(l.held)
			}
			r, err := l.s.Resume(later(l, StateExchanged))
			want := inPlace(l)
			want[l.held] = bytesA
			check(l, r, err, "library file differs from the planned original", want)
			l.away(r, l.held, unread)
			if strings.Contains(r.Note, "the original may be at "+l.held+", which could not be read") != unread {
				t.Fatalf("note %q", r.Note)
			}
		})
	}
}

// The copy is published and the original not recognised where it was parked: a
// place that could not be read is named with its error, and nothing says the
// original is not there. One failed read does not make a conflict of a name
// that reads right.
func TestResumeNamesThePlaceItCouldNotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		strike func(l *fakeLib)
		place  func(l *fakeLib) string // nil = read, and not there
	}{
		"held name unreadable": {func(l *fakeLib) { l.unreadable(l.held) }, func(l *fakeLib) string { return l.held }},
		"held name empty, temp name unreadable": {func(l *fakeLib) {
			_ = os.Remove(l.held)
			l.unreadable(l.conv)
		}, func(l *fakeLib) string { return l.conv }},
		"held name empty":                  {func(l *fakeLib) { _ = os.Remove(l.held) }, nil},
		"another file under the held name": {func(l *fakeLib) { putOver(l.t, l.held, "Y") }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			l := newFakeLib(t)
			if err := errors.Join(standInExchange(l.conv, l.path), standInMove(l.conv, l.held)); err != nil {
				t.Fatal(err)
			}
			tc.strike(l)
			r, err := l.s.Resume(l.record(StateExchanged))
			if tc.place == nil {
				l.conflict(r, err, OriginalNotParked)
				l.away(r, "", true)
			} else {
				l.conflict(r, err, OriginalUnread+tc.place(l)+" ("+fs.ErrPermission.Error()+")")
				l.away(r, tc.place(l), true)
				if strings.Contains(r.Note, "not where it was parked") {
					t.Fatalf("note %q", r.Note)
				}
			}
			if !CopyPublished(r) || CopyLost(r) {
				t.Fatalf("published %v, lost %v: %q", CopyPublished(r), CopyLost(r), r.Note)
			}
		})
	}
}

// Another file found in the place of a copy published beside its original is
// never said to be that copy.
func TestAPublishedCopyThatLostItsNameDoesNotStay(t *testing.T) {
	l := newFakeLib(t)
	l.s.Hooks.BeforeExchange = func() { putOver(t, l.conv, bytesX) }
	r, err := l.s.Replace(LaterReplaceJob("a1"), l.path, l.conv, l.orig, l.copyID)
	l.conflict(r, err, CopySwapped)
	if CopyStays(r) || !CopyLost(r) {
		t.Fatalf("%q is taken for the copy: %q", l.conv, r.Note)
	}
	l.holds(map[string]string{l.path: bytesA, l.conv: bytesX})
}

// The exchange cannot be reversed: a conflict that says so first and names
// both places, with every file still on disk. Whatever made the reversal
// necessary, the file under the temp name is never called the copy.
func TestReplaceReportsAFailedReversal(t *testing.T) {
	for name, tc := range map[string]struct {
		taken func(l *fakeLib) string // the name another program takes before the exchange
		cause string
		want  func(l *fakeLib) map[string]string
	}{
		"copy's name taken": {func(l *fakeLib) string { return l.conv }, CopySwapped,
			func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesX, l.conv: bytesA} }},
		"library name taken": {func(l *fakeLib) string { return l.path }, "another file took the library name before the exchange",
			func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesC, l.conv: bytesX} }},
	} {
		t.Run(name, func(t *testing.T) {
			l := newFakeLib(t)
			calls := 0
			l.s.exchangeNames = func(a, b string) error {
				if calls++; calls > 1 {
					return syscall.EIO
				}
				return standInExchange(a, b)
			}
			l.s.Hooks.BeforeExchange = func() { putOver(t, tc.taken(l), bytesX) }
			r, err := l.replace()
			l.conflict(r, err, ReversalFailed)
			for _, want := range []string{l.path, l.conv, tc.cause} {
				if !strings.Contains(r.Note, want) {
					t.Fatalf("note %q lacks %q", r.Note, want)
				}
			}
			if !CopyLost(r) {
				t.Fatal("the file under the temp name would be presented as the copy")
			}
			l.holds(tc.want(l))
		})
	}
}

// A restart finds a file that is not the verified copy under the temp name and
// no step of the replace to finish: a conflict that moves nothing and never
// calls that file the copy.
func TestResumeNeverCallsAnotherFileTheCopy(t *testing.T) {
	for name, tc := range map[string]struct {
		library string // "" = the original holds its name
		why     string
	}{
		"the original holds its name": {"", CopySwapped},
		"another file at both names":  {"B upgrade", NeitherMatches},
	} {
		for _, st := range []State{StatePlanned, StateExchanged} {
			t.Run(name+", "+string(st), func(t *testing.T) {
				l := newFakeLib(t)
				putOver(t, l.conv, bytesX)
				want := map[string]string{l.path: bytesA, l.conv: bytesX}
				if tc.library != "" {
					putOver(t, l.path, tc.library)
					want[l.path] = tc.library
				}
				r, err := l.s.Resume(l.record(st))
				l.conflict(r, err, tc.why)
				if !CopyLost(r) {
					t.Fatalf("%q would be presented as the copy", l.conv)
				}
				l.holds(want)
			})
		}
	}
}

// The copy is published, the journal says so, and another file has appeared
// under the temp name: with the original parked the job is done, without it a
// conflict that does not call the published copy lost.
func TestResumeOfAPublishedCopyIgnoresTheTempName(t *testing.T) {
	for _, parked := range []bool{true, false} {
		l := newFakeLib(t)
		if err := standInExchange(l.conv, l.path); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{l.path: bytesC, l.conv: bytesX}
		if parked {
			if err := standInMove(l.conv, l.held); err != nil {
				t.Fatal(err)
			}
			want[l.held] = bytesA
		}
		putOver(t, l.conv, bytesX)
		r, err := l.s.Resume(l.record(StateExchanged))
		if parked && (err != nil || r.State != StateDone) {
			t.Fatalf("%v %s %q", err, r.State, r.Note)
		}
		if !parked {
			l.conflict(r, err, OriginalNotParked)
		}
		if CopyLost(r) {
			t.Fatal("the copy holds the library name")
		}
		l.holds(want)
	}
}

// failingJournal refuses the writes of one state and keeps the others.
type failingJournal struct {
	*purgeJournal
	state State
}

func (j failingJournal) Save(r Record) error {
	if r.State == j.state {
		return syscall.EIO
	}
	return j.purgeJournal.Save(r)
}

// The journal says "planned", the original is under the temp name and another
// file holds the library name. Two histories leave exactly that, and a restart
// cannot tell them apart: it moves nothing, so a later import is never hidden
// under the temp name, and says where the original is.
func TestResumeOfAnUnconfirmedExchangeMovesNothing(t *testing.T) {
	for name, history := range map[string]func(l *fakeLib){
		// Another program took the copy's name, the exchange published its
		// file, and the service died before the check.
		"swapped in before the exchange": func(l *fakeLib) {
			putOver(t, l.conv, bytesX)
			if err := standInExchange(l.conv, l.path); err != nil {
				t.Fatal(err)
			}
			l.j.recs = append(l.j.recs, l.record(StatePlanned))
		},
		// The exchange was good, its journal write failed, and another program
		// imported over the published copy afterwards.
		"imported after an unsaved exchange": func(l *fakeLib) {
			l.s.Journal = failingJournal{l.j, StateExchanged}
			if r, err := l.replace(); !errors.Is(err, syscall.EIO) || r.State != StateExchanged {
				t.Fatalf("%v %+v", err, r)
			}
			l.s.Journal = l.j
			l.holds(map[string]string{l.path: bytesC, l.conv: bytesA})
			putOver(t, l.path, bytesX)
		},
	} {
		for _, syncFails := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				l := newFakeLib(t)
				history(l)
				if len(l.j.recs) != 1 || l.j.recs[0].State != StatePlanned {
					t.Fatalf("journal before the restart %+v", l.j.recs)
				}
				if syncFails {
					prev := syncDir
					t.Cleanup(func() { syncDir = prev })
					syncDir = func(string) error { return syscall.EIO }
				}
				l.s.exchangeNames = func(a, b string) error {
					t.Errorf("exchanged %s and %s", a, b)
					return syscall.EIO
				}
				r, err := l.s.Resume(l.j.recs[0])
				l.conflict(r, err, CopyUnconfirmed)
				if !strings.Contains(r.Note, "the original is at "+l.conv) || !CopyLost(r) {
					t.Fatalf("the note must say where the original is: %q", r.Note)
				}
				l.holds(map[string]string{l.path: bytesX, l.conv: bytesA})
			})
		}
	}
}

// A journaled exchange whose library name now holds another file (or cannot
// be read, or is gone) is a conflict, never a success, and nothing is
// touched: the copy was seen there, so the file is a later import. It stays a
// conflict when the folder cannot be synced, because "exchanged" would be
// read as a published copy.
func TestResumeOfAJournaledExchangeNeedsTheCopyAtTheName(t *testing.T) {
	for name, tc := range map[string]struct {
		strike func(l *fakeLib)
		why    string
		want   func(l *fakeLib) map[string]string
	}{
		"foreign file": {func(l *fakeLib) { putOver(t, l.path, bytesX) }, CopyOverwritten,
			func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesX, l.conv: bytesA} }},
		"name gone": {func(l *fakeLib) { _ = os.Remove(l.path) }, CopyUnread,
			func(l *fakeLib) map[string]string { return map[string]string{l.conv: bytesA} }},
		"unreadable": {func(l *fakeLib) {
			l.s.identify = func(p string) (fsops.Identity, error) {
				if p == l.path {
					return fsops.Identity{}, fs.ErrPermission
				}
				return standInIdentify(p)
			}
		}, CopyUnread,
			func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesC, l.conv: bytesA} }},
	} {
		for _, syncFails := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				l := newFakeLib(t)
				if err := standInExchange(l.conv, l.path); err != nil {
					t.Fatal(err)
				}
				tc.strike(l)
				if syncFails {
					prev := syncDir
					t.Cleanup(func() { syncDir = prev })
					syncDir = func(string) error { return syscall.EIO }
				}
				r, err := l.s.Resume(l.record(StateExchanged))
				l.conflict(r, err, tc.why)
				if !strings.Contains(r.Note, l.conv) || !CopyLost(r) {
					t.Fatalf("the note must say where the original is: %q", r.Note)
				}
				l.holds(tc.want(l))
			})
		}
	}
}

// unreadable makes every read of the named files fail while they stay in place.
func (l *fakeLib) unreadable(names ...string) {
	l.s.identify = func(p string) (fsops.Identity, error) {
		if slices.Contains(names, p) {
			return fsops.Identity{}, fs.ErrPermission
		}
		return standInIdentify(p)
	}
}

// failSync makes every folder sync fail until the returned function is called
// (or the test ends).
func failSync(t *testing.T) (restore func()) {
	t.Helper()
	prev := syncDir
	restore = func() { syncDir = prev }
	t.Cleanup(restore)
	syncDir = func(string) error { return syscall.EIO }
	return restore
}

// The original was parked and only the final save failed, so the journal still
// says "exchanged". If the copy still holds the name, a restart finishes the
// job. If another program has replaced or moved the film since, or the name
// cannot be read, the job ends in a conflict that touches nothing and names
// the place the original is parked at.
func TestResumeAfterParkingChecksTheName(t *testing.T) {
	saves := map[string]func(l *fakeLib) (restore func()){
		"folder sync failed": func(l *fakeLib) func() { return failSync(l.t) },
		"journal write failed": func(l *fakeLib) func() {
			l.s.Journal = failingJournal{l.j, StateDone}
			return func() { l.s.Journal = l.j }
		},
	}
	for name, tc := range map[string]struct {
		strike func(l *fakeLib)
		why    string // "" = the job is finished
		want   func(l *fakeLib) map[string]string
	}{
		"copy still there": {func(*fakeLib) {}, "",
			func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesC, l.held: bytesA} }},
		"imported over": {func(l *fakeLib) { putOver(l.t, l.path, bytesX) }, CopyOverwritten,
			func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesX, l.held: bytesA} }},
		"renamed away": {func(l *fakeLib) {
			if err := os.Rename(l.path, filepath.Join(l.dir, "Renamed.mkv")); err != nil {
				l.t.Fatal(err)
			}
		}, CopyUnread,
			func(l *fakeLib) map[string]string {
				return map[string]string{filepath.Join(l.dir, "Renamed.mkv"): bytesC, l.held: bytesA}
			}},
		"unreadable": {func(l *fakeLib) { l.unreadable(l.path) }, CopyUnread,
			func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesC, l.held: bytesA} }},
		"imported over, another file at the temp name": {func(l *fakeLib) {
			putOver(l.t, l.path, bytesX)
			putOver(l.t, l.conv, "Y")
		}, CopyOverwritten,
			func(l *fakeLib) map[string]string {
				return map[string]string{l.path: bytesX, l.conv: "Y", l.held: bytesA}
			}},
	} {
		for how, fail := range saves {
			for _, syncStillFails := range []bool{false, true} {
				if tc.why == "" && syncStillFails {
					continue // the job stays open until the folder can be synced
				}
				t.Run(name+", "+how, func(t *testing.T) {
					l := newFakeLib(t)
					restore := fail(l)
					if _, err := l.replace(); !errors.Is(err, syscall.EIO) {
						t.Fatalf("the final save did not fail: %v", err)
					}
					restore()
					open := l.j.recs[len(l.j.recs)-1]
					if open.State != StateExchanged {
						t.Fatalf("journal before the restart %+v", open)
					}
					l.holds(map[string]string{l.path: bytesC, l.held: bytesA})
					tc.strike(l)
					if syncStillFails {
						failSync(t)
					}
					r, err := l.s.Resume(open)
					if last := l.j.recs[len(l.j.recs)-1]; last.State != r.State || last.Note != r.Note {
						t.Fatalf("journal ends with %+v", last)
					}
					l.holds(tc.want(l))
					if tc.why == "" {
						if err != nil || r.State != StateDone || OriginalHeld(r) {
							t.Fatalf("%v %+v", err, r)
						}
						return
					}
					if !errors.Is(err, ErrConflict) || r.State != StateConflict || !strings.HasPrefix(r.Note, tc.why) ||
						!strings.HasSuffix(r.Note, "; nothing was touched, the original is at "+l.held) {
						t.Fatalf("%v %s %q", err, r.State, r.Note)
					}
					if !OriginalHeld(r) || !CopyLost(r) {
						t.Fatalf("held %v, copy lost %v", OriginalHeld(r), CopyLost(r))
					}
				})
			}
		}
	}
}

// Where the original was parked by a link, the temp name stays a second name
// of it; the conflict names the retention name, which is the one to keep.
func TestResumeNamesTheRetentionNameOfALinkedOriginal(t *testing.T) {
	for _, gone := range []bool{false, true} {
		l := newFakeLib(t)
		if err := errors.Join(standInExchange(l.conv, l.path), os.Link(l.conv, l.held)); err != nil {
			t.Fatal(err)
		}
		want, why := map[string]string{l.conv: bytesA, l.held: bytesA}, CopyUnread
		if gone {
			if err := os.Remove(l.path); err != nil {
				t.Fatal(err)
			}
		} else {
			putOver(t, l.path, bytesX)
			want[l.path], why = bytesX, CopyOverwritten
		}
		r, err := l.s.Resume(l.record(StateExchanged))
		l.conflict(r, err, why)
		if !OriginalHeld(r) {
			t.Fatalf("note %q", r.Note)
		}
		l.holds(want)
	}
}

// The original is never said to be held where it was not recognised: gone from
// its retention name, another file there, or a name that cannot be read (the
// note then says where to look).
func TestResumeClaimsNoHeldOriginalItDidNotSee(t *testing.T) {
	for name, tc := range map[string]struct {
		strike func(l *fakeLib)
		says   bool
	}{
		"gone":         {func(l *fakeLib) { _ = os.Remove(l.held) }, false},
		"another file": {func(l *fakeLib) { putOver(l.t, l.held, "Y") }, false},
		"unreadable":   {func(l *fakeLib) { l.unreadable(l.held) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newFakeLib(t)
			if err := errors.Join(standInExchange(l.conv, l.path), standInMove(l.conv, l.held)); err != nil {
				t.Fatal(err)
			}
			putOver(t, l.path, bytesX)
			tc.strike(l)
			r, err := l.s.Resume(l.record(StateExchanged))
			l.conflict(r, err, NeitherMatches)
			if OriginalHeld(r) || strings.Contains(r.Note, "the original may be at "+l.held) != tc.says {
				t.Fatalf("held %v, note %q", OriginalHeld(r), r.Note)
			}
		})
	}
}

// An importer takes one of the two names away right before the exchange (on a
// pool its new file may land on another disk): the exchange finds no such name,
// so nothing moved, and the job ends then, not at the next start.
func TestANameGoneAtTheExchangeEndsTheJob(t *testing.T) {
	for name, tc := range map[string]struct {
		gone func(l *fakeLib) string
		why  string
		left func(l *fakeLib) map[string]string
	}{
		"the film": {func(l *fakeLib) string { return l.path }, OriginalNotVerified, func(l *fakeLib) map[string]string { return map[string]string{l.conv: bytesC} }},
		"the copy": {func(l *fakeLib) string { return l.conv }, CopyNotVerified, func(l *fakeLib) map[string]string { return map[string]string{l.path: bytesA} }},
	} {
		t.Run(name, func(t *testing.T) {
			l := newFakeLib(t)
			l.s.exchangeNames = func(string, string) error {
				if err := os.Remove(tc.gone(l)); err != nil {
					t.Fatal(err)
				}
				return syscall.ENOENT
			}
			r, err := l.replace()
			if !errors.Is(err, ErrConflict) || r.State != StateConflict || !r.Untouched || !strings.Contains(r.Note, tc.why) {
				t.Fatalf("%v %+v", err, r)
			}
			l.away(r, "", false)
			l.holds(tc.left(l))
		})
	}
	t.Run("an undo", func(t *testing.T) {
		l := newFakeLib(t)
		done, err := l.replace()
		if err != nil {
			t.Fatal(err)
		}
		l.s.exchangeNames = func(string, string) error {
			if err := os.Remove(l.path); err != nil {
				t.Fatal(err)
			}
			return syscall.ENOENT
		}
		u, err := l.s.UndoReplace("u1", done)
		if !errors.Is(err, ErrConflict) || u.State != StateConflict || !u.Untouched {
			t.Fatalf("%v %+v", err, u)
		}
		l.holds(map[string]string{l.held: bytesA})
	})
}
