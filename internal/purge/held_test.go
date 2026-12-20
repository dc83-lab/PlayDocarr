package purge

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/swap"
)

// purgeOn judges held originals with the automatic purge switched on, for
// the duration of the test.
func purgeOn(t *testing.T) {
	t.Helper()
	was := heldOriginalPurgeOn
	heldOriginalPurgeOn = true
	t.Cleanup(func() { heldOriginalPurgeOn = was })
}

// The automatic purge of held originals is off in this build. Turning it on is
// a decision of its own, together with the unlink's switch in internal/swap
// (docs/decisions/2026-12-18-held-original-purge-evidence.md, item 6): this
// test changes only with it.
func TestTheHeldOriginalPurgeSwitchIsOff(t *testing.T) {
	if heldOriginalPurgeOn {
		t.Fatal("heldOriginalPurgeOn is on")
	}
}

// passingScene is a finished replace 400 days after its exchange on a
// 14-day library, whose every rule passes.
func passingScene(t *testing.T) (*scene, swap.Record) {
	s, rep := replaceScene(t)
	s.in.Fixes[0].KindsConfirmed, s.in.Fixes[0].SeenDirectPlay = true, true
	return s, rep
}

func TestHeldOriginalEveryRulePasses(t *testing.T) {
	purgeOn(t)
	s, rep := passingScene(t)
	c := one(t, plan(t, s.in))
	if c.State != Eligible || !c.EligibleAt.Equal(t0.Add(14*day)) || !c.Since.Equal(t0) ||
		!strings.Contains(c.Reason, "every rule passes") || c.MarkSupersededUnseen {
		t.Fatalf("got %+v", c)
	}
	if !EligibleNames([]Candidate{c})[rep.Retention] {
		t.Error("an eligible held original is not in the run's list")
	}
	if sc := c.Swap(); sc.Visible != source || sc.VisibleIdentity != copyID {
		t.Errorf("the purge is not told which copy must hold the visible name: %+v", sc)
	}

	s.in.Now = t0.Add(13 * day)
	if c := one(t, plan(t, s.in)); c.State != Waiting || !c.EligibleAt.Equal(t0.Add(14*day)) ||
		!strings.Contains(c.Reason, "after the exchange") {
		t.Errorf("before the retention: %+v", c)
	}
	s.in.RetentionDays = map[string]int{root: 0}
	if c := one(t, plan(t, s.in)); c.State != Eligible || !strings.Contains(c.Reason, "no days") {
		t.Errorf("0 days: %+v", c)
	}
	s.in.RetentionDays = map[string]int{}
	if c := one(t, plan(t, s.in)); c.State != Waiting || !strings.Contains(c.Reason, "not known") {
		t.Errorf("retention unknown: %+v", c)
	}
}

// A film name too long to be held whole: the name the planner derives is the
// shortened one the journal holds, and a journaled name that is not it (or no
// name at all) is never purged.
func TestHeldOriginalWithALongNameMatchesTheJournal(t *testing.T) {
	purgeOn(t)
	for _, base := range []string{strings.Repeat("a", 236) + ".mkv", strings.Repeat("é", 118) + ".mkv"} {
		s, _ := passingScene(t)
		film := "/lib/Film (2020)/" + base
		held, _ := swap.Names(film, "f2-1")
		if strings.Contains(held, base) {
			t.Fatalf("%q was not shortened", held)
		}
		s.in.Journal[0].Path, s.in.Journal[0].Retention = film, held
		s.disk[held] = true
		if c := one(t, plan(t, s.in)); c.State != Eligible || c.Name != held {
			t.Errorf("shortened name: %+v", c)
		}
		whole := "/lib/Film (2020)/." + base + ".dpd-original-f2-1"
		s.in.Journal[0].Retention = whole
		s.disk[whole] = true
		if c := one(t, plan(t, s.in)); c.State != Kept || !strings.Contains(c.Reason, "not the one the service derives") {
			t.Errorf("another name: %+v", c)
		}
	}
}

// The switch keeps every held original kept, whatever the rules say, with
// the reason the rules give; a conflict still needs a person.
func TestHeldOriginalSwitchOffKeepsEveryOne(t *testing.T) {
	s, _ := passingScene(t)
	if c := one(t, plan(t, s.in)); c.State != Kept || c.Reason != HeldPurgeOff || !c.EligibleAt.IsZero() {
		t.Errorf("every rule passes: %+v", c)
	}
	s.in.Now = t0.Add(time.Hour)
	if c := one(t, plan(t, s.in)); c.State != Kept || !strings.Contains(c.Reason, "after the exchange") ||
		!strings.Contains(c.Reason, "does not delete held originals by itself") {
		t.Errorf("before the retention: %+v", c)
	}
	s, _ = passingScene(t)
	s.in.Fixes[0].Complaints = []Complaint{{ID: "c1"}}
	if c := one(t, plan(t, s.in)); c.State != NeedsPerson || !strings.HasPrefix(c.Reason, ReportedWrong) {
		t.Errorf("an open complaint: %+v", c)
	}
}

func TestHeldOriginalNeedsEveryKindConfirmed(t *testing.T) {
	purgeOn(t)
	s, _ := replaceScene(t)
	if c := one(t, plan(t, s.in)); c.State != Waiting || c.Reason != KindsNotRead {
		t.Errorf("not told: %+v", c)
	}
	s.in.Fixes[0].KindsWhy = "the fix kind is not tested on the device"
	if c := one(t, plan(t, s.in)); c.State != Waiting || c.Reason != "the fix kind is not tested on the device" {
		t.Errorf("not confirmed: %+v", c)
	}
}

func TestHeldOriginalStillLinkedWaits(t *testing.T) {
	purgeOn(t)
	for links, want := range map[int]string{2: "still linked", 0: "link count is unknown"} {
		s, _ := passingScene(t)
		s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Visible: VisibleCopy, Links: links} }
		if c := one(t, plan(t, s.in)); c.State != Waiting || !strings.Contains(c.Reason, want) {
			t.Errorf("%d links: %+v", links, c)
		}
	}
}

// An open complaint about the copy holds its original for a person, naming
// every device and day, although every other rule passes.
func TestHeldOriginalWithAnOpenComplaint(t *testing.T) {
	purgeOn(t)
	at := time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		open []Complaint
		has  []string
	}{
		"named": {[]Complaint{{ID: "c1", DeviceID: "d1", Device: "Living room", At: at}},
			[]string{"on Living room on 2 December 2026", "dismisses that complaint"}},
		"no name":   {[]Complaint{{ID: "c1", DeviceID: "d1", At: at}}, []string{"on d1 on 2 December 2026"}},
		"not known": {[]Complaint{{ID: "c1"}}, []string{"a device not recorded", "a day not recorded"}},
		"two of them": {[]Complaint{{ID: "c1", DeviceID: "d1", At: at}, {ID: "c2", DeviceID: "d2", At: at.Add(day)}},
			[]string{"d1 on 2 December", "d2 on 3 December", "every one"}},
	} {
		s, _ := passingScene(t)
		s.in.Fixes[0].Complaints = tc.open
		c := one(t, plan(t, s.in))
		if c.State != NeedsPerson || !strings.HasPrefix(c.Reason, ReportedWrong) {
			t.Errorf("%s: %+v", name, c)
		}
		for _, has := range tc.has {
			if !strings.Contains(c.Reason, has) {
				t.Errorf("%s: %q does not say %q", name, c.Reason, has)
			}
		}
	}
}

// Every other rule passes, but this very copy was never seen playing
// directly: the original waits, whatever its kind's state.
func TestHeldOriginalWaitsForItsCopysOwnSighting(t *testing.T) {
	s, _ := passingScene(t)
	s.in.Fixes[0].SeenDirectPlay = false
	if c := one(t, plan(t, s.in)); c.State != Kept || !strings.HasPrefix(c.Reason, NotSeenSinceReplace) {
		t.Errorf("switch off: %+v", c)
	}
	purgeOn(t)
	if c := one(t, plan(t, s.in)); c.State != Waiting || c.Reason != NotSeenSinceReplace || c.MarkSupersededUnseen {
		t.Errorf("switch on: %+v", c)
	}
	s.in.Fixes[0].SeenDirectPlay = true
	if c := one(t, plan(t, s.in)); c.State != Eligible {
		t.Errorf("once seen: %+v", c)
	}
}

func TestHeldOriginalWithoutAFixRecordNeedsAPerson(t *testing.T) {
	purgeOn(t)
	s, _ := passingScene(t)
	s.in.Fixes = nil
	if c := one(t, plan(t, s.in)); c.State != NeedsPerson || !strings.Contains(c.Reason, "no fix record") {
		t.Errorf("got %+v", c)
	}
}

// Conflict b: a job on the film or its held name after the exchange that
// ended refused or in conflict holds the original, until a later job on that
// file is done; the purge's own refusals are retries.
func TestHeldOriginalJournalConflicts(t *testing.T) {
	purgeOn(t)
	other := func(st swap.State, at time.Time) swap.Record {
		return swap.Record{JobID: "f5-1", Op: swap.OpKeepBoth, Path: "/lib/Film (2020)/Film (2020) - again.mkv",
			Source: source, State: st, UpdatedAt: at}
	}
	cases := []struct {
		name  string
		recs  []swap.Record
		state State
		has   string
	}{
		{"refused after the exchange", []swap.Record{other(swap.StateRefused, t0.Add(day))}, NeedsPerson, "ended refused"},
		{"conflict after the exchange", []swap.Record{other(swap.StateConflict, t0.Add(day))}, NeedsPerson, "ended conflict"},
		{"before the exchange", []swap.Record{other(swap.StateConflict, t0.Add(-day))}, Eligible, ""},
		{"closed by a later done job", []swap.Record{other(swap.StateRefused, t0.Add(day)),
			{JobID: "f6-1", Op: swap.OpKeepBoth, Path: "/lib/Film (2020)/Film (2020) - third.mkv", Source: source,
				State: swap.StateDone, UpdatedAt: t0.Add(2 * day)}}, Eligible, ""},
		{"unfinished", []swap.Record{other(swap.StatePlanned, t0.Add(day))}, Waiting, "unfinished"},
		{"the purge's own refusal", []swap.Record{{JobID: "f2-1-purge-a", Op: swap.OpPurge, Purges: "f2-1",
			Kind: swap.PurgeHeldOriginal, State: swap.StateRefused, UpdatedAt: t0.Add(day)}}, Eligible, ""},
		{"a purge of it in conflict", []swap.Record{{JobID: "f2-1-purge-a", Op: swap.OpPurge, Purges: "f2-1",
			Kind: swap.PurgeHeldOriginal, State: swap.StateConflict, UpdatedAt: t0.Add(day)},
			{JobID: "f6-1", Op: swap.OpKeepBoth, Path: "/lib/Film (2020)/Film (2020) - third.mkv", Source: source,
				State: swap.StateDone, UpdatedAt: t0.Add(2 * day)}}, NeedsPerson, "earlier purge"},
		{"another film", []swap.Record{{JobID: "f7-1", Op: swap.OpKeepBoth, Path: "/lib/Other (2021)/Other (2021) - fixed.mkv",
			State: swap.StateConflict, UpdatedAt: t0.Add(day)}}, Eligible, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, rep := passingScene(t)
			s.in.Journal = append(s.in.Journal, c.recs...)
			var got Candidate
			for _, x := range plan(t, s.in) {
				if x.Kind == swap.PurgeHeldOriginal && x.Job == rep.JobID {
					got = x
				}
			}
			if got.State != c.state || !strings.Contains(got.Reason, c.has) {
				t.Errorf("got %s %q, want %s with %q", got.State, got.Reason, c.state, c.has)
			}
		})
	}
}

// Conflict c and the permanent hold: the library name missing or holding
// another file while the copy was never seen playing holds the original for
// good, recorded once; with a sighting of its own a person decides.
func TestHeldOriginalSupersededBeforeSeenPlaying(t *testing.T) {
	purgeOn(t)
	s, _ := passingScene(t)
	s.in.Fixes[0].SeenDirectPlay = false
	s.in.ReadHeld = func(swap.Record) HeldRead {
		return HeldRead{Visible: VisibleNotCopy, Why: "the film's library name holds another file", Links: 1}
	}
	c := one(t, plan(t, s.in))
	if c.State != Kept || !strings.HasPrefix(c.Reason, SupersededUnseen) || !strings.Contains(c.Reason, "another file") ||
		!c.MarkSupersededUnseen {
		t.Fatalf("superseded unseen: %+v", c)
	}

	s.in.Fixes[0].SeenDirectPlay = true
	if c := one(t, plan(t, s.in)); c.State != NeedsPerson || c.MarkSupersededUnseen || !strings.Contains(c.Reason, "another file") {
		t.Errorf("superseded after a sighting: %+v", c)
	}

	// The exact copy is back, every other rule passes: the mark still holds.
	s, rep := passingScene(t)
	s.in.Fixes[0].SupersededUnseenAt = t0.Add(day)
	if c := one(t, plan(t, s.in)); c.State != Kept || c.Reason != SupersededUnseen || c.MarkSupersededUnseen {
		t.Errorf("after the copy came back: %+v", c)
	}

	// A held name already gone: nothing to keep, nothing recorded.
	s, _ = passingScene(t)
	s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Visible: VisibleNotCopy} }
	s.disk[rep.Retention] = false
	if c := one(t, plan(t, s.in)); c.State != Gone || c.MarkSupersededUnseen {
		t.Errorf("held name gone: %+v", c)
	}
}

func TestHeldOriginalUnreadableLibraryNameWaits(t *testing.T) {
	purgeOn(t)
	s, _ := passingScene(t)
	s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Why: "the read failed"} }
	if c := one(t, plan(t, s.in)); c.State != Waiting || !strings.Contains(c.Reason, "the read failed") || c.MarkSupersededUnseen {
		t.Errorf("unreadable: %+v", c)
	}
	s.in.ReadHeld = nil
	if c := one(t, plan(t, s.in)); c.State != Waiting || !strings.Contains(c.Reason, "cannot read") {
		t.Errorf("no reader: %+v", c)
	}
}

// One held original's conflict never stops the plan of another.
func TestOneHeldOriginalNeverStopsTheOthers(t *testing.T) {
	purgeOn(t)
	s, rep := passingScene(t)
	src2 := "/lib/Other (2021)/Other (2021).mkv"
	held2, _ := swap.Names(src2, "f3-1")
	rep2 := swap.Record{JobID: "f3-1", Op: swap.OpReplace, Path: src2, Retention: held2,
		Original: origID, NewFile: copyID, State: swap.StateDone, ExchangedAt: t0}
	s.in.Journal = append(s.in.Journal, rep2)
	s.in.Fixes = append(s.in.Fixes, Fix{ID: "f3", State: FixDone, JobID: "f3-1", Complaints: []Complaint{{ID: "c1"}}})
	s.disk[held2] = true
	got := plan(t, s.in)
	if len(got) != 2 || got[0].Job != rep.JobID || got[0].State != Eligible || got[1].Job != "f3-1" || got[1].State != NeedsPerson {
		t.Errorf("got %+v", got)
	}
}

// A copy, or a held name, there only under numbers a reboot changed is never
// offered: the purge would refuse it as a conflict (it never deletes an
// original after a renumbering), so the plan keeps it with that reason. It is
// not another file, so nothing is marked, whether or not the copy was seen.
func TestHeldOriginalRenumberedIsKeptNeverEligible(t *testing.T) {
	purgeOn(t)
	for name, read := range map[string]HeldRead{
		"the copy":      {Visible: VisibleRenumbered, Why: "the film's library name holds the copy under numbers a reboot changed", Links: 1},
		"the held name": {Visible: VisibleCopy, Links: 1, HeldMoved: "the held name no longer has the numbers the exchange journaled"},
	} {
		for _, seen := range []bool{false, true} {
			s, _ := passingScene(t)
			s.in.Fixes[0].SeenDirectPlay = seen
			s.in.ReadHeld = func(swap.Record) HeldRead { return read }
			c := one(t, plan(t, s.in))
			if c.State != Kept || !strings.HasPrefix(c.Reason, Renumbered) || c.MarkSupersededUnseen {
				t.Errorf("%s (seen %v): %+v", name, seen, c)
			}
		}
	}
}
