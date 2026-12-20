package fixqueue

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

var consentAt = time.Date(2025, 12, 20, 9, 30, 0, 0, time.UTC)

// consent gives the rig's library the purge consent (or takes it back).
func (r *rig) consent(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ps.AutoPurge, r.ps.AutoPurgeSince = on, nil
	if on {
		t := consentAt
		r.ps.AutoPurgeSince = &t
	}
}

func (r *rig) told() []PurgeRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]PurgeRun(nil), r.autoRuns...)
}

func (r *rig) turn() []PurgeRun { return r.w.autoPurgeTurn(context.Background()) }

func TestConsentBySaysAutomaticAndTheDay(t *testing.T) {
	if got := ConsentBy(consentAt); got != "automatic, consent given 2025-12-20" {
		t.Fatal(got)
	}
}

// Without the consent nothing changes: an eligible name stays until a
// person starts a run.
func TestAutoPurgeOffChangesNothing(t *testing.T) {
	r, j, sw := purgeRig(t)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	for i := 0; i < 3; i++ {
		if runs := r.turn(); len(runs) != 0 {
			t.Fatalf("a turn without consent ran: %+v", runs)
		}
	}
	if !present(t, hidden) || len(sw.purges()) != 0 || len(r.told()) != 0 {
		t.Fatal("the automatic purge acted without consent")
	}
	if run, err := purgeShown(r.w); err != nil || run.Removed != 1 {
		t.Fatalf("a person's run: %+v %v", run, err)
	}
}

// With the consent a run starts only once a name is eligible and nothing
// plays, under the idle rule of a fix; each removal is journaled as automatic
// with the consent's day.
func TestAutoPurgeRunsOnlyWhenEligibleAndIdle(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)

	r.clk.Advance(13 * day)
	if runs := r.turn(); len(runs) != 0 || !present(t, hidden) {
		t.Fatalf("a run before the retention days: %+v", runs)
	}
	r.clk.Advance(2 * day)
	r.playing.Store(true)
	if runs := r.turn(); len(runs) != 0 || !present(t, hidden) {
		t.Fatalf("a run while something plays: %+v", runs)
	}
	r.playing.Store(false)
	// Playback was seen: QuietTurns quiet checks in a row before a run.
	if runs := r.turn(); len(runs) != 0 || !present(t, hidden) {
		t.Fatalf("a run after one quiet check following playback: %+v", runs)
	}
	runs := r.turn()
	if len(runs) != 1 || runs[0].Removed != 1 || runs[0].FreedBytes != 5 || runs[0].Root != filepath.Clean(r.root) ||
		runs[0].Consent == nil || !runs[0].Consent.Equal(consentAt) || present(t, hidden) {
		t.Fatalf("the automatic run: %+v", runs)
	}
	got := j.get(runs[0].Acted[0].JobID)
	if got.Op != swap.OpPurge || got.State != swap.StateDone || got.By != "automatic, consent given 2025-12-20" {
		t.Fatalf("journal: %+v", got)
	}
	if told := r.told(); len(told) != 1 || told[0].Removed != 1 {
		t.Fatalf("told: %+v", told)
	}
	// Nothing eligible: the next turn asks nothing and runs nothing.
	if runs := r.turn(); len(runs) != 0 || len(sw.purges()) != 1 || len(r.told()) != 1 {
		t.Fatalf("a turn with nothing eligible: %+v", runs)
	}
}

// Playback that starts inside an automatic run stops it, and the next
// unlink waits for QuietTurns quiet checks in a row again, as after playback
// seen before a run: one quiet check is not enough.
func TestAPlaybackInsideAnAutomaticRunRestartsTheQuietPeriod(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		r.playing.Store(true) // playback begins while the first name goes
		return removeOnDisk(p)
	}
	runs := r.turn()
	if len(runs) != 1 || runs[0].Removed != 1 || runs[0].StopCode != PurgeStopPlaying || present(t, a) == present(t, b) {
		t.Fatalf("the run playback stopped: %+v", runs)
	}
	sw.purge = nil
	r.playing.Store(false)
	if runs := r.turn(); len(runs) != 0 || len(sw.purges()) != 1 || present(t, a) == present(t, b) {
		t.Fatalf("a run after one quiet check following playback inside a run: %+v", runs)
	}
	if runs := r.turn(); len(runs) != 1 || runs[0].Removed != 1 || present(t, a) || present(t, b) {
		t.Fatalf("the run after the full quiet period: %+v", runs)
	}
}

// Playback a person's run met counts for the automatic purge too: its next
// unlink waits for the full quiet period.
func TestPlaybackAPersonsRunMetRestartsTheAutomaticQuietPeriod(t *testing.T) {
	r, j, sw := purgeRig(t)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		r.playing.Store(true)
		return removeOnDisk(p)
	}
	if run, err := purgeShown(r.w); err != nil || run.Removed != 1 || run.StopCode != PurgeStopPlaying {
		t.Fatalf("the person's run: %+v %v", run, err)
	}
	sw.purge = nil
	r.playing.Store(false)
	r.consent(true)
	if runs := r.turn(); len(runs) != 0 || present(t, a) == present(t, b) {
		t.Fatalf("an automatic run one quiet check after the person's run met playback: %+v", runs)
	}
	if runs := r.turn(); len(runs) != 1 || runs[0].Removed != 1 || present(t, a) || present(t, b) {
		t.Fatalf("the run after the full quiet period: %+v", runs)
	}
}

// Playback the first library's run met ends the turn even when it has
// stopped by the time the next library would start: that library's first
// unlink waits for the full quiet period too.
func TestPlaybackInOneLibrarysRunHoldsTheNextLibrary(t *testing.T) {
	r := newRig(t)
	other := t.TempDir()
	r.extraRoots = []string{other}
	j := newMemJournal()
	sw := &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) { return p, nil }}
	r.journal, r.swapper = j, sw
	since := consentAt
	r.ps.AutoPurge, r.ps.AutoPurgeSince = true, &since // both libraries
	r.start()
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	theirs, _ := r.undoneOnDiskIn(j, other, "c", 5, false)
	r.clk.Advance(15 * day)
	// The media server's answers in this turn: quiet before the run, playing
	// between the first library's two names, quiet again after.
	asked := 0
	r.w.cfg.Playing = func(context.Context) ([]diagnose.Observation, error) {
		asked++
		if asked == 2 {
			return []diagnose.Observation{{}}, nil
		}
		return nil, nil
	}
	runs := r.turn()
	if len(runs) != 1 || runs[0].Root != filepath.Clean(r.root) || runs[0].StopCode != PurgeStopPlaying ||
		present(t, a) == present(t, b) || !present(t, theirs) {
		t.Fatalf("the turn went on to the next library after playback: %+v", runs)
	}
}

// A person's run journals no consent.
func TestAPersonsRunJournalsNoConsent(t *testing.T) {
	r, j, _ := purgeRig(t)
	r.consent(true)
	r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	run, err := purgeShown(r.w)
	if err != nil || run.Removed != 1 || run.Root != "" || run.Consent != nil {
		t.Fatalf("%+v %v", run, err)
	}
	if got := j.get(run.Acted[0].JobID); got.By != "" {
		t.Fatalf("journal: %+v", got)
	}
}

// Fixes switched off, or a person's run going: no automatic run.
func TestAutoPurgeWaitsForFixesOnAndAPersonsRun(t *testing.T) {
	j := newMemJournal()
	off := New(Config{Store: &memStore{recs: map[string]Record{}}, Journal: j, Swapper: &fakeSwapper{j: j}, Disabled: true,
		Roots: []string{t.TempDir()}, Placement: func(string) (placement.Settings, error) {
			ps := placement.Defaults()
			ps.AutoPurge, ps.AutoPurgeSince = true, &consentAt
			return ps, nil
		}})
	if runs := off.autoPurgeTurn(context.Background()); len(runs) != 0 {
		t.Fatalf("fixes off: %+v", runs)
	}

	r, jr, sw := purgeRig(t)
	r.consent(true)
	hidden, _ := r.undoneOnDisk(jr, "a", 5, false)
	r.clk.Advance(15 * day)
	r.w.purging.Lock()
	runs := r.turn()
	r.w.purging.Unlock()
	if len(runs) != 0 || !present(t, hidden) || len(sw.purges()) != 0 {
		t.Fatalf("a turn during a person's run: %+v", runs)
	}
	if runs := r.turn(); len(runs) != 1 || runs[0].Removed != 1 {
		t.Fatalf("the next turn: %+v", runs)
	}
}

// A name that still reports another link (hold while linked, a torrent
// client's hard link) is only delayed: the run goes on to the next name, and
// the delayed one is tried again at the next turn, never removed meanwhile.
func TestAutoPurgeHoldsANameWhileLinked(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 7, false)
	r.clk.Advance(15 * day)
	linked := true
	sw.purge = func(p swap.Record) (swap.Record, error) {
		if p.Path == a && linked {
			return swap.Record{}, fmt.Errorf("%w: %s reports 2 links", swap.ErrPurgeDelayed, p.Path)
		}
		return removeOnDisk(p)
	}
	runs := r.turn()
	if len(runs) != 1 || strings.Join(outcomes(runs[0]), ",") != "delayed,removed" || runs[0].Removed != 1 || runs[0].Stopped != "" {
		t.Fatalf("%+v", runs)
	}
	if !present(t, a) || present(t, b) {
		t.Fatal("wrong names removed")
	}
	// Still linked: tried again, nothing removed, nothing told.
	if runs := r.turn(); len(runs) != 1 || strings.Join(outcomes(runs[0]), ",") != "delayed" || !present(t, a) || len(r.told()) != 1 {
		t.Fatalf("a turn while still linked: %+v told %d", runs, len(r.told()))
	}
	linked = false
	if runs := r.turn(); len(runs) != 1 || runs[0].Removed != 1 || present(t, a) {
		t.Fatalf("after the other link went: %+v", runs)
	}
}

// A conflict stops the run, is told (the decision that asks a person opens
// there), and every later automatic run waits until the hold is lifted; the
// conflicting name is never acted on again.
func TestAutoPurgeStopsAtAConflictAndAsks(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		if p.Path == a {
			p.State, p.Note = swap.StateConflict, "the name no longer holds the copy; nothing removed"
			return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
		}
		return removeOnDisk(p)
	}
	runs := r.turn()
	if len(runs) != 1 || !runs[0].Conflict || runs[0].StopCode != PurgeStopConflict || len(runs[0].Acted) != 1 ||
		runs[0].Acted[0].Item.Name != a || runs[0].Acted[0].Item.FixID != "a" {
		t.Fatalf("%+v", runs)
	}
	if got := j.get(runs[0].Acted[0].JobID); got.State != swap.StateConflict || got.By != ConsentBy(consentAt) {
		t.Fatalf("journal: %+v", got)
	}
	if told := r.told(); len(told) != 1 || !told[0].Conflict {
		t.Fatalf("told: %+v", told)
	}
	if !present(t, a) || !present(t, b) {
		t.Fatal("a conflict removed something")
	}

	r.mu.Lock()
	r.autoHold = "a person answers the conflict first"
	r.mu.Unlock()
	if runs := r.turn(); len(runs) != 0 || !present(t, b) || len(sw.purges()) != 1 {
		t.Fatalf("a run while the conflict waits for a person: %+v", runs)
	}

	r.mu.Lock()
	r.autoHold = ""
	r.mu.Unlock()
	runs = r.turn()
	if len(runs) != 1 || runs[0].Removed != 1 || present(t, b) || !present(t, a) {
		t.Fatalf("after the person answered: %+v", runs)
	}
	if got := sw.purges(); len(got) != 2 || got[1] != b {
		t.Fatalf("names acted on: %v", got)
	}
	items, _ := r.w.PurgePlan()
	for _, c := range items {
		if c.Name == a && c.State != purge.NeedsPerson {
			t.Fatalf("the conflicting name: %+v", c)
		}
	}
}

// A refused run is told once and its library waits an hour before the next
// try, so a lasting refusal does not journal a record every turn.
func TestARefusedAutoPurgeWaitsAnHour(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	refuse := true
	sw.purge = func(p swap.Record) (swap.Record, error) {
		if refuse {
			p.State, p.Note = swap.StateRefused, "this platform cannot remove a name safely; nothing removed"
			return p, fmt.Errorf("%w: %s", swap.ErrPurgeRefused, p.Note)
		}
		return removeOnDisk(p)
	}
	if runs := r.turn(); len(runs) != 1 || runs[0].StopCode != PurgeStopRefused || len(r.told()) != 1 {
		t.Fatalf("%+v", runs)
	}
	refuse = false
	if runs := r.turn(); len(runs) != 0 || len(sw.purges()) != 1 {
		t.Fatalf("tried again within the hour: %+v", runs)
	}
	r.clk.Advance(AutoPurgeRetryAfter)
	if runs := r.turn(); len(runs) != 1 || runs[0].Removed != 1 || present(t, a) {
		t.Fatalf("after the hour: %+v", runs)
	}
}

// The consent is per library: a run acts only on the names of the library
// whose person gave it.
func TestAutoPurgeActsOnlyOnTheLibraryWithConsent(t *testing.T) {
	r := newRig(t)
	other := t.TempDir()
	r.extraRoots = []string{other}
	j := newMemJournal()
	sw := &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) { return p, nil }}
	r.journal, r.swapper = j, sw
	since := consentAt
	r.ps.AutoPurge, r.ps.AutoPurgeSince = true, &since
	r.psFor = map[string]placement.Settings{other: func() placement.Settings {
		ps := r.ps
		ps.AutoPurge, ps.AutoPurgeSince = false, nil
		return ps
	}()}
	r.start()
	mine, _ := r.undoneOnDisk(j, "a", 5, false)
	theirs, _ := r.undoneOnDiskIn(j, other, "b", 5, false)
	r.clk.Advance(15 * day)
	runs := r.turn()
	if len(runs) != 1 || runs[0].Root != filepath.Clean(r.root) || runs[0].Removed != 1 || present(t, mine) || !present(t, theirs) {
		t.Fatalf("%+v", runs)
	}
	if runs := r.turn(); len(runs) != 0 || !present(t, theirs) {
		t.Fatalf("the library without consent: %+v", runs)
	}
}

// A root whose probe failed holds its names back from the automatic run too.
func TestAutoPurgeSkipsARootWhoseProbeFailed(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	r.mu.Lock()
	r.caps = fsops.Capabilities{}
	r.mu.Unlock()
	if runs := r.turn(); len(runs) != 0 || !present(t, hidden) || len(sw.purges()) != 0 {
		t.Fatalf("%+v", runs)
	}
}

// RunAutoPurge returns at once without a journal; otherwise it looks every
// CheckEvery until its context ends, with fixes off too (that look only
// records: heldLook).
func TestRunAutoPurgeLoopsUntilItsContextEnds(t *testing.T) {
	none := New(Config{Store: &memStore{recs: map[string]Record{}}})
	done := make(chan struct{})
	go func() { none.RunAutoPurge(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunAutoPurge did not return without a journal")
	}
	j := newMemJournal()
	off := New(Config{Store: &memStore{recs: map[string]Record{}}, Journal: j, Swapper: &fakeSwapper{j: j}, Disabled: true})
	offCtx, stopOff := context.WithCancel(context.Background())
	offDone := make(chan struct{})
	go func() { off.RunAutoPurge(offCtx); close(offDone) }()
	// That it keeps looking is TestRunAutoPurgeWithFixesOffKeepsRecording.
	select {
	case <-offDone:
		t.Fatal("RunAutoPurge with fixes off returned before its context ended")
	case <-time.After(20 * time.Millisecond):
	}
	stopOff()
	select {
	case <-offDone:
	case <-time.After(5 * time.Second):
		t.Fatal("RunAutoPurge with fixes off did not return when its context ended")
	}

	r, jr, _ := purgeRig(t)
	r.consent(true)
	hidden, _ := r.undoneOnDisk(jr, "a", 5, false)
	r.clk.Advance(15 * day)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { r.w.RunAutoPurge(ctx); close(ended) }()
	r.until("the automatic run removed the name", func() bool { _, err := os.Lstat(hidden); return os.IsNotExist(err) })
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("RunAutoPurge did not end with its context")
	}
}

// The consent is read again before every name: withdrawn after the first of
// three eligible names, the run removes that one, keeps the other two, and
// says why it stopped. The next turn, without the consent, removes nothing.
func TestAutoPurgeStopsWhenTheConsentIsWithdrawnMidRun(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	var names []string
	for _, id := range []string{"a", "b", "c"} {
		h, _ := r.undoneOnDisk(j, id, 5, false)
		names = append(names, h)
	}
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		got, err := removeOnDisk(p)
		r.consent(false) // the person takes the consent back while the run goes on
		return got, err
	}
	runs := r.turn()
	if len(runs) != 1 || runs[0].Removed != 1 || len(runs[0].Acted) != 1 || runs[0].StopCode != PurgeStopSettingsChanged ||
		!strings.Contains(runs[0].Stopped, "consent") {
		t.Fatalf("%+v", runs)
	}
	kept := 0
	for _, n := range names {
		if present(t, n) {
			kept++
		}
	}
	if kept != 2 || len(sw.purges()) != 1 {
		t.Fatalf("kept %d of 3, purges %v", kept, sw.purges())
	}
	if told := r.told(); len(told) != 1 || told[0].StopCode != PurgeStopSettingsChanged {
		t.Fatalf("told: %+v", told)
	}
	if runs := r.turn(); len(runs) != 0 || len(sw.purges()) != 1 {
		t.Fatalf("a run after the consent was withdrawn: %+v", runs)
	}
}

// A retention raised mid-run stops the rest of that library the same way:
// the names left are not removed under the shorter period they were planned by.
func TestAutoPurgeStopsWhenTheRetentionIsRaisedMidRun(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		got, err := removeOnDisk(p)
		r.mu.Lock()
		r.ps.RetentionDays = 30
		r.mu.Unlock()
		return got, err
	}
	runs := r.turn()
	if len(runs) != 1 || runs[0].Removed != 1 || runs[0].StopCode != PurgeStopSettingsChanged ||
		!strings.Contains(runs[0].Stopped, "retention") || present(t, a) == present(t, b) {
		t.Fatalf("%+v", runs)
	}
	if runs := r.turn(); len(runs) != 0 || len(sw.purges()) != 1 {
		t.Fatalf("a run under the longer period: %+v", runs)
	}
}

// The consent given anew (a new date) is not the consent the run journals:
// the run stops too, and the next one acts under the new date.
func TestAutoPurgeStopsWhenTheConsentIsGivenAnew(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	r.clk.Advance(15 * day)
	later := consentAt.Add(48 * time.Hour)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		got, err := removeOnDisk(p)
		r.mu.Lock()
		r.ps.AutoPurgeSince = &later
		r.mu.Unlock()
		return got, err
	}
	runs := r.turn()
	if len(runs) != 1 || runs[0].Removed != 1 || runs[0].StopCode != PurgeStopSettingsChanged || present(t, a) == present(t, b) {
		t.Fatalf("%+v", runs)
	}
	runs = r.turn()
	if len(runs) != 1 || runs[0].Removed != 1 || present(t, a) || present(t, b) || runs[0].AutoBy() != ConsentBy(later) {
		t.Fatalf("the next run: %+v", runs)
	}
}

// Settings that cannot be read again stop the run as failed: nothing more is
// removed on a guess.
func TestAutoPurgeStopsWhenTheSettingsCannotBeRead(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		got, err := removeOnDisk(p)
		r.mu.Lock()
		r.psErr = fmt.Errorf("the database is locked")
		r.mu.Unlock()
		return got, err
	}
	runs := r.turn()
	if len(runs) != 1 || runs[0].Removed != 1 || runs[0].StopCode != PurgeStopFailed || present(t, a) == present(t, b) {
		t.Fatalf("%+v", runs)
	}
}
