package swap

// The undo and the purge of a job on a pool's member disk: both ask the pool
// where every name is first, and a purge waits until the pool was seen to serve
// the new file (docs/decisions/2026-12-18-replace-via-member-disk.md,
// condition 8).

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// onDisk2 makes the pool say that name is on /disks/2 now.
func (l *memberLib) onDisk2(name string) {
	l.refuse[l.pool(name)] = &fsops.BranchError{Name: l.pool(name), Reason: "it must be " + name + ", but mergerfs reports it on /disks/2"}
}

func (l *memberLib) noAnswer(name string) {
	l.refuse[l.pool(name)] = &fsops.BranchError{Name: l.pool(name), Reason: "mergerfs did not answer", Uncounted: true}
}

// replaced is a finished replace; what it asked and renamed is forgotten.
func (l *memberLib) replaced() Record {
	l.t.Helper()
	r, err := l.replace()
	if err != nil {
		l.t.Fatal(err)
	}
	l.renames, l.other, l.guarded = nil, nil, nil
	return r
}

// stays asserts the replace's two files are where it left them and nothing was
// renamed since.
func (l *memberLib) stays() {
	l.t.Helper()
	l.holds(map[string]string{l.path: bytesC, l.held: bytesA})
	if len(l.renames) != 0 {
		l.t.Fatalf("renamed %v", l.renames)
	}
}

func TestMemberUndoOnJournaledDisk(t *testing.T) {
	l := newMemberLib(t)
	done := l.replaced()
	u, err := l.s.UndoReplace("u1", done)
	if err != nil || u.State != StateDone || u.Untouched {
		t.Fatalf("%v %+v", err, u)
	}
	l.holds(map[string]string{l.path: bytesA, UndoneName(l.path, "a1"): bytesC})
	l.pinnedOnly()
	for _, g := range l.guarded {
		if g != [2]string{l.pool(l.path), l.path} && g != [2]string{l.pool(l.held), l.held} {
			t.Errorf("the pool was asked about %v", g)
		}
	}
	if len(l.guarded) < 2 {
		t.Fatalf("the pool was asked only %v", l.guarded)
	}
}

func TestMemberUndoCopyMovedToOtherDiskIsUntouched(t *testing.T) {
	for _, held := range []bool{false, true} {
		l := newMemberLib(t)
		done := l.replaced()
		moved, other := l.path, l.held
		if held {
			moved, other = l.held, l.path
		}
		l.onDisk2(moved)
		u, err := l.s.UndoReplace("u1", done)
		if !errors.Is(err, ErrConflict) || u.State != StateConflict || !u.Untouched {
			t.Fatalf("%v %+v", err, u)
		}
		for _, want := range []string{NotOnItsDisk, "/disks/2", l.pool(other) + " is on " + l.dir, "nothing was touched"} {
			if !strings.Contains(u.Note, want) {
				t.Errorf("%q does not say %q", u.Note, want)
			}
		}
		l.stays()
	}

	// The mover took the copy off this disk, and a restart finds the undo open.
	l := newMemberLib(t)
	done := l.replaced()
	open := Record{JobID: "u1", Op: OpUndoReplace, Undoes: "a1", State: StatePlanned, Path: l.path, Retention: l.held,
		Quarantine: UndoneName(l.path, "a1"), Original: l.orig, NewFile: l.copyID, Member: done.Member.place()}
	if err := os.Remove(l.path); err != nil {
		t.Fatal(err)
	}
	l.onDisk2(l.path)
	u, err := l.s.Resume(open)
	if !errors.Is(err, ErrConflict) || !strings.Contains(u.Note, "/disks/2") || len(l.renames) != 0 {
		t.Fatalf("%v %+v", err, u)
	}
}

// What happens between the first question and the exchange is seen too.
func TestMemberUndoChecksAgainBeforeTheExchange(t *testing.T) {
	l := newMemberLib(t)
	done := l.replaced()
	l.s.Hooks.BeforeExchange = func() { l.onDisk2(l.held) }
	u, err := l.s.UndoReplace("u1", done)
	if !errors.Is(err, ErrConflict) || !u.Untouched || !strings.Contains(u.Note, "/disks/2") {
		t.Fatalf("%v %+v", err, u)
	}
	l.stays()

	l = newMemberLib(t)
	done = l.replaced()
	l.s.Hooks.BeforeExchange = func() {
		l.onGuard = func(member string) {
			if member == l.held { // the last question
				putOver(t, l.path, bytesX)
			}
		}
	}
	u, err = l.s.UndoReplace("u1", done)
	if !errors.Is(err, ErrConflict) || !u.Untouched || len(l.renames) != 0 {
		t.Fatalf("%v %+v, renamed %v", err, u, l.renames)
	}
	l.holds(map[string]string{l.path: bytesX, l.held: bytesA})
}

// A pool that does not answer is no conflict: the undo stays open where it is
// and goes on once the pool answers.
func TestMemberUndoWithoutAnAnswerStaysOpen(t *testing.T) {
	for _, st := range []State{StatePlanned, StateExchanged} {
		l := newMemberLib(t)
		done := l.replaced()
		l.noAnswer(l.held)
		var u Record
		var err error
		if st == StatePlanned {
			u, err = l.s.UndoReplace("u1", done)
		} else {
			if err := standInExchange(l.held, l.path); err != nil {
				t.Fatal(err)
			}
			u, err = l.s.Resume(Record{JobID: "u1", Op: OpUndoReplace, Undoes: "a1", State: st, Path: l.path, Retention: l.held,
				Quarantine: UndoneName(l.path, "a1"), Original: l.orig, NewFile: l.copyID, Member: done.Member.place()})
		}
		if err == nil || errors.Is(err, ErrConflict) || u.State != st || u.Untouched || len(l.renames) != 0 {
			t.Fatalf("%s: %v %+v", st, err, u)
		}
		if last := l.j.recs[len(l.j.recs)-1]; last.State != st || !strings.Contains(last.Note, "did not answer") {
			t.Fatalf("%s: journal %+v", st, last)
		}
		clear(l.refuse)
		if u, err = l.s.Resume(u); err != nil || u.State != StateDone {
			t.Fatalf("%s: %v %+v", st, err, u)
		}
		l.holds(map[string]string{l.path: bytesA, UndoneName(l.path, "a1"): bytesC})
	}
}

// heldPurge is a pool whose replace is done and seen, with the unlink counted.
type heldPurge struct {
	*poolLib
	c        PurgeCandidate
	unlinked int
}

func newHeldPurge(t *testing.T) *heldPurge {
	t.Helper()
	withHeldUnlink(t)
	h := &heldPurge{poolLib: newPoolLib(t)}
	r := h.done()
	h.serves = bytesC
	r = h.confirm(r)
	h.c = PurgeCandidate{Kind: PurgeHeldOriginal, Job: "a1", Path: h.held, Identity: h.orig,
		Visible: h.path, VisibleIdentity: h.copyID, Member: r.Member}
	h.renames, h.other, h.guarded, h.reads, h.asked = nil, nil, nil, 0, 0
	h.s.unlinkOwned = func(string, string, fsops.Identity, fsops.DirIdentity, string, string, fsops.Identity) (fsops.Identity, error) {
		h.unlinked++
		return fsops.Identity{}, os.Remove(h.held)
	}
	return h
}

// kept asserts the purge p1 ended in st with a note that says why, and
// nothing went.
func (h *heldPurge) kept(r Record, err error, st State, why string) {
	h.t.Helper()
	want := ErrPurgeRefused
	if st == StateConflict {
		want = ErrConflict
	}
	if !errors.Is(err, want) || r.State != st || !strings.Contains(r.Note, why) || h.unlinked != 0 {
		h.t.Fatalf("unlinked %d, %v %+v", h.unlinked, err, r)
	}
	h.stays()
}

func TestMemberPurgeHeldUntilVisibilityConfirmed(t *testing.T) {
	h := newHeldPurge(t)
	pending := *h.c.Member
	pending.Visibility = VisibilityPending
	noTime := *h.c.Member
	noTime.VisibleAt = time.Time{}
	for _, m := range []*MemberRoute{&pending, &noTime, h.c.Member.place()} {
		c := h.c
		c.Member = m
		r, err := h.s.Purge("p1", c)
		h.kept(r, err, StateRefused, "not seen to serve")
	}

	// Confirmed once, but a program opened the old file again since the plan:
	// the purge reads the copy through the pool itself.
	h.serves = bytesA
	r, err := h.s.Purge("p1", h.c)
	h.kept(r, err, StateRefused, "does not serve the verified copy")

	// Stopped during that read.
	h.serves = bytesC
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.onRead = cancel
	c := h.c
	c.Ctx = ctx
	r, err = h.s.Purge("p1", c)
	h.kept(r, err, StateRefused, "stopped while")

	h.onRead, h.reads, h.other = nil, 0, nil
	if r, err = h.s.Purge("p1", h.c); err != nil || !PurgeRemoved(r) || h.unlinked != 1 || h.reads != 1 {
		t.Fatalf("%d full reads, %v %+v", h.reads, err, r)
	}
	h.holds(map[string]string{h.path: bytesC})
	h.pinnedOnly()
}

func TestMemberPurgeHeldWhenOriginalMoved(t *testing.T) {
	h := newHeldPurge(t)
	h.onDisk2(h.held)
	r, err := h.s.Purge("p1", h.c)
	h.kept(r, err, StateConflict, "/disks/2")
	if !strings.Contains(r.Note, h.pool(h.path)+" is on "+h.dir) || h.reads != 0 {
		t.Fatalf("%d full reads, %s", h.reads, r.Note)
	}

	// The copy moved, not the original.
	h = newHeldPurge(t)
	h.onDisk2(h.path)
	r, err = h.s.Purge("p1", h.c)
	h.kept(r, err, StateConflict, "/disks/2")

	// Moved while the copy was read whole.
	h = newHeldPurge(t)
	h.onRead = func() { h.onDisk2(h.held) }
	r, err = h.s.Purge("p1", h.c)
	h.kept(r, err, StateConflict, "/disks/2")

	// No answer is a refusal, and the next run decides again.
	h = newHeldPurge(t)
	h.noAnswer(h.held)
	r, err = h.s.Purge("p1", h.c)
	h.kept(r, err, StateRefused, "did not answer")

	// Gone from this disk: on another one it is a conflict, nowhere it is gone.
	h = newHeldPurge(t)
	if err := os.Remove(h.held); err != nil {
		t.Fatal(err)
	}
	h.onDisk2(h.held)
	if r, err = h.s.Purge("p1", h.c); !errors.Is(err, ErrConflict) || !strings.Contains(r.Note, "/disks/2") {
		t.Fatalf("%v %+v", err, r)
	}
	h.noAnswer(h.held)
	if r, err = h.s.Purge("p2", h.c); !errors.Is(err, fsops.ErrNameGone) || r.JobID != "" || h.unlinked != 0 {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestPoolPlaces(t *testing.T) {
	r := Record{Member: &MemberRoute{PoolDir: "/pool/films", Branch: "/disks/1"}}
	r.Member.VisibleAt = exT0
	ok := func(string, string) error { return nil }
	if why, moved := PoolPlaces(r, ok, "/disks/1/films/A.mkv", ""); why != "" || moved {
		t.Fatalf("%q %v", why, moved)
	}
	other := func(string, string) error { return fs.ErrPermission }
	if why, moved := PoolPlaces(r, other, "/disks/1/films/A.mkv"); !strings.Contains(why, "/pool/films/A.mkv") || moved {
		t.Fatalf("%q %v", why, moved)
	}

	// The clock of a copy on a member disk.
	r.ExchangedAt = exT0.AddDate(0, 0, -1)
	if at := ServedSince(r); !at.IsZero() {
		t.Fatalf("not confirmed, served since %v", at)
	}
	r.Member.Visibility = VisibilityConfirmed
	if at := ServedSince(r); !at.Equal(exT0) {
		t.Fatalf("served since %v", at)
	}
	r.Member = nil
	if at := ServedSince(r); !at.Equal(r.ExchangedAt) {
		t.Fatalf("served since %v", at)
	}
}
