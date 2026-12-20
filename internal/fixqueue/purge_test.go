package fixqueue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

const day = 24 * time.Hour

// purgeRig is a running worker over a journal and the fake swapper, whose
// purge removes the name unless a test sets sw.purge.
func purgeRig(t *testing.T) (*rig, *memJournal, *fakeSwapper) {
	t.Helper()
	r := newRig(t)
	j := newMemJournal()
	sw := &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) { return p, nil }}
	r.journal, r.swapper = j, sw
	r.start()
	return r, j, sw
}

// undoneOnDisk puts the copy of fix id in the library as a finished
// rename-route undo leaves it: the original, the copy under its hidden name,
// the fix undone now, and the journal's finished publication and undo. With
// linked set the publish went the link route, so the partial name is a
// second name of the copy. It returns the hidden name and the partial name.
func (r *rig) undoneOnDisk(j *memJournal, id string, size int, linked bool) (hidden, partial string) {
	r.t.Helper()
	return r.undoneOnDiskIn(j, r.root, id, size, linked)
}

// undoneOnDiskIn is undoneOnDisk under the library root root.
func (r *rig) undoneOnDiskIn(j *memJournal, root, id string, size int, linked bool) (hidden, partial string) {
	r.t.Helper()
	dir := filepath.Join(root, id)
	os.MkdirAll(dir, 0o755)
	orig := filepath.Join(dir, id+".mkv")
	sibling := filepath.Join(dir, id+" - direct play.mkv")
	if err := os.WriteFile(orig, []byte("the original "+id), 0o644); err != nil {
		r.t.Fatal(err)
	}
	job := id + "-1"
	hidden = swap.UndoneName(sibling, job)
	if err := os.WriteFile(hidden, make([]byte, size), 0o644); err != nil {
		r.t.Fatal(err)
	}
	if linked {
		partial, _ = fix.PartialPath(sibling, job)
		if err := os.Link(hidden, partial); err != nil {
			r.t.Fatal(err)
		}
	}
	now := r.clk.Now()
	r.store.SaveFix(Record{ID: id, Batch: "b-" + id, SourceID: "src-" + id, ServerPath: orig, LocalPath: orig,
		Remedy: RemedyP7MELToP81, State: StateUndone, Attempts: 1, QueuedAt: now, UndoneAt: now,
		UndoJournalID: job + "-undo-x", Result: &fix.Result{Sibling: sibling}})
	ident := fsops.Identity{Size: int64(size)}
	j.Save(swap.Record{JobID: job, Op: swap.OpKeepBoth, Path: sibling, Converted: partial, NewFile: ident, State: swap.StateDone})
	j.Save(swap.Record{JobID: job + "-undo-x", Op: swap.OpUndoKeepBoth, Undoes: job, Path: sibling, Quarantine: hidden,
		Converted: partial, Source: orig, NewFile: ident, State: swap.StateDone})
	return hidden, partial
}

func present(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Lstat(p)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func outcomes(run PurgeRun) []string {
	var out []string
	for _, a := range run.Acted {
		out = append(out, a.Outcome)
	}
	return out
}

func TestPurgeRemovesAnUndoneCopyOnlyAfterTheRetentionDays(t *testing.T) {
	r, j, done := publishedRig(t, hideOnDisk)
	if _, _, err := r.w.Undo(done.ID); err != nil {
		t.Fatal(err)
	}
	undoneAt := r.clk.Now()
	hidden := swap.UndoneName(done.Result.Sibling, done.JobID())

	items, err := r.w.PurgePlan()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Kind != swap.PurgeUndoneCopy || items[0].Name != hidden || items[0].State != purge.Waiting ||
		!items[0].EligibleAt.Equal(undoneAt.Add(14*day)) || items[0].FixID != done.ID {
		t.Fatalf("plan before the retention days: %+v", items)
	}
	run, err := purgeShown(r.w)
	if err != nil || len(run.Acted) != 0 || run.Removed != 0 || !present(t, hidden) {
		t.Fatalf("a run before the retention days: %+v %v", run, err)
	}

	r.clk.Advance(14 * day)
	if items, _ := r.w.PurgePlan(); len(items) != 1 || items[0].State != purge.Eligible {
		t.Fatalf("plan after the retention days: %+v", items)
	}
	if present(t, hidden) != true {
		t.Fatal("the dry run removed the name")
	}
	run, err = purgeShown(r.w)
	if err != nil || run.Removed != 1 || run.Conflict || run.Stopped != "" || len(run.Acted) != 1 || run.Acted[0].Outcome != PurgeRemoved {
		t.Fatalf("the run: %+v %v", run, err)
	}
	if present(t, hidden) {
		t.Fatal("the hidden copy is still there")
	}
	if b, err := os.ReadFile(done.LocalPath); err != nil || len(b) != 10 {
		t.Fatalf("the original changed: %d %v", len(b), err)
	}
	if got := j.get(run.Acted[0].JobID); got.Op != swap.OpPurge || got.State != swap.StateDone || got.Purges != done.JobID() ||
		!strings.HasPrefix(run.Acted[0].JobID, done.JobID()+"-purge-") {
		t.Fatalf("journal: %+v", got)
	}
	if len(run.Items) != 1 || run.Items[0].State != purge.Gone || !strings.Contains(run.Items[0].Reason, run.Acted[0].JobID) {
		t.Fatalf("the plan after the run: %+v", run.Items)
	}
	if got := r.state(done.ID); got.State != StateUndone {
		t.Fatalf("the purge changed the fix: %+v", got)
	}
	if run, err := purgeShown(r.w); err != nil || len(run.Acted) != 0 {
		t.Fatalf("a second run acted: %+v %v", run, err)
	}
}

// A library kept 0 days: the undone copy is eligible at the undo itself, and
// a person's run removes it at once (the idle rule still holds the run).
func TestPurgeWithNoRetentionDaysIsEligibleAtTheUndo(t *testing.T) {
	r, _, done := publishedRig(t, hideOnDisk)
	r.mu.Lock()
	r.ps.RetentionDays = 0
	r.mu.Unlock()
	if _, _, err := r.w.Undo(done.ID); err != nil {
		t.Fatal(err)
	}
	undoneAt := r.clk.Now()
	hidden := swap.UndoneName(done.Result.Sibling, done.JobID())
	items, err := r.w.PurgePlan()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].State != purge.Eligible || !items[0].EligibleAt.Equal(undoneAt) {
		t.Fatalf("plan at 0 days: %+v", items)
	}
	if dates, err := r.w.PurgeDates(); err != nil || !dates[done.ID].Equal(undoneAt) {
		t.Fatalf("purge date at 0 days: %v %v", dates, err)
	}
	r.playing.Store(true)
	if run, err := purgeShown(r.w); !errors.Is(err, ErrPurgeWaiting) || len(run.Acted) != 0 || !present(t, hidden) {
		t.Fatalf("0 days skipped the idle rule: %+v %v", run, err)
	}
	r.playing.Store(false)
	run, err := purgeShown(r.w)
	if err != nil || run.Removed != 1 || present(t, hidden) {
		t.Fatalf("the run at 0 days: %+v %v", run, err)
	}
}

func TestPurgeIsRefusedWhileFixesAreOff(t *testing.T) {
	j := newMemJournal()
	w := New(Config{Store: &memStore{recs: map[string]Record{}}, Journal: j, Swapper: &fakeSwapper{j: j}, Disabled: true})
	if _, err := purgeShown(w); !errors.Is(err, ErrPurgeOff) {
		t.Fatalf("fixes off: %v", err)
	}
	if _, err := New(Config{Store: &memStore{recs: map[string]Record{}}}).PurgePlan(); !errors.Is(err, errNoJournal) {
		t.Fatalf("no journal: %v", err)
	}
}

func TestPurgeWaitsWhileSomethingPlays(t *testing.T) {
	r, _, sw := purgeRig(t)
	hidden, _ := r.undoneOnDisk(r.journal.(*memJournal), "a", 5, false)
	r.clk.Advance(15 * day)
	r.playing.Store(true)
	run, err := purgeShown(r.w)
	if !errors.Is(err, ErrPurgeWaiting) || run.Waiting == nil || run.Waiting.Reason != analysis.WaitPlayback || len(run.Acted) != 0 {
		t.Fatalf("%+v %v", run, err)
	}
	if !present(t, hidden) || len(sw.purges()) != 0 {
		t.Fatal("a waiting run removed something")
	}
	if len(run.Items) != 1 || run.Items[0].State != purge.Eligible {
		t.Fatalf("the list beside the wait: %+v", run.Items)
	}
	r.playing.Store(false)
	if run, err := purgeShown(r.w); err != nil || run.Removed != 1 || present(t, hidden) {
		t.Fatalf("after playback ended: %+v %v", run, err)
	}
}

func TestPurgeRunsOneAtATime(t *testing.T) {
	r, _, _ := purgeRig(t)
	r.w.purging.Lock()
	_, err := purgeShown(r.w)
	r.w.purging.Unlock()
	if !errors.Is(err, ErrPurgeRunning) {
		t.Fatalf("a second run: %v", err)
	}
}

func TestPurgeSkipsARootWhoseProbeFailed(t *testing.T) {
	r, j, sw := purgeRig(t)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	for name, set := range map[string]func(){
		"probe error":   func() { r.probeErr = errors.New("permission denied") },
		"nothing works": func() { r.probeErr, r.caps = nil, fsops.Capabilities{} },
	} {
		r.mu.Lock()
		set()
		r.mu.Unlock()
		run, err := purgeShown(r.w)
		if err != nil || len(run.Acted) != 0 || len(run.Items) != 1 || run.Items[0].State != purge.Waiting ||
			!strings.Contains(run.Items[0].Reason, "probe") {
			t.Fatalf("%s: %+v %v", name, run, err)
		}
	}
	if !present(t, hidden) || len(sw.purges()) != 0 {
		t.Fatal("a run on an unprobed root removed something")
	}
}

// PurgeDates gives each undone fix the time its copy becomes eligible, also
// on a root whose probe fails (the probe holds a name back, the date stays),
// and nothing for a fix whose copy is gone.
func TestPurgeDatesNameWhenEachUndoneCopyBecomesEligible(t *testing.T) {
	r, j, _ := purgeRig(t)
	r.undoneOnDisk(j, "a", 5, false)
	undoneA := r.clk.Now()
	r.clk.Advance(day)
	hiddenB, _ := r.undoneOnDisk(j, "b", 5, true)
	undoneB := r.clk.Now()
	r.mu.Lock()
	r.probeErr = errors.New("permission denied")
	r.mu.Unlock()

	dates, err := r.w.PurgeDates()
	if err != nil || len(dates) != 2 || !dates["a"].Equal(undoneA.Add(14*day)) || !dates["b"].Equal(undoneB.Add(14*day)) {
		t.Fatalf("dates: %v %v", dates, err)
	}
	if err := os.Remove(hiddenB); err != nil {
		t.Fatal(err)
	}
	partialB, _ := fix.PartialPath(filepath.Join(r.root, "b", "b - direct play.mkv"), "b-1")
	os.Remove(partialB)
	if dates, err := r.w.PurgeDates(); err != nil || len(dates) != 1 || dates["b"] != (time.Time{}) {
		t.Fatalf("a gone copy has a date: %v %v", dates, err)
	}
	if dates, err := New(Config{Store: &memStore{recs: map[string]Record{}}}).PurgeDates(); err != nil || len(dates) != 0 {
		t.Fatalf("no journal: %v %v", dates, err)
	}
}

func TestPurgeSkipsARootWithARunningFix(t *testing.T) {
	r, j, _ := purgeRig(t)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	release := make(chan struct{})
	r.mu.Lock()
	r.run = func(ctx context.Context, jb fix.Job) (fix.Result, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return fix.Result{}, ctx.Err()
		}
		return fix.Result{Sibling: filepath.Join(filepath.Dir(jb.Original), "copy.mkv"),
			Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}, nil
	}
	r.mu.Unlock()
	r.enqueue(r.film("B", 10))
	r.until("B running", func() bool { return r.w.Status().Running != nil })

	run, err := purgeShown(r.w)
	if err != nil || len(run.Acted) != 0 || len(run.Items) != 1 || run.Items[0].State != purge.Waiting ||
		!strings.Contains(run.Items[0].Reason, `"B" is being fixed`) || !present(t, hidden) {
		t.Fatalf("a run while a fix runs on the root: %+v %v", run, err)
	}
	close(release)
	r.until("B done", func() bool { return r.w.Status().Running == nil })
	if run, err := purgeShown(r.w); err != nil || run.Removed != 1 || present(t, hidden) {
		t.Fatalf("after the fix ended: %+v %v", run, err)
	}
}

func TestPurgeStopsAtTheFirstConflict(t *testing.T) {
	r, j, sw := purgeRig(t)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		p.State, p.Note = swap.StateConflict, "the name no longer holds the copy; nothing removed"
		return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
	}
	run, err := purgeShown(r.w)
	if err != nil || !run.Conflict || run.Removed != 0 || len(run.Acted) != 1 || run.Acted[0].Outcome != PurgeConflict ||
		!strings.Contains(run.Stopped, "a person decides") {
		t.Fatalf("%+v %v", run, err)
	}
	if got := sw.purges(); len(got) != 1 || got[0] != a {
		t.Fatalf("names acted on: %v", got)
	}
	if !present(t, a) || !present(t, b) {
		t.Fatal("a conflict removed something")
	}
	// The conflicting name waits for a person from now on; the other stays
	// eligible for the next run.
	states := map[string]purge.State{}
	for _, c := range run.Items {
		states[c.Name] = c.State
	}
	if states[a] != purge.NeedsPerson || states[b] != purge.Eligible {
		t.Fatalf("after the conflict: %v", states)
	}
}

// A conflict on the copy at the film's name (its full SHA-256 re-proof
// failed) is told as a problem with the copy, never as the hidden name
// holding the wrong file: that name may hold the film's only good source.
func TestAPurgeConflictOnTheCopyIsToldAsTheCopys(t *testing.T) {
	for name, note := range map[string]string{
		"hash mismatch":   swap.CopyHashMismatch,
		"no hash":         swap.CopyHashNotJournaled,
		"read whole fail": swap.CopyUnreadable + " (input/output error); the original is kept",
	} {
		t.Run(name, func(t *testing.T) {
			r, j, sw := purgeRig(t)
			a, _ := r.undoneOnDisk(j, "a", 5, false)
			r.clk.Advance(15 * day)
			sw.purge = func(p swap.Record) (swap.Record, error) {
				p.State, p.Note = swap.StateConflict, note+"; nothing removed"
				return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
			}
			run, err := purgeShown(r.w)
			if err != nil || !run.Conflict || run.StopCode != PurgeStopConflict {
				t.Fatalf("%+v %v", run, err)
			}
			if !strings.Contains(run.Stopped, "the copy at the film's name could not be proven") ||
				strings.Contains(run.Stopped, "no longer holds") || !strings.Contains(run.Stopped, a) {
				t.Fatalf("stopped: %s", run.Stopped)
			}
		})
	}
}

func TestARefusedOrFailedPurgeStopsTheRun(t *testing.T) {
	for name, c := range map[string]struct {
		answer  func(swap.Record) (swap.Record, error)
		outcome string
	}{
		"refused": {func(p swap.Record) (swap.Record, error) {
			p.State, p.Note = swap.StateRefused, "this platform cannot remove a name safely; nothing removed"
			return p, fmt.Errorf("%w: %s", swap.ErrPurgeRefused, p.Note)
		}, PurgeRefused},
		"database": {func(p swap.Record) (swap.Record, error) {
			return p, errors.New("journal: disk full")
		}, PurgeFailed},
	} {
		t.Run(name, func(t *testing.T) {
			r, j, sw := purgeRig(t)
			a, _ := r.undoneOnDisk(j, "a", 5, false)
			b, _ := r.undoneOnDisk(j, "b", 5, false)
			r.clk.Advance(15 * day)
			sw.purge = c.answer
			run, err := purgeShown(r.w)
			if err != nil || len(run.Acted) != 1 || run.Acted[0].Outcome != c.outcome || run.Stopped == "" || run.Conflict {
				t.Fatalf("%+v %v", run, err)
			}
			if !present(t, a) || !present(t, b) || len(sw.purges()) != 1 {
				t.Fatal("the run went on")
			}
		})
	}
}

func TestADelayedOrGoneNameDoesNotStopTheRun(t *testing.T) {
	r, j, sw := purgeRig(t)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	c, _ := r.undoneOnDisk(j, "c", 7, false)
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		switch p.Path {
		case a:
			return swap.Record{}, fmt.Errorf("%w: %s reports 2 links", swap.ErrPurgeDelayed, p.Path)
		case b:
			return swap.Record{}, fmt.Errorf("%w: %s", fsops.ErrNameGone, p.Path)
		}
		return removeOnDisk(p)
	}
	run, err := purgeShown(r.w)
	if err != nil || strings.Join(outcomes(run), ",") != "delayed,gone,removed" || run.Removed != 1 || run.FreedBytes != 7 ||
		run.Stopped != "" || run.Conflict {
		t.Fatalf("%+v %v", run, err)
	}
	if !present(t, a) || !present(t, b) || present(t, c) {
		t.Fatal("wrong names removed")
	}
}

func TestASecondNameGoesBeforeTheCopysLastName(t *testing.T) {
	r, j, sw := purgeRig(t)
	hidden, partial := r.undoneOnDisk(j, "a", 9, true)
	r.clk.Advance(15 * day)
	items, err := r.w.PurgePlan()
	if err != nil || len(items) != 2 || items[0].Kind != swap.PurgeSecondName || items[0].Keep != hidden || items[1].Name != hidden {
		t.Fatalf("plan: %+v %v", items, err)
	}
	run, err := purgeShown(r.w)
	if err != nil || run.Removed != 2 || run.FreedBytes != 9 {
		t.Fatalf("%+v %v", run, err)
	}
	if got := sw.purges(); len(got) != 2 || got[0] != partial || got[1] != hidden {
		t.Fatalf("order: %v", got)
	}
	if present(t, hidden) || present(t, partial) {
		t.Fatal("a name of the copy is left")
	}
}

func TestPurgeActsOnAtMostTwentyNames(t *testing.T) {
	r, j, sw := purgeRig(t)
	for i := range PurgeMaxNames + 2 {
		r.undoneOnDisk(j, fmt.Sprintf("f%02d", i), 3, false)
	}
	r.clk.Advance(15 * day)
	run, err := purgeShown(r.w)
	if err != nil || run.Removed != PurgeMaxNames || run.FreedBytes != 3*PurgeMaxNames || !strings.Contains(run.Stopped, "at most 20") {
		t.Fatalf("first run: removed %d, %q, %v", run.Removed, run.Stopped, err)
	}
	run, err = purgeShown(r.w)
	if err != nil || run.Removed != 2 || run.Stopped != "" {
		t.Fatalf("second run: %+v %v", run, err)
	}
	if n := len(sw.purges()); n != PurgeMaxNames+2 {
		t.Fatalf("%d names acted on", n)
	}
}

func TestReplayPassesAPurgeThrough(t *testing.T) {
	r := newRig(t)
	j := newMemJournal()
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	planned := swap.Record{JobID: "a-1-purge-x", Op: swap.OpPurge, Purges: "a-1", Kind: swap.PurgeUndoneCopy, Path: hidden,
		State: swap.StatePlanned}
	j.Save(planned)
	sw := &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) {
		p.State, p.Note = swap.StateRefused, "interrupted before the unlink; nothing removed; the next run decides again"
		return p, nil
	}}
	r.journal, r.swapper = j, sw
	r.start()
	r.until("replayed", func() bool { return j.get(planned.JobID).State == swap.StateRefused })
	if got := sw.resumes(); len(got) != 1 || got[0] != planned.JobID {
		t.Fatalf("resumed %v", got)
	}
	if got := r.state("a"); got.State != StateUndone || got.UndoJournalID != "a-1-undo-x" {
		t.Fatalf("the replayed purge changed the fix: %+v", got)
	}
	if !present(t, hidden) {
		t.Fatal("the replay removed the name")
	}
	// A refused purge removed nothing and does not block the next run.
	r.clk.Advance(15 * day)
	if run, err := purgeShown(r.w); err != nil || run.Removed != 1 {
		t.Fatalf("the run after the replay: %+v %v", run, err)
	}
}

// purgeShown is a person's run of the list as PurgePlan shows it now.
func purgeShown(w *Worker) (PurgeRun, error) {
	items, err := w.PurgePlan()
	if err != nil {
		return PurgeRun{}, err
	}
	return w.Purge(context.Background(), purge.PlanHash(items))
}

// A run acts only on the list a person saw: a stale plan hash is refused and
// nothing goes; a name that became eligible after the list was shown is
// refused with it.
func TestPurgeActsOnlyOnTheListShown(t *testing.T) {
	r, j, sw := purgeRig(t)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	shown, err := r.w.PurgePlan()
	if err != nil {
		t.Fatal(err)
	}
	hash := purge.PlanHash(shown)
	b, _ := r.undoneOnDisk(j, "b", 5, false) // undone now: waiting, not in the list's eligible names
	r.clk.Advance(15 * day)                  // now b is eligible too, but the person saw only a
	run, err := r.w.Purge(context.Background(), hash)
	if !errors.Is(err, ErrPurgeChanged) || len(run.Acted) != 0 || len(sw.purges()) != 0 || !present(t, a) || !present(t, b) {
		t.Fatalf("a changed list: %+v %v", run, err)
	}
	if run, err := r.w.Purge(context.Background(), "0000000000000000"); !errors.Is(err, ErrPurgeChanged) || len(run.Acted) != 0 {
		t.Fatalf("a made-up plan: %+v %v", run, err)
	}
	if run, err := purgeShown(r.w); err != nil || run.Removed != 2 || present(t, a) || present(t, b) {
		t.Fatalf("the list as shown now: %+v %v", run, err)
	}
}

// The idle rule holds between names: a run stops as soon as something starts
// playing, and the rest waits for the next run.
func TestPurgeStopsWhenSomethingStartsPlaying(t *testing.T) {
	r, j, sw := purgeRig(t)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		r.playing.Store(true) // playback begins while the first name goes
		return removeOnDisk(p)
	}
	run, err := purgeShown(r.w)
	if err != nil || run.Removed != 1 || len(run.Acted) != 1 || run.StopCode != PurgeStopPlaying || run.Waiting == nil {
		t.Fatalf("%+v %v", run, err)
	}
	if present(t, a) || !present(t, b) {
		t.Fatal("the run went on while something played")
	}
}

// Playback that starts after the last name of the list does not turn a
// finished run into a stopped one.
func TestAFinishedRunIsNotStoppedByLatePlayback(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		r.playing.Store(true)
		return removeOnDisk(p)
	}
	if run, err := purgeShown(r.w); err != nil || run.Removed != 1 || run.StopCode != "" || run.Waiting != nil {
		t.Fatalf("%+v %v", run, err)
	}
}

// The purge of an undone copy's last name may read the whole file (a copy a
// reboot renumbered, swap/purge_drift.go), minutes on a film. The worker's
// lock is not held across it: the status, the fix queue and the purge list
// still answer meanwhile.
func TestAPurgeThatReadsACopyWholeDoesNotHoldTheWorker(t *testing.T) {
	r, j, sw := purgeRig(t)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	reading, release := make(chan struct{}), make(chan struct{})
	sw.purgeCtx = func(ctx context.Context, p swap.Record) (swap.Record, error) {
		if ctx == nil {
			t.Error("the purge of an undone copy got no context to stop its read")
		}
		close(reading)
		<-release
		return removeOnDisk(p)
	}
	type result struct {
		run PurgeRun
		err error
	}
	done := make(chan result, 1)
	go func() {
		run, err := purgeShown(r.w)
		done <- result{run, err}
	}()
	<-reading
	answered := make(chan struct{})
	go func() {
		r.w.Status()
		if _, err := r.w.PurgePlan(); err != nil {
			t.Error(err)
		}
		close(answered)
	}()
	select {
	case <-answered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the worker did not answer while a purge read a copy whole")
	}
	close(release)
	res := <-done
	if res.err != nil || res.run.Removed != 1 || present(t, hidden) {
		t.Fatalf("%+v %v", res.run, res.err)
	}
}

// The idle rule inside one name: playback that starts while an undone copy
// is read whole stops the read, nothing is removed, and the run waits.
func TestPlaybackStopsAPurgeThatReadsACopyWhole(t *testing.T) {
	r, j, sw := purgeRig(t)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	r.clk.Advance(15 * day)
	reading := make(chan struct{})
	var once sync.Once
	sw.purgeCtx = func(ctx context.Context, p swap.Record) (swap.Record, error) {
		once.Do(func() { close(reading) })
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			t.Error("playback did not stop the read")
		}
		p.State = swap.StateRefused
		return p, fmt.Errorf("%w: stopped while the copy was read whole for its SHA-256; nothing removed", swap.ErrPurgeRefused)
	}
	type result struct {
		run PurgeRun
		err error
	}
	done := make(chan result, 1)
	go func() {
		run, err := purgeShown(r.w)
		done <- result{run, err}
	}()
	<-reading
	r.playing.Store(true)
	var res result
	for got := false; !got; {
		r.clk.Advance(r.w.cfg.CheckEvery)
		select {
		case res = <-done:
			got = true
		case <-time.After(20 * time.Millisecond):
		}
	}
	if res.err != nil || res.run.Removed != 0 || len(res.run.Acted) != 1 || res.run.Acted[0].Outcome != PurgeRefused ||
		res.run.StopCode != PurgeStopPlaying || res.run.Waiting == nil {
		t.Fatalf("%+v %v", res.run, res.err)
	}
	if !present(t, hidden) || !present(t, b) {
		t.Fatal("a name went while something played")
	}
}

// While an undone copy is read whole the worker's lock is free, but no fix
// starts on that library root (as no purge acts on a root being fixed), and
// the plan shows the name as being purged now, not as left for a restart.
func TestNoFixStartsOnARootWhileAPurgeReadsACopyWhole(t *testing.T) {
	r, j, sw := purgeRig(t)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	reading, release := make(chan struct{}), make(chan struct{})
	sw.purgeCtx = func(ctx context.Context, p swap.Record) (swap.Record, error) {
		close(reading)
		<-release
		return removeOnDisk(p)
	}
	done := make(chan error, 1)
	go func() {
		_, err := purgeShown(r.w)
		done <- err
	}()
	<-reading
	items, err := r.w.PurgePlan()
	if err != nil || len(items) != 1 || items[0].State != purge.Waiting || !strings.Contains(items[0].Reason, "reading this copy whole now") {
		t.Fatalf("the plan during the read: %+v %v", items, err)
	}
	bID := r.enqueue(r.film("B", 10)).FixIDs["src-B"]
	if bID == "" {
		close(release)
		t.Fatal("B was not queued")
	}
	for i := 0; i < 400; i++ {
		if r.clk.Waiters() > 0 {
			r.clk.Advance(analysisCheck)
		}
		time.Sleep(2 * time.Millisecond)
		if r.state(bID).State != StateQueued {
			close(release)
			t.Fatal("a fix started on the root a purge was reading on")
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if present(t, hidden) {
		t.Fatal("the copy was not removed")
	}
	r.until("B done after the read", func() bool { return r.state(bID).State == StateDone })
}

// A person's run comes from a request: the whole read does not end when the
// client stops waiting (the CLI gives up after 5 minutes).
func TestARequestThatEndsDoesNotStopTheWholeRead(t *testing.T) {
	r, j, sw := purgeRig(t)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	reading, release := make(chan struct{}), make(chan struct{})
	sw.purgeCtx = func(ctx context.Context, p swap.Record) (swap.Record, error) {
		close(reading)
		<-release
		if ctx.Err() != nil {
			t.Error("the request's end stopped the read")
		}
		return removeOnDisk(p)
	}
	items, err := r.w.PurgePlan()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan PurgeRun, 1)
	go func() {
		run, _ := r.w.Purge(ctx, purge.PlanHash(items))
		done <- run
	}()
	<-reading
	cancel()
	time.Sleep(20 * time.Millisecond)
	close(release)
	if run := <-done; run.Removed != 1 || present(t, hidden) || run.Stopped != "" || run.StopCode != "" {
		t.Fatalf("%+v", run)
	}
}

// Only the root being read is held: a fix queued first on that root waits,
// and one queued after it on another root starts meanwhile.
func TestAFixOnAnotherRootRunsWhileAPurgeReadsACopyWhole(t *testing.T) {
	r := newRig(t)
	other := t.TempDir()
	r.extraRoots = []string{other}
	j := newMemJournal()
	sw := &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) { return p, nil }}
	r.journal, r.swapper = j, sw
	r.start()
	r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	reading, release := make(chan struct{}), make(chan struct{})
	sw.purgeCtx = func(ctx context.Context, p swap.Record) (swap.Record, error) {
		close(reading)
		<-release
		return removeOnDisk(p)
	}
	done := make(chan error, 1)
	go func() {
		_, err := purgeShown(r.w)
		done <- err
	}()
	<-reading
	bID := r.enqueue(r.film("B", 10)).FixIDs["src-B"] // on the root being read
	c := r.film("C", 10)
	dir := filepath.Join(other, "C")
	os.MkdirAll(dir, 0o755)
	moved := filepath.Join(dir, "C.mkv")
	if err := os.Rename(c.ServerPath, moved); err != nil {
		t.Fatal(err)
	}
	c.ServerPath = moved
	cID := r.enqueue(c).FixIDs["src-C"]
	if bID == "" || cID == "" {
		close(release)
		t.Fatalf("not queued: B %q C %q", bID, cID)
	}
	r.until("C done on the other root", func() bool { return r.state(cID).State == StateDone })
	if r.state(bID).State != StateQueued {
		close(release)
		t.Fatal("a fix started on the root being read")
	}
	r.until("B waits for the read, saying so", func() bool {
		st := r.w.Status()
		return st.Waiting != nil && st.Waiting.Reason == WaitPurgeReading
	})
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.until("B done after the read", func() bool { return r.state(bID).State == StateDone })
}
