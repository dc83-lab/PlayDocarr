package fixqueue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// hideOnDisk is what a finished keep-both undo does on disk: the copy goes to
// its hidden name.
func hideOnDisk(r swap.Record) (swap.Record, error) {
	if err := os.Rename(r.Path, r.Quarantine); err != nil {
		return r, err
	}
	r.State = swap.StateDone
	return r, nil
}

// publishedRig is a running worker whose first fix published its copy
// through the journal; it returns that fix.
func publishedRig(t *testing.T, undo func(swap.Record) (swap.Record, error)) (*rig, *memJournal, Record) {
	t.Helper()
	return publishedRigRescan(t, undo, nil)
}

// publishedRigRescan is publishedRig with the *arr answering rescan from the
// start (nil: no *arr, nothing asked).
func publishedRigRescan(t *testing.T, undo func(swap.Record) (swap.Record, error), rescan func(RescanAsk) *ArrRescan) (*rig, *memJournal, Record) {
	t.Helper()
	r := newRig(t)
	r.rescanFn = rescan
	j := newMemJournal()
	r.journal = j
	r.swapper = &fakeSwapper{j: j, undo: undo,
		publish: func(p swap.Record) (swap.Record, error) {
			if err := os.Rename(p.Converted, p.Path); err != nil {
				return p, err
			}
			p.State = swap.StateDone
			return p, nil
		},
		resume: func(p swap.Record) (swap.Record, error) { return p, nil }}
	r.run = publishingRun
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("published", func() bool { recs, _ := r.store.Fixes(); return len(recs) == 1 && recs[0].State == StateDone })
	recs, _ := r.store.Fixes()
	return r, j, recs[0]
}

func TestUndoHidesTheCopyAndTheFixReadsUndone(t *testing.T) {
	r, j, done := publishedRig(t, hideOnDisk)
	sibling := done.Result.Sibling
	r.clk.Advance(time.Minute)

	rec, u, err := r.w.Undo(done.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != StateUndone || !rec.UndoneAt.Equal(r.clk.Now()) || rec.UndoJournalID == "" || rec.UndoJournalID != u.JobID {
		t.Fatalf("fix after undo: %+v", rec)
	}
	if u.Op != swap.OpUndoKeepBoth || u.Undoes != done.JobID() || u.State != swap.StateDone || u.Source != done.LocalPath {
		t.Fatalf("undo record: %+v", u)
	}
	if got := j.get(u.JobID); got.State != swap.StateDone {
		t.Fatalf("journal: %+v", got)
	}
	if stored := r.state(done.ID); stored.State != StateUndone || stored.UndoJournalID != u.JobID {
		t.Fatalf("stored: %+v", stored)
	}
	if _, err := os.Stat(sibling); !os.IsNotExist(err) {
		t.Fatalf("the copy is still visible: %v", err)
	}
	if _, err := os.Stat(swap.UndoneName(sibling, done.JobID())); err != nil {
		t.Fatalf("the copy's hidden name: %v", err)
	}
	if b, err := os.ReadFile(done.LocalPath); err != nil || len(b) != 10 {
		t.Fatalf("the original changed: %d %v", len(b), err)
	}

	if _, _, err := r.w.Undo(done.ID); !errors.Is(err, ErrNotUndoable) || !strings.Contains(err.Error(), "undone already") {
		t.Fatalf("a second undo: %v", err)
	}
	if _, _, err := r.w.Undo("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown fix: %v", err)
	}
	// An undone file may be fixed again: the undo cost a re-run, not data.
	if res := r.enqueue(r.film("A", 10)); res.Queued != 1 || res.AlreadyFixed != 0 {
		t.Fatalf("an undone file again: %+v", res)
	}
}

func TestUndoRefusesWhatHasNoFinishedSideBySideCopy(t *testing.T) {
	r, j, done := publishedRig(t, hideOnDisk)
	other := func(id string, st State, mod func(*Record)) {
		x := done
		x.ID, x.State = id, st
		if mod != nil {
			mod(&x)
		}
		r.store.SaveFix(x)
	}
	other("queued", StateQueued, func(x *Record) { x.Result = nil })
	other("failed", StateFailed, nil)
	other("refused", StateRefused, nil)
	other("unjournaled", StateDone, nil)
	other("replace", StateDone, nil)
	j.Save(swap.Record{JobID: "replace-1", Path: done.Result.Sibling, State: swap.StateExchanged})
	other("conflict", StateDone, nil)
	j.Save(swap.Record{JobID: "conflict-1", Op: swap.OpKeepBoth, Path: done.Result.Sibling, State: swap.StateConflict})

	for id, want := range map[string]string{
		"queued": "the fix is queued", "failed": "the fix is failed", "refused": "the fix is refused",
		"unjournaled": "holds no publication", "replace": "replace/exchanged",
		"conflict": "keep_both/conflict",
	} {
		if _, _, err := r.w.Undo(id); !errors.Is(err, ErrNotUndoable) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", id, err)
		}
	}
	if _, err := os.Stat(done.Result.Sibling); err != nil {
		t.Fatalf("a refused undo moved the copy: %v", err)
	}
}

func TestUndoWaitsForAFixRunningOnTheSameRoot(t *testing.T) {
	r, _, done := publishedRig(t, hideOnDisk)
	release := make(chan struct{})
	r.mu.Lock()
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return fix.Result{}, ctx.Err()
		}
		return fix.Result{Sibling: filepath.Join(filepath.Dir(j.Original), "copy.mkv"),
			Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}, nil
	}
	r.mu.Unlock()
	if _, err := r.w.Confirm(done.ID); err != nil {
		t.Fatal(err)
	}
	r.enqueue(r.film("B", 10))
	r.until("B running", func() bool { return r.w.Status().Running != nil })

	if _, _, err := r.w.Undo(done.ID); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), `"B"`) {
		t.Fatalf("undo while a fix runs on the root: %v", err)
	}
	if _, err := os.Stat(done.Result.Sibling); err != nil {
		t.Fatalf("a busy undo moved the copy: %v", err)
	}
	close(release)
	r.until("B done", func() bool { return r.w.Status().Running == nil })
	if rec, _, err := r.w.Undo(done.ID); err != nil || rec.State != StateUndone {
		t.Fatalf("undo after the fix ended: %+v %v", rec, err)
	}
}

func TestNoFixStartsWhileAnUndoRuns(t *testing.T) {
	var r *rig
	var started int
	r, _, done := publishedRig(t, func(u swap.Record) (swap.Record, error) {
		// B is ready to start the moment nothing plays; the undo holds the
		// worker, so it must not start until the undo returns.
		r.playing.Store(false)
		for range 5 {
			r.clk.Advance(analysisCheck)
			time.Sleep(5 * time.Millisecond)
		}
		started = r.jobCount()
		return hideOnDisk(u)
	})
	if _, err := r.w.Confirm(done.ID); err != nil {
		t.Fatal(err)
	}
	r.playing.Store(true)
	before := r.jobCount()
	r.enqueue(r.film("B", 10))
	r.until("B waits on playback", func() bool {
		st := r.w.Status()
		return st.Waiting != nil && st.Waiting.Reason == analysis.WaitPlayback
	})
	if _, _, err := r.w.Undo(done.ID); err != nil {
		t.Fatal(err)
	}
	if started != before {
		t.Fatalf("a fix started during the undo: %d jobs, want %d", started, before)
	}
	r.until("B runs after the undo", func() bool { return r.jobCount() == before+1 })
}

func TestARefusedUndoLeavesTheFixDone(t *testing.T) {
	r, _, done := publishedRig(t, func(u swap.Record) (swap.Record, error) {
		u.State, u.Note = swap.StateRefused, "this filesystem has no no-replace rename and the copy could not be taken out of view safely: x; a person may remove "+u.Path+" by hand"
		return u, fmt.Errorf("%w: %s", swap.ErrNoReplaceUnavailable, u.Note)
	})
	rec, u, err := r.w.Undo(done.ID)
	if !errors.Is(err, swap.ErrNoReplaceUnavailable) || u.State != swap.StateRefused || !strings.Contains(u.Note, "by hand") {
		t.Fatalf("%+v %v", u, err)
	}
	if rec.State != StateDone || r.state(done.ID).State != StateDone {
		t.Fatalf("a refused undo changed the fix: %+v", r.state(done.ID))
	}
}

func TestAnUnfinishedUndoIsResumedNotStartedAgain(t *testing.T) {
	r, j, done := publishedRig(t, func(u swap.Record) (swap.Record, error) {
		return u, errors.New("swap: hiding the sibling: input/output error")
	})
	rec, u, err := r.w.Undo(done.ID)
	if err == nil || u.State != swap.StatePlanned || rec.State != StateDone {
		t.Fatalf("first undo: %+v %+v %v", rec, u, err)
	}
	sw := r.swapper.(*fakeSwapper)
	sw.mu.Lock()
	sw.resume = hideOnDisk
	sw.mu.Unlock()
	rec, again, err := r.w.Undo(done.ID)
	if err != nil || again.JobID != u.JobID || rec.State != StateUndone || rec.UndoJournalID != u.JobID {
		t.Fatalf("second undo: %+v %+v %v", rec, again, err)
	}
	if got := sw.resumes(); len(got) != 1 || got[0] != u.JobID {
		t.Fatalf("resumed %v", got)
	}
	if got := j.get(u.JobID); got.State != swap.StateDone {
		t.Fatalf("journal: %+v", got)
	}
}

func TestReplayFinishesAnUndoAndTheFixReadsUndone(t *testing.T) {
	r := newRig(t)
	j := newMemJournal()
	target := r.film("A", 10)
	dir := filepath.Dir(target.ServerPath)
	sibling := filepath.Join(dir, "copy.mkv")
	os.WriteFile(sibling, []byte("the verified copy"), 0o644)
	r.store.SaveFix(Record{ID: "a", Batch: "b", SourceID: target.SourceID, ServerPath: target.ServerPath, LocalPath: target.ServerPath,
		Remedy: RemedyP7MELToP81, State: StateDone, Attempts: 1, QueuedAt: r.clk.now, Result: &fix.Result{Sibling: sibling}})
	j.Save(swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: sibling, State: swap.StateDone})
	j.Save(swap.Record{JobID: "a-1-undo-x", Op: swap.OpUndoKeepBoth, Undoes: "a-1", Path: sibling,
		Quarantine: swap.UndoneName(sibling, "a-1"), State: swap.StatePlanned})
	r.journal, r.swapper = j, &fakeSwapper{j: j, resume: hideOnDisk}
	r.start()
	r.until("undone", func() bool { return r.state("a").State == StateUndone })
	if got := r.state("a"); got.UndoJournalID != "a-1-undo-x" || got.UndoneAt.IsZero() {
		t.Fatalf("%+v", got)
	}
	if _, _, err := r.w.Undo("a"); !errors.Is(err, ErrNotUndoable) {
		t.Fatalf("undo after the replay: %v", err)
	}
}

func TestUndoNeedsFixesOnAndTellsADatabaseFailure(t *testing.T) {
	w := New(Config{Store: &memStore{recs: map[string]Record{}}, Journal: newMemJournal(), Disabled: true})
	if _, _, err := w.Undo("a"); !errors.Is(err, ErrUndoOff) {
		t.Fatalf("fixes off: %v", err)
	}

	// The real swapper over a journal that cannot write: nothing moves and
	// the error says the database failed.
	r := newRig(t)
	target := r.film("A", 10)
	sibling := filepath.Join(filepath.Dir(target.ServerPath), "copy.mkv")
	os.WriteFile(sibling, []byte("the verified copy"), 0o644)
	r.store.SaveFix(Record{ID: "a", Batch: "b", SourceID: target.SourceID, ServerPath: target.ServerPath, LocalPath: target.ServerPath,
		Remedy: RemedyP7MELToP81, State: StateDone, Attempts: 1, QueuedAt: r.clk.now, Result: &fix.Result{Sibling: sibling}})
	fj := &failingJournal{memJournal: newMemJournal()}
	fj.memJournal.Save(swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: sibling, State: swap.StateDone})
	r.journal = fj
	r.start()
	if _, _, err := r.w.Undo("a"); !errors.Is(err, ErrStore) {
		t.Fatalf("journal failure: %v", err)
	}
	if _, err := os.Stat(sibling); err != nil || r.state("a").State != StateDone {
		t.Fatalf("a failed undo changed something: %v %+v", err, r.state("a"))
	}
}

// failingJournal reads but refuses every write.
type failingJournal struct{ *memJournal }

func (failingJournal) Save(swap.Record) error { return errors.New("disk I/O error") }

func TestAFinishedUndoIsReflectedNotRunTwice(t *testing.T) {
	r, j, done := publishedRig(t, func(u swap.Record) (swap.Record, error) {
		t.Fatalf("a second undo ran for %s", u.Undoes)
		return u, nil
	})
	// The journal finished the undo, but the fix row was never saved as undone.
	prior := swap.Record{JobID: done.JobID() + "-undo-earlier", Op: swap.OpUndoKeepBoth, Undoes: done.JobID(), State: swap.StateDone}
	if err := j.Save(prior); err != nil {
		t.Fatal(err)
	}
	rec, u, err := r.w.Undo(done.ID)
	if err != nil || u.JobID != prior.JobID || rec.State != StateUndone || rec.UndoJournalID != prior.JobID {
		t.Fatalf("undo after a lost fix row: %+v %+v %v", rec, u, err)
	}
}

func TestUndoingAnUnconfirmedCanaryEndsItsBatch(t *testing.T) {
	r := newRig(t)
	j := newMemJournal()
	r.journal = j
	r.swapper = &fakeSwapper{j: j, undo: hideOnDisk,
		publish: func(p swap.Record) (swap.Record, error) {
			if err := os.Rename(p.Converted, p.Path); err != nil {
				return p, err
			}
			p.State = swap.StateDone
			return p, nil
		},
		resume: func(p swap.Record) (swap.Record, error) { return p, nil }}
	r.run = publishingRun
	r.start()
	r.enqueue(r.film("A", 10), r.film("B", 10))
	var canary Record
	r.until("the canary published", func() bool {
		recs, _ := r.store.Fixes()
		for _, x := range recs {
			if x.State == StateDone && x.Canary {
				canary = x
				return true
			}
		}
		return false
	})
	if _, _, err := r.w.Undo(canary.ID); err != nil {
		t.Fatal(err)
	}
	recs, _ := r.store.Fixes()
	if len(recs) != 2 {
		t.Fatalf("a record was deleted: %+v", recs)
	}
	for _, x := range recs {
		if x.ID != canary.ID && x.State != StateCancelled {
			t.Fatalf("the batch went on after its first copy was undone unconfirmed: %+v", x)
		}
	}
	if got := r.state(canary.ID); got.State != StateUndone {
		t.Fatalf("canary: %+v", got)
	}
}
