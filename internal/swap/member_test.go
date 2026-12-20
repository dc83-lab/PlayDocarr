package swap

// A replace on a pool's member disk: every name is reached through the pinned
// folder, the pool is asked right before the exchange, and a folder that
// changed is touched by nobody. Stand-ins as in published_check_test.go; the
// pinned folder is a second path to the same folder, so a test can tell what
// used the pin. member_linux_test.go repeats the main cases with a real one.

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

type fakePin struct {
	via     string
	changed error
}

func (p *fakePin) ID() fsops.DirIdentity { return fsops.DirIdentity{Device: 7, Inode: 9} }
func (p *fakePin) Recheck() error        { return p.changed }
func (p *fakePin) Path(base string) string {
	if base == "" {
		return filepath.Join(p.via, "no", "such", "name")
	}
	return filepath.Join(p.via, base)
}

// memberIdentify is standInIdentify with the link count and a token.
func memberIdentify(p string) (fsops.Identity, error) {
	id, err := standInIdentify(p)
	if err != nil {
		return id, err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return id, err
	}
	id.Links, id.Token = uint64(fi.Sys().(*syscall.Stat_t).Nlink), "ab12" //nolint:unconvert
	return id, nil
}

// memberLib is a fakeLib on a pool's disk.
type memberLib struct {
	*fakeLib
	pin     *fakePin
	route   MemberRoute
	renames []string            // every name handed to an exchange, a move or a link
	other   []string            // every name handed to a read or a folder sync
	guarded [][2]string         // what the pool was asked
	refuse  map[string]error    // the pool's refusals, by pool name
	onGuard func(member string) // another program's act while the pool answers
	pinErr  error
	open    int // pins not released yet
}

const testPoolDir = "/pool/films/Film (2020)"

func newMemberLib(t *testing.T) *memberLib {
	t.Helper()
	l := &memberLib{fakeLib: newFakeLib(t), pin: &fakePin{via: filepath.Join(t.TempDir(), "pinned")}, refuse: map[string]error{}}
	if err := os.Symlink(l.dir, l.pin.via); err != nil {
		t.Fatal(err)
	}
	l.route = MemberRoute{PoolDir: testPoolDir, Branch: l.dir, DirID: l.pin.ID(),
		PoolOriginal: fsops.Identity{Device: 50, Inode: 60, Size: 10, MTimeNanos: 1, SampleHash: "a"}}
	var errA, errC error
	l.orig, errA = memberIdentify(l.path)
	l.copyID, errC = memberIdentify(l.conv)
	if err := errors.Join(errA, errC); err != nil {
		t.Fatal(err)
	}
	l.copyID.FullHash = "full"
	prev := syncDir
	t.Cleanup(func() { syncDir = prev })
	syncDir = func(d string) error { l.other = append(l.other, d); return nil }
	l.s = &Swapper{Journal: l.j,
		MoveNoReplace: func(a, b string) error { l.renames = append(l.renames, a, b); return standInMove(a, b) },
		exchangeNames: func(a, b string) error { l.renames = append(l.renames, a, b); return standInExchange(a, b) },
		linkNoReplace: func(a, b string) error { l.renames = append(l.renames, a, b); return os.Link(a, b) },
		identify:      func(p string) (fsops.Identity, error) { l.other = append(l.other, p); return memberIdentify(p) },
		pinFolder: func(dir string, want fsops.DirIdentity) (pinnedFolder, func() error, error) {
			if dir != l.dir || want != l.route.DirID {
				t.Errorf("pinned %s as %+v", dir, want)
			}
			if l.pinErr != nil {
				return nil, nil, l.pinErr
			}
			l.open++
			return l.pin, func() error { l.open--; return nil }, nil
		},
		poolGuard: func(pool, member string) error {
			l.guarded = append(l.guarded, [2]string{pool, member})
			if l.onGuard != nil {
				l.onGuard(member)
			}
			return l.refuse[pool]
		},
	}
	t.Cleanup(func() {
		if l.open != 0 {
			t.Errorf("%d pinned folders were not let go", l.open)
		}
	})
	return l
}

func (l *memberLib) replace() (Record, error) {
	return l.s.ReplaceOnMember("a1", l.path, l.conv, l.orig, l.copyID, l.route)
}

func (l *memberLib) record(st State) Record {
	r := l.fakeLib.record(st)
	r.Member = l.route.place()
	return r
}

// seenByPool is the route m once the pool was seen to serve its file.
func seenByPool(m *MemberRoute) *MemberRoute {
	c := *m
	c.Visibility, c.VisibleAt = VisibilityConfirmed, exT0.Add(time.Hour)
	return &c
}

// pinnedOnly asserts every name went through the pin.
func (l *memberLib) pinnedOnly() {
	l.t.Helper()
	for _, p := range slices.Concat(l.renames, l.other) {
		if p != l.pin.via && filepath.Dir(p) != l.pin.via {
			l.t.Errorf("%s was not reached through the pinned folder", p)
		}
	}
}

// untouched asserts both files hold their names and nothing was renamed.
func (l *memberLib) untouched() {
	l.t.Helper()
	l.holds(map[string]string{l.path: bytesA, l.conv: bytesC})
	if len(l.renames) != 0 {
		l.t.Fatalf("renamed %v", l.renames)
	}
}

func (l *memberLib) pool(name string) string { return filepath.Join(testPoolDir, filepath.Base(name)) }

func TestMemberReplaceUsesPinnedPathsOnly(t *testing.T) {
	l := newMemberLib(t)
	ticking(l.s)
	r, err := l.replace()
	if err != nil || r.State != StateDone {
		t.Fatalf("%v %+v", err, r)
	}
	l.holds(map[string]string{l.path: bytesC, l.held: bytesA})
	l.pinnedOnly()
	if len(l.renames) != 4 || !slices.Contains(l.other, l.pin.via) {
		t.Fatalf("renames %v, reads and syncs %v", l.renames, l.other)
	}
	if want := [][2]string{{l.pool(l.path), l.path}, {l.pool(l.conv), l.conv}}; !slices.Equal(l.guarded, want) {
		t.Fatalf("the pool was asked %v, want %v", l.guarded, want)
	}
	// The journal names the disk, and the pool beside it.
	if r.Path != l.path || PoolName(r, r.Retention) != l.pool(l.held) || PoolName(r, "") != "" {
		t.Fatalf("%+v", r)
	}
	planned, exchanged, done := l.j.recs[0].Member, l.j.recs[1], l.j.recs[2]
	if planned == nil || planned.Visibility != "" || !planned.PendingSince.IsZero() {
		t.Fatalf("the planned record's route: %+v", planned)
	}
	if exchanged.State != StateExchanged || exchanged.Member.Visibility != VisibilityPending ||
		!exchanged.Member.PendingSince.Equal(exchanged.ExchangedAt) || exchanged.Member.PoolOriginal != l.route.PoolOriginal {
		t.Fatalf("exchanged: %+v", exchanged.Member)
	}
	if *done.Member != *exchanged.Member {
		t.Fatalf("done moved the pending clock: %+v", done.Member)
	}
}

func TestMemberReplaceRefusedWhenGuardFails(t *testing.T) {
	for _, conv := range []bool{false, true} {
		l := newMemberLib(t)
		name := l.path
		if conv {
			name = l.conv
		}
		l.refuse[l.pool(name)] = &fsops.BranchError{Name: l.pool(name), Reason: "it is on /disks/2 too"}
		r, err := l.replace()
		if err == nil || errors.Is(err, ErrConflict) || r.State != StateRefused || !r.Untouched || !strings.Contains(r.Note, "/disks/2") {
			t.Fatalf("%v %+v", err, r)
		}
		if l.j.recs[len(l.j.recs)-1].State != StateRefused || r.Member.Visibility != "" {
			t.Fatalf("journal %+v", l.j.recs)
		}
		l.untouched()
	}
}

func TestMemberReplaceRefusedWhenFolderMovesBeforeTheExchange(t *testing.T) {
	l := newMemberLib(t)
	l.pin.changed = &fsops.MismatchError{Name: l.dir, Reason: "folder is not the recorded one"}
	r, err := l.replace()
	if err == nil || r.State != StateRefused || !r.Untouched || len(l.guarded) != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	l.untouched()
}

func TestMemberReplaceRefusedWhenCopyHasTwoLinks(t *testing.T) {
	l := newMemberLib(t)
	second := filepath.Join(t.TempDir(), "second")
	if err := os.Link(l.conv, second); err != nil {
		t.Fatal(err)
	}
	r, err := l.replace()
	if err == nil || r.State != StateRefused || !strings.Contains(r.Note, "2 names") {
		t.Fatalf("%v %+v", err, r)
	}
	l.untouched()

	// A second name of the original is no reason to refuse.
	l = newMemberLib(t)
	if err := os.Link(l.path, filepath.Join(t.TempDir(), "second")); err != nil {
		t.Fatal(err)
	}
	if r, err := l.replace(); err != nil || r.State != StateDone {
		t.Fatalf("%v %+v", err, r)
	}
}

// What changes while the pool answers is seen before the exchange, not after.
func TestMemberReplaceChecksIdentitiesAfterThePoolAnswered(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		l := newMemberLib(t)
		name, why := l.path, OriginalNotVerified
		if foreign {
			name, why = l.conv, CopyNotVerified
		}
		l.onGuard = func(member string) {
			if member == l.conv { // the last question
				putOver(t, name, bytesX)
			}
		}
		r, err := l.replace()
		l.conflict(r, err, why)
		if !r.Untouched || len(l.renames) != 0 {
			t.Fatalf("renamed %v, %+v", l.renames, r)
		}
	}
	l := newMemberLib(t)
	l.s.identify = func(p string) (fsops.Identity, error) {
		id, err := memberIdentify(p)
		id.Token = "other"
		return id, err
	}
	r, err := l.replace()
	l.conflict(r, err, CopyNotVerified)
	l.untouched()
}

func TestMemberReplaceResumeEachStateOnMember(t *testing.T) {
	for name, tc := range map[string]struct {
		st     State
		before func(l *memberLib) error
	}{
		"planned, nothing moved": {StatePlanned, func(*memberLib) error { return nil }},
		"planned, exchanged":     {StatePlanned, func(l *memberLib) error { return standInExchange(l.conv, l.path) }},
		"exchanged":              {StateExchanged, func(l *memberLib) error { return standInExchange(l.conv, l.path) }},
		"planned, parked": {StatePlanned, func(l *memberLib) error {
			return errors.Join(standInExchange(l.conv, l.path), os.Rename(l.conv, l.held))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			l := newMemberLib(t)
			ticking(l.s)
			if err := tc.before(l); err != nil {
				t.Fatal(err)
			}
			open := l.record(tc.st)
			if tc.st == StateExchanged {
				open.ExchangedAt = exT0.Add(-time.Hour)
				startVisibility(&open, open.ExchangedAt)
			}
			r, err := l.s.Resume(open)
			if err != nil || r.State != StateDone || r.Member.Visibility != VisibilityPending || !r.Member.PendingSince.Equal(r.ExchangedAt) {
				t.Fatalf("%v %+v %+v", err, r, r.Member)
			}
			l.holds(map[string]string{l.path: bytesC, l.held: bytesA})
			l.pinnedOnly()
		})
	}
}

func TestMemberReplaceFolderChangedIsUntouchedConflict(t *testing.T) {
	other := &fsops.MismatchError{Name: "/disks/1/films", Reason: "folder is not the recorded one"}
	l := newMemberLib(t)
	l.pinErr = other
	done := l.record(StateDone)
	for name, run := range map[string]func() (Record, error){
		"replace": l.replace,
		"undo":    func() (Record, error) { return l.s.UndoReplace("u1", done) },
		"purge": func() (Record, error) {
			return l.s.Purge("p1", PurgeCandidate{Kind: PurgeReleasedOriginal, Job: "a1", Path: l.held, Identity: l.orig,
				Visible: l.path, VisibleIdentity: l.copyID, Member: done.Member})
		},
		"resume": func() (Record, error) { return l.s.Resume(l.record(StateExchanged)) },
	} {
		r, err := run()
		if !errors.Is(err, ErrConflict) || r.State != StateConflict || !strings.HasPrefix(r.Note, FolderChanged) {
			t.Fatalf("%s: %v %+v", name, err, r)
		}
		// An earlier run of a resumed job may have moved its files, so the
		// record must stay the way back to the original.
		if resumed := name == "resume"; r.Untouched == resumed || OriginalAway(r) != resumed {
			t.Fatalf("%s: %+v", name, r)
		}
		if last := l.j.recs[len(l.j.recs)-1]; last.State != StateConflict || last.Note != r.Note {
			t.Fatalf("%s: journal %+v", name, last)
		}
	}
	l.untouched()

	// A resumed job's conflict names where its original may be.
	l = newMemberLib(t)
	l.pinErr = other
	if r, _ := l.s.Resume(l.record(StateExchanged)); !strings.Contains(r.Note, r.Retention) || !strings.Contains(r.Note, r.Converted) {
		t.Fatalf("note %q", r.Note)
	}

	// No folder at all looks like a disk not mounted yet: a begun job stays
	// open, and is finished once the disk is back.
	l = newMemberLib(t)
	l.pinErr = &fsops.MismatchError{Name: "/disks/1/films", Reason: "no such directory", Absent: true}
	for _, st := range []State{StatePlanned, StateExchanged} {
		if r, err := l.s.Resume(l.record(st)); err == nil || errors.Is(err, ErrConflict) || r.State != st || len(l.j.recs) != 0 {
			t.Fatalf("%v %+v, journal %+v", err, r, l.j.recs)
		}
	}
	l.pinErr = nil
	if r, err := l.s.Resume(l.record(StatePlanned)); err != nil || r.State != StateDone {
		t.Fatalf("%v %+v", err, r)
	}

	// A folder that only could not be opened is no answer: try again later.
	l = newMemberLib(t)
	l.pinErr = fs.ErrPermission
	if r, err := l.replace(); err == nil || errors.Is(err, ErrConflict) || r.JobID != "" {
		t.Fatalf("%v %+v", err, r)
	}
	if r, err := l.s.Resume(l.record(StatePlanned)); err == nil || r.State != StatePlanned {
		t.Fatalf("%v %+v", err, r)
	}
	if len(l.j.recs) != 0 {
		t.Fatalf("journal %+v", l.j.recs)
	}
	l.untouched()
}

func TestMemberUndoReplaceUsesPinnedPathsOnly(t *testing.T) {
	l := newMemberLib(t)
	done, err := l.replace()
	if err != nil {
		t.Fatal(err)
	}
	u, err := l.s.UndoReplace("u1", done)
	if err != nil || u.State != StateDone || u.Member == nil || u.Member.Visibility != VisibilityPending || !u.ExchangedAt.IsZero() {
		t.Fatalf("%v %+v", err, u)
	}
	l.holds(map[string]string{l.path: bytesA, UndoneName(l.path, "a1"): bytesC})
	l.pinnedOnly()
}

func TestMemberPurgeUsesPinnedPathsOnly(t *testing.T) {
	l := newMemberLib(t)
	done, err := l.replace()
	if err != nil {
		t.Fatal(err)
	}
	l.s.unlinkOwned = func(dir, base string, _ fsops.Identity, id fsops.DirIdentity, _, visible string, _ fsops.Identity) (fsops.Identity, error) {
		if dir != l.pin.via || base != filepath.Base(l.held) || visible != filepath.Base(l.path) || id != l.pin.ID() {
			t.Errorf("unlink of %s in %s (%+v), visible %s", base, dir, id, visible)
		}
		return fsops.Identity{}, nil
	}
	r, err := l.s.Purge("p1", PurgeCandidate{Kind: PurgeReleasedOriginal, Job: "a1", Path: l.held, Identity: l.orig,
		Visible: l.path, VisibleIdentity: l.copyID, Member: seenByPool(done.Member)})
	if err != nil || r.State != StateDone || r.Dir == nil || *r.Dir != l.pin.ID() || r.Member == nil {
		t.Fatalf("%v %+v", err, r)
	}
	l.pinnedOnly()
}

// A file on a member disk keeps the strict check after a renumbering.
func TestMemberJobIsNeverRebound(t *testing.T) {
	l := newMemberLib(t)
	l.s.Audit = func(RebindNote) error { return nil }
	l.s.rebindName = func(fsops.Identity, string) (fsops.Identity, bool, string) {
		t.Error("a rebind was asked")
		return fsops.Identity{}, true, ""
	}
	r := l.record(StateDone)
	if _, ok, why, err := l.s.rebind(&r, stepUndoMove, l.path, l.orig); ok || err != nil || why != onlyStrictOnMember {
		t.Fatalf("%v %q %v", ok, why, err)
	}
	if why := driftPurgeWhy(PurgeCandidate{Kind: PurgeUndoneCopy, Job: "a1", Member: r.Member}, l.orig); why != onlyStrictOnMember {
		t.Fatal(why)
	}
	r.Op, r.State = OpKeepBoth, StatePlanned
	if _, err := l.s.Resume(r); err == nil {
		t.Fatal("a side-by-side copy was resumed on a pool's disk")
	}
}

func TestMemberReplaceRefusesWhatItCannotFollow(t *testing.T) {
	for name, change := range map[string]func(l *memberLib, job *string){
		"no token":                func(l *memberLib, _ *string) { l.copyID.Token = "" },
		"no full hash":            func(l *memberLib, _ *string) { l.copyID.FullHash = "" },
		"after a side-by-side":    func(_ *memberLib, job *string) { *job = LaterReplaceJob("a1") },
		"the pool as the disk":    func(l *memberLib, _ *string) { l.route.PoolDir = l.dir },
		"another disk":            func(l *memberLib, _ *string) { l.route.Branch = "/disks/2" },
		"another film's folder":   func(l *memberLib, _ *string) { l.route.Branch = filepath.Dir(l.dir) },
		"folder not recorded":     func(l *memberLib, _ *string) { l.route.DirID = fsops.DirIdentity{} },
		"pool file not recorded":  func(l *memberLib, _ *string) { l.route.PoolOriginal = fsops.Identity{} },
		"pool folder is relative": func(l *memberLib, _ *string) { l.route.PoolDir = "films" },
	} {
		t.Run(name, func(t *testing.T) {
			l, job := newMemberLib(t), "a1"
			change(l, &job)
			r, err := l.s.ReplaceOnMember(job, l.path, l.conv, l.orig, l.copyID, l.route)
			if err == nil || r.JobID != "" || len(l.j.recs) != 0 {
				t.Fatalf("%v %+v", err, l.j.recs)
			}
			l.untouched()
		})
	}
}

// A person reads the disk's path, never the descriptor's, and what the error
// is survives the rewording.
func TestMemberErrorsNameTheDisk(t *testing.T) {
	l := newMemberLib(t)
	if err := os.Remove(l.path); err != nil {
		t.Fatal(err)
	}
	on, done, err := l.s.onMember(&l.route, l.path)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	_, err = on.identifyName(l.path)
	if !errors.Is(err, fs.ErrNotExist) || strings.Contains(err.Error(), l.pin.via) || !strings.Contains(err.Error(), l.path) {
		t.Fatal(err)
	}
	if err := on.move(l.conv, filepath.Join(t.TempDir(), "elsewhere")); err == nil {
		t.Fatal("moved out of the pinned folder")
	}
}

// Records and calls without a route never ask the pool or pin a folder.
func TestPlainRecordsUnchanged(t *testing.T) {
	l := newMemberLib(t)
	var got []string
	l.s.exchangeNames = func(a, b string) error { got = append(got, a, b); return standInExchange(a, b) }
	l.s.pinFolder = func(string, fsops.DirIdentity) (pinnedFolder, func() error, error) {
		t.Error("a folder was pinned")
		return nil, nil, fs.ErrInvalid
	}
	r, err := l.s.Replace("a1", l.path, l.conv, l.orig, l.copyID)
	if err != nil || r.State != StateDone || r.Member != nil || len(l.guarded) != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	if !slices.Equal(got, []string{l.conv, l.path}) || PoolName(r, r.Path) != l.path {
		t.Fatalf("exchanged %v", got)
	}
	u, err := l.s.UndoReplace("u1", r)
	if err != nil || u.Member != nil {
		t.Fatalf("%v %+v", err, u)
	}
	want := map[string]string{l.path: bytesA, UndoneName(l.path, "a1"): bytesC}
	l.holds(maps.Clone(want))
}
