package purge

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

const (
	root   = "/lib"
	pubJob = "f1-1"
	undoID = "f1-1-undo-a"
)

var (
	t0      = time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	day     = 24 * time.Hour
	source  = "/lib/Film (2020)/Film (2020).mkv"
	sibling = "/lib/Film (2020)/Film (2020) - fixed.mkv"
	copyID  = fsops.Identity{Device: 1, Inode: 7, Size: 4 << 30, MTimeNanos: 99, SampleHash: "abc"}
	origID  = fsops.Identity{Device: 1, Inode: 3, Size: 5 << 30, MTimeNanos: 11, SampleHash: "def"}
)

func partial(t *testing.T) string {
	t.Helper()
	p, err := fix.PartialPath(sibling, pubJob)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func hidden() string { return swap.UndoneName(sibling, pubJob) }

func pubRec(t *testing.T) swap.Record {
	return swap.Record{JobID: pubJob, Op: swap.OpKeepBoth, Path: sibling, Converted: partial(t),
		NewFile: copyID, State: swap.StateDone, UpdatedAt: t0.Add(-day)}
}

func undoRec(t *testing.T) swap.Record {
	return swap.Record{JobID: undoID, Op: swap.OpUndoKeepBoth, Undoes: pubJob, Path: sibling,
		Quarantine: hidden(), Converted: partial(t), Source: source, NewFile: copyID,
		State: swap.StateDone, UpdatedAt: t0}
}

func undoneFix() Fix { return Fix{ID: "f1", State: FixUndone, JobID: pubJob, UndoneAt: t0} }

// scene is an undone copy on a 14-day library, 15 days after the undo, with
// the given names on disk.
type scene struct {
	in   Input
	disk map[string]bool
}

func newScene(t *testing.T, names ...string) *scene {
	s := &scene{disk: map[string]bool{}}
	for _, n := range names {
		s.disk[n] = true
	}
	s.in = Input{
		Journal:       []swap.Record{pubRec(t), undoRec(t)},
		Fixes:         []Fix{undoneFix()},
		Roots:         []string{root},
		RetentionDays: map[string]int{root: 14},
		Now:           t0.Add(15 * day),
		Exists:        func(p string) (bool, error) { return s.disk[p], nil },
	}
	return s
}

func plan(t *testing.T, in Input) []Candidate {
	t.Helper()
	got, err := Plan(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range got {
		checkNeverTouches(t, c)
	}
	return got
}

// checkNeverTouches: no listed name is ever a visible copy, an original or a
// quarantine name, and only an eligible item carries an eligible kind.
func checkNeverTouches(t *testing.T, c Candidate) {
	t.Helper()
	if c.Name == "" {
		return
	}
	b := filepath.Base(c.Name)
	switch {
	case !strings.HasPrefix(b, "."):
		t.Errorf("listed a visible name %s", c.Name)
	case c.Name == sibling || c.Name == source:
		t.Errorf("listed the copy's or the original's name %s", c.Name)
	case strings.Contains(b, ".dpd-quarantine-"):
		t.Errorf("listed a quarantine name %s", c.Name)
	}
	listOnly := c.Kind.ListOnly() && !(c.Kind == swap.PurgeHeldOriginal && heldOriginalPurgeOn)
	if c.State == Eligible && (listOnly || c.Kind == KindLiveSecondName || c.Kind == KindKeptCopy) {
		t.Errorf("%s of kind %s is eligible", c.Name, c.Kind)
	}
}

func one(t *testing.T, got []Candidate) Candidate {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("want one item, got %d: %+v", len(got), got)
	}
	return got[0]
}

func TestUndoneCopyRoutes(t *testing.T) {
	cases := []struct {
		name  string
		disk  []string
		kinds []swap.PurgeKind
		names []string
		keeps []string
	}{
		{"rename root: the undone name", []string{hidden()}, []swap.PurgeKind{swap.PurgeUndoneCopy}, []string{hidden()}, []string{""}},
		{"link-only root: the partial name is the copy's only name", []string{partial(t)},
			[]swap.PurgeKind{swap.PurgeUndoneCopyLinkOnly}, []string{partial(t)}, []string{""}},
		{"both names: the second name goes first, the undone name stays for it", []string{hidden(), partial(t)},
			[]swap.PurgeKind{swap.PurgeSecondName, swap.PurgeUndoneCopy}, []string{partial(t), hidden()}, []string{hidden(), ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := plan(t, newScene(t, tc.disk...).in)
			if len(got) != len(tc.kinds) {
				t.Fatalf("got %d items, want %d: %+v", len(got), len(tc.kinds), got)
			}
			for i, c := range got {
				if c.Kind != tc.kinds[i] || c.Name != tc.names[i] || c.Keep != tc.keeps[i] {
					t.Errorf("item %d = %s %s keep %q, want %s %s keep %q", i, c.Kind, c.Name, c.Keep, tc.kinds[i], tc.names[i], tc.keeps[i])
				}
				if c.State != Eligible {
					t.Errorf("item %d is %s (%s), want eligible", i, c.State, c.Reason)
				}
				if c.FixID != "f1" || c.Job != pubJob || c.Root != root || c.Size != copyID.Size || c.Identity != copyID {
					t.Errorf("item %d fields: %+v", i, c)
				}
				if !c.Since.Equal(t0) || !c.EligibleAt.Equal(t0.Add(14*day)) {
					t.Errorf("item %d since %v eligible %v", i, c.Since, c.EligibleAt)
				}
				sc := c.Swap()
				if sc.Kind != c.Kind || sc.Job != pubJob || sc.Path != c.Name || sc.Keep != c.Keep || sc.Identity != copyID {
					t.Errorf("Swap() = %+v", sc)
				}
			}
		})
	}
}

func TestUndoneCopyStates(t *testing.T) {
	cases := []struct {
		name   string
		edit   func(t *testing.T, s *scene)
		want   State
		reason string
	}{
		{"before the retention days pass", func(t *testing.T, s *scene) { s.in.Now = t0.Add(13 * day) }, Waiting, "eligible at"},
		{"exactly at the retention days", func(t *testing.T, s *scene) { s.in.Now = t0.Add(14 * day) }, Eligible, ""},
		{"counted from the later fix undone time", func(t *testing.T, s *scene) {
			s.in.Fixes[0].UndoneAt = t0.Add(5 * day)
		}, Waiting, "2026-12-20"},
		{"counted from the later undo record time", func(t *testing.T, s *scene) {
			s.in.Fixes[0].UndoneAt = t0.Add(-3 * day)
			s.in.Journal[1].UpdatedAt = t0.Add(2 * day)
		}, Waiting, "2026-12-17"},
		{"the library's own retention days", func(t *testing.T, s *scene) { s.in.RetentionDays[root] = 30 }, Waiting, "kept 30 days"},
		{"retention unknown", func(t *testing.T, s *scene) { s.in.RetentionDays = nil }, Waiting, "not known"},
		{"retention negative", func(t *testing.T, s *scene) { s.in.RetentionDays[root] = -1 }, Waiting, "not known"},
		{"retention 0: eligible at the undo itself", func(t *testing.T, s *scene) {
			s.in.RetentionDays[root], s.in.Now = 0, t0
		}, Eligible, "no days"},
		{"retention 0 still counts from the later undone time", func(t *testing.T, s *scene) {
			s.in.RetentionDays[root], s.in.Now = 0, t0
			s.in.Fixes[0].UndoneAt = t0.Add(time.Minute)
		}, Waiting, "eligible at"},
		{"name cannot be read", func(t *testing.T, s *scene) {
			s.in.Exists = func(string) (bool, error) { return false, errors.New("io") }
		}, Waiting, "cannot be read"},
		{"undo unfinished", func(t *testing.T, s *scene) { s.in.Journal[1].State = swap.StatePlanned }, Waiting, "unfinished"},
		{"no undo in the journal", func(t *testing.T, s *scene) { s.in.Journal = s.in.Journal[:1] }, NeedsPerson, "no finished undo"},
		{"undo refused only, never retried", func(t *testing.T, s *scene) { s.in.Journal[1].State = swap.StateRefused }, NeedsPerson, "no finished undo"},
		{"no publication", func(t *testing.T, s *scene) { s.in.Journal = s.in.Journal[1:] }, NeedsPerson, "no finished side-by-side"},
		{"fix still done in the store", func(t *testing.T, s *scene) { s.in.Fixes[0].State = FixDone }, Waiting, "not recorded as undone"},
		{"undo journaled another hidden name", func(t *testing.T, s *scene) {
			s.in.Journal[1].Quarantine = "/lib/Film (2020)/.other.dpd-undone-f1-1"
		}, NeedsPerson, "not \""},
		{"undone name differs by one byte", func(t *testing.T, s *scene) {
			s.in.Journal[1].Quarantine = hidden() + " "
		}, NeedsPerson, "never purged"},
		{"publication journaled another partial name", func(t *testing.T, s *scene) {
			s.in.Journal[0].Converted = "/lib/Film (2020)/.x.f1-1.dpd-partial"
			s.in.Journal[1].Converted = s.in.Journal[0].Converted
		}, NeedsPerson, "partial name"},
		{"undo carries another partial name", func(t *testing.T, s *scene) {
			s.in.Journal[1].Converted = "/lib/Film (2020)/.x.f1-1.dpd-partial"
		}, NeedsPerson, "partial name"},
		{"copy outside every configured root", func(t *testing.T, s *scene) { s.in.Roots = []string{"/other"} }, NeedsPerson, "not under a configured library root"},
		{"root configured as a prefix only", func(t *testing.T, s *scene) { s.in.Roots = []string{"/li"} }, NeedsPerson, "not under a configured library root"},
		{"unfinished record on the same file", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f9-1", Op: swap.OpKeepBoth, Path: sibling,
				Converted: "/lib/Film (2020)/.Film (2020) - fixed.mkv.f9-1.dpd-partial", State: swap.StatePlanned})
		}, Waiting, "job f9-1 (keep_both) on this file is unfinished"},
		{"conflict record on the same file", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f9-1", Op: swap.OpKeepBoth, Path: sibling, State: swap.StateConflict})
		}, NeedsPerson, "ended in conflict"},
		{"refused record on the same file", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f9-1", Op: swap.OpKeepBoth, Path: sibling,
				State: swap.StateRefused, UpdatedAt: t0.Add(-time.Hour)})
		}, NeedsPerson, "was refused"},
		{"an undo refused, then retried and done: offered for deletion", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f1-1-undo-b", Op: swap.OpUndoKeepBoth, Undoes: pubJob,
				Path: sibling, Quarantine: hidden(), Source: source, State: swap.StateRefused, UpdatedAt: t0.Add(-time.Hour)})
		}, Eligible, ""},
		{"an undo refused after the done undo still blocks", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f1-1-undo-b", Op: swap.OpUndoKeepBoth, Undoes: pubJob,
				Path: sibling, State: swap.StateRefused, UpdatedAt: t0.Add(time.Hour)})
		}, NeedsPerson, "was refused"},
		{"an undo refused at the done undo's own time still blocks", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f1-1-undo-b", Op: swap.OpUndoKeepBoth, Undoes: pubJob,
				Path: sibling, State: swap.StateRefused, UpdatedAt: t0})
		}, NeedsPerson, "was refused"},
		{"a refused undo of another publication on the same file still blocks", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f9-1-undo-a", Op: swap.OpUndoKeepBoth, Undoes: "f9-1",
				Path: sibling, State: swap.StateRefused, UpdatedAt: t0.Add(-time.Hour)})
		}, NeedsPerson, "job f9-1-undo-a (undo_keep_both) on this file was refused"},
		{"an undo conflict that touched nothing, then retried and done: offered for deletion", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f1-1-undo-b", Op: swap.OpUndoKeepBoth, Undoes: pubJob,
				Path: sibling, Quarantine: hidden(), Source: source, State: swap.StateConflict, Untouched: true, UpdatedAt: t0.Add(-time.Hour)})
		}, Eligible, ""},
		{"an undo conflict without the untouched mark still blocks", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f1-1-undo-b", Op: swap.OpUndoKeepBoth, Undoes: pubJob,
				Path: sibling, State: swap.StateConflict, UpdatedAt: t0.Add(-time.Hour)})
		}, NeedsPerson, "ended in conflict"},
		{"an untouched undo conflict after the done undo still blocks", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f1-1-undo-b", Op: swap.OpUndoKeepBoth, Undoes: pubJob,
				Path: sibling, State: swap.StateConflict, Untouched: true, UpdatedAt: t0.Add(time.Hour)})
		}, NeedsPerson, "ended in conflict"},
		{"an untouched undo conflict of another publication still blocks", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f9-1-undo-a", Op: swap.OpUndoKeepBoth, Undoes: "f9-1",
				Path: sibling, State: swap.StateConflict, Untouched: true, UpdatedAt: t0.Add(-time.Hour)})
		}, NeedsPerson, "ended in conflict"},
		{"earlier purge conflict", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "p1", Op: swap.OpPurge, Purges: pubJob,
				Kind: swap.PurgeUndoneCopy, Path: hidden(), State: swap.StateConflict})
		}, NeedsPerson, "stopped at a conflict"},
		{"unfinished purge of the name", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "p1", Op: swap.OpPurge, Purges: pubJob,
				Kind: swap.PurgeUndoneCopy, Path: hidden(), State: swap.StatePlanned})
		}, Waiting, "job p1 (purge) on this file is unfinished"},
		{"a refused purge does not block", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "p1", Op: swap.OpPurge, Purges: pubJob,
				Kind: swap.PurgeUndoneCopy, Path: hidden(), State: swap.StateRefused})
		}, Eligible, ""},
		{"a finished record of another copy elsewhere does not block", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f8-1", Op: swap.OpKeepBoth,
				Path: "/lib/Other/Other - fixed.mkv", State: swap.StateConflict})
		}, Eligible, ""},
		{"a file is back under a name a purge removed", func(t *testing.T, s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "p1", Op: swap.OpPurge, Purges: pubJob,
				Kind: swap.PurgeUndoneCopy, Path: hidden(), State: swap.StateDone})
		}, NeedsPerson, "again after purge job p1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newScene(t, hidden())
			tc.edit(t, s)
			var copies []Candidate
			for _, c := range plan(t, s.in) {
				if c.Kind != swap.PurgeHeldOriginal { // a replace record is also listed as one
					copies = append(copies, c)
				}
			}
			c := one(t, copies)
			if c.State != tc.want || !strings.Contains(c.Reason, tc.reason) {
				t.Errorf("state %s (%s), want %s containing %q", c.State, c.Reason, tc.want, tc.reason)
			}
			if c.State != Eligible && c.State != Waiting && !c.EligibleAt.IsZero() {
				t.Errorf("a %s item carries eligible_at %v", c.State, c.EligibleAt)
			}
		})
	}
}

func TestBothNamesShareTheChainState(t *testing.T) {
	s := newScene(t, hidden(), partial(t))
	s.in.Journal = append(s.in.Journal, swap.Record{JobID: "p1", Op: swap.OpPurge, Purges: pubJob,
		Kind: swap.PurgeSecondName, Path: partial(t), Keep: hidden(), State: swap.StateConflict})
	got := plan(t, s.in)
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	for _, c := range got {
		if c.State != NeedsPerson {
			t.Errorf("%s is %s, want needs_person: a conflict on one name holds the copy's every name", c.Name, c.State)
		}
	}
}

func TestSecondNameRemovedThenLastName(t *testing.T) {
	// A run removed the second name; the next plan lists the last name alone.
	s := newScene(t, hidden())
	s.in.Journal = append(s.in.Journal, swap.Record{JobID: "p1", Op: swap.OpPurge, Purges: pubJob,
		Kind: swap.PurgeSecondName, Path: partial(t), Keep: hidden(), State: swap.StateDone})
	c := one(t, plan(t, s.in))
	if c.Kind != swap.PurgeUndoneCopy || c.Name != hidden() || c.Keep != "" || c.State != Eligible {
		t.Errorf("got %+v", c)
	}
}

func TestGone(t *testing.T) {
	t.Run("no name on disk", func(t *testing.T) {
		c := one(t, plan(t, newScene(t).in))
		if c.State != Gone || c.Name != hidden() {
			t.Errorf("got %+v", c)
		}
	})
	t.Run("removed by a purge", func(t *testing.T) {
		s := newScene(t)
		s.in.Journal = append(s.in.Journal, swap.Record{JobID: "p2", Op: swap.OpPurge, Purges: pubJob,
			Kind: swap.PurgeUndoneCopyLinkOnly, Path: partial(t), State: swap.StateDone, UpdatedAt: t0.Add(15 * day)})
		c := one(t, plan(t, s.in))
		if c.State != Gone || c.Name != partial(t) || c.Kind != swap.PurgeUndoneCopyLinkOnly || !strings.Contains(c.Reason, "p2") {
			t.Errorf("got %+v", c)
		}
	})
}

func TestLiveCopySecondNameIsKept(t *testing.T) {
	s := newScene(t, sibling, partial(t))
	s.in.Journal = s.in.Journal[:1]
	s.in.Fixes = []Fix{{ID: "f1", State: FixDone, JobID: pubJob}}
	s.in.Now = t0.Add(400 * day)
	c := one(t, plan(t, s.in))
	if c.Kind != KindLiveSecondName || c.State != Kept || c.Name != partial(t) {
		t.Errorf("got %+v", c)
	}

	s.disk[partial(t)] = false // published by rename: no second name
	if got := plan(t, s.in); len(got) != 0 {
		t.Errorf("a copy published by rename lists %+v", got)
	}
}

func TestKeptCopyAfterFailedPublishNeedsPerson(t *testing.T) {
	s := newScene(t, partial(t))
	pub := pubRec(t)
	pub.State = swap.StateConflict
	s.in.Journal = []swap.Record{pub}
	s.in.Fixes = []Fix{{ID: "f1", State: FixFailed, JobID: pubJob, KeptCopy: partial(t)}}
	s.in.Now = t0.Add(400 * day)
	c := one(t, plan(t, s.in))
	if c.Kind != KindKeptCopy || c.State != NeedsPerson || c.Name != partial(t) || c.Size != copyID.Size {
		t.Errorf("got %+v", c)
	}
	s.disk[partial(t)] = false
	if got := plan(t, s.in); len(got) != 0 {
		t.Errorf("a kept copy no longer there lists %+v", got)
	}
}

func replaceScene(t *testing.T) (*scene, swap.Record) {
	held, _ := swap.Names(source, "f2-1")
	rep := swap.Record{JobID: "f2-1", Op: swap.OpReplace, Path: source, Retention: held,
		Original: origID, NewFile: copyID, State: swap.StateDone, ExchangedAt: t0}
	s := newScene(t, held)
	s.in.Journal = []swap.Record{rep}
	s.in.Fixes = []Fix{{ID: "f2", State: FixDone, JobID: "f2-1"}}
	s.in.Now = t0.Add(400 * day)
	s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Visible: VisibleCopy, Links: 1} }
	return s, rep
}

func TestHeldOriginalIsListOnly(t *testing.T) {
	purgeOff(t)
	s, rep := replaceScene(t)
	c := one(t, plan(t, s.in))
	if c.Kind != swap.PurgeHeldOriginal || c.State != Kept || c.Name != rep.Retention ||
		c.FixID != "f2" || c.Size != origID.Size || !strings.Contains(c.Reason, "does not delete held originals by itself") {
		t.Errorf("got %+v", c)
	}
	// Every rule passes: the switch alone keeps it.
	s.in.Fixes[0].KindsConfirmed, s.in.Fixes[0].SeenDirectPlay = true, true
	if c := one(t, plan(t, s.in)); c.State != Kept || c.Reason != HeldPurgeOff || EligibleNames([]Candidate{c})[rep.Retention] {
		t.Errorf("every rule passes: %+v", c)
	}
	s.disk[rep.Retention] = false
	if c := one(t, plan(t, s.in)); c.State != Gone {
		t.Errorf("held name gone: %+v", c)
	}
}

// The held original's clock is the exchange the journal recorded, never the
// record's last change; a replace journaled before the field existed is held
// for a person, and an undone replace starts no clock.
func TestHeldOriginalClockStartsAtTheExchange(t *testing.T) {
	purgeOff(t)
	s, rep := replaceScene(t)
	s.in.Journal[0].ExchangedAt = t0.Add(-3 * day)
	s.in.Journal[0].UpdatedAt = t0 // parked later; the clock does not move
	c := one(t, plan(t, s.in))
	if !c.Since.Equal(t0.Add(-3*day)) || c.State != Kept {
		t.Errorf("got %+v", c)
	}

	s, _ = replaceScene(t)
	s.in.Journal[0].ExchangedAt = time.Time{}
	s.in.Journal[0].UpdatedAt = t0
	c = one(t, plan(t, s.in))
	if c.State != NeedsPerson || c.Reason != NoExchangeTime || !c.Since.IsZero() || c.Name != rep.Retention {
		t.Errorf("without an exchange time: %+v", c)
	}
	if EligibleNames([]Candidate{c})[rep.Retention] {
		t.Error("a held original without an exchange time is in the run's list")
	}

	s, _ = replaceScene(t)
	s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f2-1-undo-a", Op: swap.OpUndoReplace, Undoes: rep.JobID,
		Path: source, Retention: rep.Retention, Quarantine: swap.UndoneName(source, rep.JobID),
		Original: origID, NewFile: copyID, State: swap.StateDone, UpdatedAt: t0})
	if c := plan(t, s.in)[0]; !c.Since.IsZero() || c.State != Kept {
		t.Errorf("an undone replace keeps a clock: %+v", c)
	}
}

// The backlog case: a held name whose replace was undone is never purged.
func TestHeldNameOfUndoneReplaceIsNeverPurged(t *testing.T) {
	for _, st := range []swap.State{swap.StateDone, swap.StatePlanned, swap.StateConflict} {
		t.Run(string(st), func(t *testing.T) {
			s, rep := replaceScene(t)
			undo := swap.Record{JobID: "f2-1-undo-a", Op: swap.OpUndoReplace, Undoes: rep.JobID, Path: source,
				Retention: rep.Retention, Quarantine: swap.UndoneName(source, rep.JobID),
				Original: origID, NewFile: copyID, State: st, UpdatedAt: t0}
			s.in.Journal = append(s.in.Journal, undo)
			s.disk[undo.Quarantine] = true
			got := plan(t, s.in)
			want := 1
			if st == swap.StateDone {
				want = 2
			}
			if len(got) != want {
				t.Fatalf("got %+v", got)
			}
			for _, c := range got {
				if c.Kind == swap.PurgeHeldOriginal && c.State != Kept {
					t.Errorf("%s %s is %s, want kept", c.Kind, c.Name, c.State)
				}
			}
			if got[0].Name != rep.Retention || !strings.Contains(got[0].Reason, "replace was undone") {
				t.Errorf("held name: %+v", got[0])
			}
			if want == 2 && (got[1].Kind != swap.PurgeUndoneReplace || got[1].Name != undo.Quarantine || got[1].Identity != copyID) {
				t.Errorf("undone replace: %+v", got[1])
			}
		})
	}
}

// An undone replace's names are the held original's and the converted
// file's; it is never read as an undone side-by-side copy.
func TestUndoneReplaceListsNoUndoneCopy(t *testing.T) {
	s, rep := replaceScene(t)
	undo := swap.Record{JobID: "f2-1-undo-a", Op: swap.OpUndoReplace, Undoes: rep.JobID, Path: source,
		Retention: rep.Retention, Quarantine: swap.UndoneName(source, rep.JobID),
		Original: origID, NewFile: copyID, State: swap.StateDone, ExchangedAt: t0, UpdatedAt: t0}
	s.in.Journal = append(s.in.Journal, undo)
	s.in.Fixes = []Fix{{ID: "f2", State: FixUndone, JobID: rep.JobID, UndoneAt: t0}}
	s.disk[undo.Quarantine] = true
	got := plan(t, s.in)
	if len(got) != 2 || got[0].Kind != swap.PurgeHeldOriginal || got[1].Kind != swap.PurgeUndoneReplace {
		t.Fatalf("got %+v", got)
	}
	for _, c := range got {
		if c.FixID != "f2" {
			t.Errorf("%s %s is for fix %q, want f2", c.Kind, c.Name, c.FixID)
		}
	}
}

// A copy published side by side that replaced its original after seeding
// ended: the held original belongs to the fix of the side-by-side publish,
// and is listed only; once that replace is undone no undone copy is listed.
func TestReplaceAfterSeedingHeldOriginal(t *testing.T) {
	purgeOff(t)
	later := swap.LaterReplaceJob(pubJob)
	held, _ := swap.Names(source, later)
	rep := swap.Record{JobID: later, Op: swap.OpReplace, Path: source, Converted: sibling, Retention: held,
		Original: origID, NewFile: copyID, State: swap.StateDone, ExchangedAt: t0, UpdatedAt: t0}
	s := newScene(t, held)
	s.in.Journal = []swap.Record{pubRec(t), rep}
	s.in.Fixes = []Fix{{ID: "f1", State: FixDone, JobID: pubJob}}
	c := one(t, plan(t, s.in))
	if c.Kind != swap.PurgeHeldOriginal || c.State != Kept || c.FixID != "f1" || c.Name != held {
		t.Fatalf("got %+v", c)
	}

	undo := swap.Record{JobID: later + "-undo-a", Op: swap.OpUndoReplace, Undoes: later, Path: source,
		Retention: held, Quarantine: swap.UndoneName(source, later), Original: origID, NewFile: copyID,
		State: swap.StateDone, UpdatedAt: t0.Add(day)}
	s.in.Journal = append(s.in.Journal, undo)
	s.in.Fixes = []Fix{{ID: "f1", State: FixUndone, JobID: pubJob, UndoneAt: t0.Add(day)}}
	s.disk[undo.Quarantine] = true
	for _, c := range plan(t, s.in) {
		if c.Kind == swap.PurgeUndoneCopy || c.State == Eligible || c.FixID != "f1" {
			t.Errorf("listed %+v", c)
		}
	}

	// A replace that stopped at a conflict leaves the side-by-side copy's
	// undo to be read as before, and like any conflict on the file it holds
	// the copy's names for a person.
	rep.State = swap.StateConflict
	s = newScene(t, hidden())
	s.in.Journal = append(s.in.Journal, rep)
	var copies []Candidate
	for _, c := range plan(t, s.in) {
		if c.Kind == swap.PurgeUndoneCopy {
			copies = append(copies, c)
		}
	}
	if c := one(t, copies); c.State != NeedsPerson || !strings.Contains(c.Reason, later) {
		t.Errorf("got %+v", c)
	}
}

// "Delete original" on a film kept as both: the exchange that followed the
// side-by-side publish holds the original, and the fix records a person's
// request, so the held original is due at once. Without the request, after an
// undo, for a fix no longer done, or after a purge conflict, it is not.
func TestReleasedOriginalIsDueAtOnce(t *testing.T) {
	purgeOff(t)
	later := swap.LaterReplaceJob(pubJob)
	held, _ := swap.Names(source, later)
	rep := swap.Record{JobID: later, Op: swap.OpReplace, Path: source, Converted: sibling, Retention: held,
		Original: origID, NewFile: copyID, State: swap.StateDone, ExchangedAt: t0, UpdatedAt: t0}
	scene := func() *scene {
		s := newScene(t, held)
		s.in.Journal = []swap.Record{pubRec(t), rep}
		s.in.Fixes = []Fix{{ID: "f1", State: FixDone, JobID: pubJob, DeleteOriginalAt: t0.Add(-time.Minute)}}
		s.in.Now = t0.Add(time.Minute)
		s.in.RetentionDays = map[string]int{root: 14} // the library's own days do not hold it
		return s
	}
	s := scene()
	c := one(t, plan(t, s.in))
	if c.Kind != swap.PurgeReleasedOriginal || c.State != Eligible || c.Name != held || c.FixID != "f1" ||
		c.Identity != origID || c.Size != origID.Size || !c.EligibleAt.Equal(t0) || !strings.Contains(c.Reason, "asked") {
		t.Fatalf("got %+v", c)
	}
	// The purge re-reads the film's visible name for the copy the exchange
	// put there before the original goes.
	if sc := c.Swap(); sc.Visible != source || sc.VisibleIdentity != copyID {
		t.Fatalf("the purge is not told which copy must hold the visible name: %+v", sc)
	}
	if PlanHash([]Candidate{c}) == "" || !EligibleNames([]Candidate{c})[held] {
		t.Error("the released original is not in the run's list")
	}

	s = scene()
	s.in.Fixes[0].DeleteOriginalAt = time.Time{}
	if c := one(t, plan(t, s.in)); c.Kind != swap.PurgeHeldOriginal || c.State != Kept {
		t.Errorf("without a request: %+v", c)
	}
	s = scene()
	s.in.Fixes[0].State = FixFailed
	if c := one(t, plan(t, s.in)); c.State != Kept {
		t.Errorf("fix not done: %+v", c)
	}
	s = scene()
	s.in.Journal = append(s.in.Journal, swap.Record{JobID: later + "-purge-a", Op: swap.OpPurge, Purges: later,
		Kind: swap.PurgeReleasedOriginal, Path: held, NewFile: origID, State: swap.StateConflict, UpdatedAt: t0})
	if c := one(t, plan(t, s.in)); c.State != NeedsPerson {
		t.Errorf("after a purge conflict: %+v", c)
	}
	s = scene()
	s.in.Journal = append(s.in.Journal, swap.Record{JobID: later + "-purge-a", Op: swap.OpPurge, Purges: later,
		Kind: swap.PurgeReleasedOriginal, Path: held, NewFile: origID, State: swap.StatePlanned, UpdatedAt: t0})
	if c := one(t, plan(t, s.in)); c.State != Waiting {
		t.Errorf("an unfinished purge: %+v", c)
	}
	s = scene()
	s.in.Journal = append(s.in.Journal, swap.Record{JobID: later + "-undo-a", Op: swap.OpUndoReplace, Undoes: later,
		Path: source, Retention: held, Quarantine: swap.UndoneName(source, later), State: swap.StateDone, UpdatedAt: t0})
	for _, c := range plan(t, s.in) {
		if c.State == Eligible {
			t.Errorf("after an undo: %+v", c)
		}
	}
	// A replace of the library's own (not the exchange after the fix's
	// publish) is never released by a request on another job.
	s = scene()
	direct := swap.Record{JobID: pubJob, Op: swap.OpReplace, Path: source, Retention: func() string { h, _ := swap.Names(source, pubJob); return h }(),
		Original: origID, NewFile: copyID, State: swap.StateDone, ExchangedAt: t0, UpdatedAt: t0}
	s.in.Journal = []swap.Record{direct}
	s.disk[direct.Retention] = true
	if c := one(t, plan(t, s.in)); c.State != Kept {
		t.Errorf("a direct replace: %+v", c)
	}
	s = scene()
	s.disk[held] = false
	if c := one(t, plan(t, s.in)); c.State != Gone {
		t.Errorf("removed: %+v", c)
	}
}

func TestHeldNameMismatchIsNeverPurged(t *testing.T) {
	s, _ := replaceScene(t)
	s.in.Journal[0].Retention = "/lib/Film (2020)/.Film (2020).mkv.dpd-original-f9-1"
	s.disk[s.in.Journal[0].Retention] = true
	c := one(t, plan(t, s.in))
	if c.State != Kept || !strings.Contains(c.Reason, "not the one the service derives") {
		t.Errorf("got %+v", c)
	}
}

func TestPlanNeedsExists(t *testing.T) {
	if _, err := Plan(Input{}); !errors.Is(err, ErrNoExists) {
		t.Errorf("err = %v", err)
	}
}

func TestLatestRecordOfAJobWins(t *testing.T) {
	s := newScene(t, hidden())
	stale := undoRec(t)
	stale.State, stale.UpdatedAt = swap.StatePlanned, t0.Add(-day)
	s.in.Journal = append([]swap.Record{stale}, s.in.Journal...)
	s.in.Journal = append(s.in.Journal, stale)
	if c := one(t, plan(t, s.in)); c.State != Eligible {
		t.Errorf("got %+v", c)
	}
}

func TestOrderAndOtherFixStates(t *testing.T) {
	s := newScene(t, hidden())
	s.in.Fixes = []Fix{
		{ID: "f3", State: "queued", JobID: "f3-0"},
		{ID: "f4", State: FixFailed, JobID: "f4-1"}, // no kept copy
		undoneFix(),
	}
	got := plan(t, s.in)
	if c := one(t, got); c.FixID != "f1" {
		t.Errorf("got %+v", c)
	}
}

func TestRootOf(t *testing.T) {
	roots := []string{"/lib", "/lib/4k", "/media/"}
	for p, want := range map[string]string{
		"/lib/a/b":      "/lib",
		"/lib/4k/a/b":   "/lib/4k",
		"/media/x/y":    "/media",
		"/library/x":    "",
		"/lib":          "",
		"/elsewhere/.x": "",
	} {
		if got, _ := rootOf(p, roots); got != want {
			t.Errorf("rootOf(%s) = %q, want %q", p, got, want)
		}
	}
}

// A retention period too long to count never makes a copy eligible: the date
// would overflow into the past.
func TestARetentionTooLongToCountKeepsTheCopy(t *testing.T) {
	for _, days := range []int{maxRetentionDays + 1, 106752, 1 << 40} {
		c := Candidate{}
		p := &planner{in: Input{Now: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), RetentionDays: map[string]int{"/r": days}}}
		if st, why := p.ageState(c, "/r"); st != Waiting || !strings.Contains(why, "beyond") {
			t.Fatalf("%d days: %s %s", days, st, why)
		}
	}
}
