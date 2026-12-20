package fixqueue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

func (m *memStore) refuseDone(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failDone = on
}

// A correction the fix store refuses leaves the journal open, so the next
// start repeats it: a fix never reads clean while a closed journal knows
// better. For an immediate replace, a replace after seeding and a delete of the
// original.
func TestReplaySavesTheFixBeforeItClosesTheJournal(t *testing.T) {
	for _, kind := range []string{"replace", "later", "delete"} {
		t.Run(kind, func(t *testing.T) {
			openGate(t)
			r, j, sw := replaceRig(t, placement.ReplaceKeep)
			orig := r.film("A", 10).ServerPath
			job := "a-1"
			if kind != "replace" {
				job = swap.LaterReplaceJob(job)
				j.Save(swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: filepath.Join(filepath.Dir(orig), "copy.mkv"), State: swap.StateDone})
			}
			held, quarantine := swap.Names(orig, job)
			rec := Record{ID: "a", Batch: "b", SourceID: "src-A", ServerPath: orig, LocalPath: orig, Remedy: RemedyP7MELToP81,
				State: StateDone, Attempts: 1, StartedAt: r.clk.now, Result: &fix.Result{Sibling: orig, Replaced: true, HeldOriginal: held}}
			if kind == "delete" {
				rec.DeleteOriginal = &DeleteOriginal{At: r.clk.now, By: "owner"}
			}
			r.store.SaveFix(rec)
			j.Save(swap.Record{JobID: job, Op: swap.OpReplace, Path: orig, Converted: filepath.Join(filepath.Dir(orig), "copy.mkv"),
				Retention: held, Quarantine: quarantine, State: swap.StateExchanged})
			sw.resume = func(p swap.Record) (swap.Record, error) {
				p.State, p.Note, p.OriginalUnsure = swap.StateConflict, swap.OriginalNotParked, true
				return p, swap.ErrConflict
			}

			r.store.refuseDone(true)
			r.build()
			r.w.Replay()
			if got := j.get(job); got.State != swap.StateExchanged {
				t.Fatalf("the journal closed the job (%s) although the fix was not saved", got.State)
			}
			if got := r.state("a"); got.Result.OriginalUnsure {
				t.Fatalf("the store took the fix: %+v", got.Result)
			}

			r.store.refuseDone(false)
			r.build() // the next start
			r.w.Replay()
			got := r.state("a")
			if j.get(job).State != swap.StateConflict || got.State != StateDone || !got.Result.Replaced ||
				got.Result.HeldOriginal != "" || !got.Result.OriginalUnsure {
				t.Fatalf("journal %s, fix %s %+v", j.get(job).State, got.State, got.Result)
			}
			if Undoable(got) {
				t.Fatal("an undo that can only be refused is offered")
			}
			if kind == "replace" {
				return
			}
			if _, _, err := r.w.Undo("a"); !errors.Is(err, ErrNotUndoable) || !strings.Contains(err.Error(), "the film's own name") {
				t.Fatalf("undo: %v", err)
			}
		})
	}
}

func (m *memStore) refuseAll(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failAll = on
}

// Replay ends the replace of a fix the crash left running, but the fix store
// refuses the outcome, so the journal stays open. The same start then leaves
// the fix as it is, whatever it would otherwise do with an interrupted one, and
// the next start settles it with the original's place.
func TestAStartLeavesAFixWhoseReplaceTheJournalStillHolds(t *testing.T) {
	for name, edit := range map[string]func(*Record){
		"would be queued again":      func(*Record) {},
		"would reach the limit":      func(r *Record) { r.Crashes = MaxCrashes - 1 },
		"would be cancelled":         func(r *Record) { r.CancelRequested = "the plan was cancelled" },
		"names no partial, as saved": func(r *Record) { r.Partial = "" },
	} {
		t.Run(name, func(t *testing.T) {
			openGate(t)
			r, j, sw := replaceRig(t, placement.ReplaceKeep)
			target := r.film("A", 10)
			orig := target.ServerPath
			partial, err := fix.PartialPath(orig, "a-1")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(partial, []byte("the original"), 0o644); err != nil {
				t.Fatal(err)
			}
			held, quarantine := swap.Names(orig, "a-1")
			rec := Record{ID: "a", Batch: "b", SourceID: target.SourceID, ServerPath: orig, LocalPath: orig, Remedy: RemedyP7MELToP81,
				State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now, Partial: partial,
				AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime}
			edit(&rec)
			r.store.SaveFix(rec)
			j.Save(swap.Record{JobID: "a-1", Op: swap.OpReplace, Path: orig, Converted: partial, Retention: held, Quarantine: quarantine,
				State: swap.StateExchanged})
			sw.resume = func(p swap.Record) (swap.Record, error) {
				p.State, p.OriginalAt = swap.StateConflict, p.Converted
				p.Note = swap.CopyOverwritten + "; nothing was touched, the original is at " + p.Converted
				return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
			}

			r.store.refuseAll(true)
			r.build()
			r.w.Replay()
			r.store.refuseAll(false)
			if err := r.w.requeueInterrupted(); err != nil {
				t.Fatal(err)
			}
			if got := r.state("a"); !reflect.DeepEqual(got, rec) {
				t.Fatalf("the fix was changed while its replace is open:\n%+v\n%+v", got, rec)
			}
			if got := j.get("a-1").State; got != swap.StateExchanged {
				t.Fatalf("the journal closed the job: %s", got)
			}

			r.start() // the next start
			r.until("settled", func() bool { return r.state("a").State == StateFailed })
			got := r.state("a")
			if got.Attempts != 1 || got.Result == nil || got.Result.OriginalAt != partial || !strings.Contains(got.Error, partial) || r.jobCount() != 0 {
				t.Fatalf("%q %+v, %d jobs", got.Error, got.Result, r.jobCount())
			}
			if readFile(t, partial) != "the original" {
				t.Fatal("the original was discarded as a leftover")
			}
			r.refusesRetry("a", "the original is at "+partial)
		})
	}
}

// A delete of the original that read stopped (its end never reached the
// journal) and that the next start finds done: the stop goes with the note, and
// the held original is removed at the next quiet moment, as asked.
func TestADeleteOriginalReplayConfirmsIsPurged(t *testing.T) {
	openGate(t)
	r, j, sw, rec := keptRig(t)
	sibling, later := rec.Result.Sibling, swap.LaterReplaceJob(rec.JobID())
	held, quarantine := swap.Names(rec.LocalPath, later)
	if err := errors.Join(os.Rename(rec.LocalPath, held), os.Rename(sibling, rec.LocalPath)); err != nil {
		t.Fatal(err)
	}
	rec.DeleteOriginal = &DeleteOriginal{At: r.clk.Now(), By: "owner", Stopped: "the original was not deleted: the copy could not be read", Note: "an earlier note"}
	r.store.SaveFix(rec)
	j.Save(swap.Record{JobID: later, Op: swap.OpReplace, Path: rec.LocalPath, Converted: sibling, Retention: held, Quarantine: quarantine,
		Original: statOrFail(t, held), NewFile: statOrFail(t, rec.LocalPath), State: swap.StateExchanged})
	sw.resume = func(p swap.Record) (swap.Record, error) { p.State = swap.StateDone; return p, nil }

	r.build() // the next start
	r.w.Replay()
	got := r.state(rec.ID)
	if d := got.DeleteOriginal; d.Stopped != "" || d.Note != "" || !got.Result.Replaced || got.Result.HeldOriginal != held {
		t.Fatalf("%+v %+v", got.Result, d)
	}
	if runs := r.w.autoPurgeTurn(context.Background()); len(runs) != 1 || runs[0].Removed != 1 {
		t.Fatalf("%+v", runs)
	}
	if _, err := os.Lstat(held); !os.IsNotExist(err) {
		t.Fatalf("not removed: %v", err)
	}
}

// An undo of a copy whose replace after seeding stopped keeps the stop, so
// nobody reads later that no replace ever touched the library; a wait that
// never came to a replace goes with the copy. The same for an undo the next
// start finishes.
func TestAnUndoKeepsAStoppedReplace(t *testing.T) {
	const why = "the two names do not hold what the exchange left"
	for name, c := range map[string]struct {
		later  LaterReplace
		replay bool
		kept   bool
	}{
		"stopped":         {LaterReplace{Links: 2, Stopped: why}, false, true},
		"stopped, replay": {LaterReplace{Links: 2, Stopped: why}, true, true},
		"waiting":         {LaterReplace{Links: 2, Note: "it still seeds"}, false, false},
		"waiting, replay": {LaterReplace{Links: 2, Note: "it still seeds"}, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			r, j, rec := publishedRig(t, hideOnDisk)
			rec.LaterReplace = &c.later
			rec.Result.OriginalUnsure = c.kept
			r.store.SaveFix(rec)
			if !Undoable(rec) {
				t.Fatal("a copy under its own name is not offered for undo")
			}
			if c.replay {
				r.swapper.(*fakeSwapper).resume = hideOnDisk
				j.Save(swap.Record{JobID: rec.JobID() + "-undo-x", Op: swap.OpUndoKeepBoth, Undoes: rec.JobID(), Path: rec.Result.Sibling,
					Quarantine: swap.UndoneName(rec.Result.Sibling, rec.JobID()), State: swap.StatePlanned})
				r.build() // the next start
				r.w.Replay()
			} else if got, _, err := r.w.Undo(rec.ID); err != nil || (got.LaterReplace != nil) != c.kept {
				t.Fatalf("%+v %v", got.LaterReplace, err)
			}
			got := r.state(rec.ID)
			if got.State != StateUndone || (got.LaterReplace != nil) != c.kept || c.kept && !reflect.DeepEqual(*got.LaterReplace, c.later) {
				t.Fatalf("%s %+v", got.State, got.LaterReplace)
			}
		})
	}
}

// notParked is an exchange whose original could not be moved to its hidden
// name: the copy holds the film's name, the original the copy's former one.
func notParked(p swap.Record) (swap.Record, error) {
	aside := p.Path + ".aside"
	if err := errors.Join(os.Rename(p.Path, aside), os.Rename(p.Converted, p.Path), os.Rename(aside, p.Converted)); err != nil {
		return p, err
	}
	p.State, p.Note = swap.StateExchanged, "original is safe under the temp name; parking failed: input/output error"
	return p, fmt.Errorf("swap: parking the original: input/output error")
}

// park is what the next start does with it.
func park(p swap.Record) (swap.Record, error) {
	if err := os.Rename(p.Converted, p.Retention); err != nil {
		return p, err
	}
	p.State, p.Note = swap.StateDone, ""
	return p, nil
}

// A person's delete whose original could not be parked promises no deletion
// and says where the original may be; once the next start parked it, it is held
// and due.
func TestDeleteOriginalNotParkedPromisesNothing(t *testing.T) {
	openGate(t)
	r, _, sw, rec := keptRig(t)
	sibling := rec.Result.Sibling
	sw.replace, sw.resume = notParked, park
	run, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: onlyKept(t, r.w).ConfirmToken}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Films) != 1 || run.Films[0].Outcome != DeleteFailed || run.Films[0].HeldOriginal != "" || run.Films[0].Note != notParkedNote ||
		run.StopCode != PurgeStopFailed || run.Purge != nil {
		t.Fatalf("%+v", run)
	}
	got := r.state(rec.ID)
	if !got.Result.Replaced || got.Result.HeldOriginal != "" || got.Result.OriginalAt != sibling || !got.Result.OriginalUnsure ||
		got.DeleteOriginal.Stopped != "" || got.DeleteOriginal.Note != notParkedNote {
		t.Fatalf("%+v %+v", got.Result, got.DeleteOriginal)
	}
	if Undoable(got) || r.w.anyReleased() {
		t.Fatal("an original that is not parked is offered for undo, or due for deletion")
	}

	r.build() // the next start
	r.w.Replay()
	got = r.state(rec.ID)
	held, _ := swap.Names(rec.LocalPath, swap.LaterReplaceJob(rec.JobID()))
	if got.Result.HeldOriginal != held || got.Result.OriginalAt != "" || got.Result.OriginalUnsure || got.DeleteOriginal.Note != "" {
		t.Fatalf("%+v %+v", got.Result, got.DeleteOriginal)
	}
	if !Undoable(got) || !r.w.anyReleased() {
		t.Fatal("a parked original is neither offered for undo nor due")
	}
	if err := os.Remove(held); err != nil {
		t.Fatal(err)
	}
	if Undoable(got) {
		t.Fatal("an undo is offered with the original gone")
	}
}

// The same for a fix that replaces at once: it names no held original before
// the next start parked it, and then it does.
func TestAReplaceNotParkedNamesNoHeldOriginal(t *testing.T) {
	openGate(t)
	r, _, sw := replaceRig(t, placement.ReplaceKeep)
	sw.replace, sw.resume = notParked, park
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("done", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	rec := r.state(r.mustOneID())
	partial, err := fix.PartialPath(rec.LocalPath, rec.JobID())
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Result.Replaced || rec.Result.HeldOriginal != "" || rec.Result.OriginalAt != partial || !rec.Result.OriginalUnsure || Undoable(rec) {
		t.Fatalf("%+v", rec.Result)
	}
	r.build() // the next start
	r.w.Replay()
	held, _ := swap.Names(rec.LocalPath, rec.JobID())
	if got := r.state(rec.ID); got.State != StateDone || got.Result.HeldOriginal != held || got.Result.OriginalAt != "" ||
		got.Result.OriginalUnsure || !Undoable(got) {
		t.Fatalf("%s %+v", got.State, got.Result)
	}
}

// A stop told before any exchange keeps its words while the files are as it
// says, and is rewritten once, not again, when they moved.
func TestAStaleStopSaysWhereTheFilesAre(t *testing.T) {
	const why = "the library no longer replaces originals (side_by_side)"
	stop := func(res fix.Result, st State) string {
		rec := Record{State: st, Result: &res, LaterReplace: &LaterReplace{Stopped: why + staysBeside}}
		moveStaleStop(&rec)
		once := rec.LaterReplace.Stopped
		if moveStaleStop(&rec); rec.LaterReplace.Stopped != once {
			t.Fatalf("rewritten twice: %q", rec.LaterReplace.Stopped)
		}
		return once
	}
	if got := stop(fix.Result{Sibling: "/lib/copy.mkv"}, StateDone); got != why+staysBeside {
		t.Errorf("still side by side: %q", got)
	}
	if got := stop(fix.Result{Sibling: "/lib/A.mkv", Replaced: true, OriginalUnsure: true}, StateDone); !strings.HasPrefix(got, why+"; ") ||
		!strings.Contains(got, "the copy took the film's own name") {
		t.Errorf("under the film's name: %q", got)
	}
	for _, got := range []string{stop(fix.Result{}, StateFailed), stop(fix.Result{Sibling: "/lib/copy.mkv", OriginalAt: "/lib/.held"}, StateDone)} {
		if !strings.HasPrefix(got, why+"; ") || strings.Contains(got, "side by side and the original") || !strings.Contains(got, "did not end cleanly") {
			t.Errorf("moved elsewhere: %q", got)
		}
	}
}
