package fixqueue

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
)

// keptFolder makes the fix's kept folder in the rig's scratch, as a stopped
// conversion leaves it.
func (r *rig) keptFolder(id string) string {
	r.t.Helper()
	dir, err := fix.KeptDir(r.scratch, id)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "video.hevc"), []byte("converted"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return dir
}

func gone(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Stat(dir)
	return os.IsNotExist(err)
}

// Every attempt of one fix names the same kept folder (the fix's id, not the
// attempt's); a stopped attempt's folder stays while the fix is queued, and
// goes once the fix is done.
func TestKeptConversionLastsAcrossAttemptsOfOneFix(t *testing.T) {
	r := newRig(t)
	block := make(chan struct{})
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		r.keptFolder(j.Keep) // what a stop after the convert leaves
		select {
		case <-ctx.Done():
			return fix.Result{}, ctx.Err()
		case <-block:
			return fix.Result{Sibling: "x"}, nil
		}
	}
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("running", func() bool { return r.w.Status().Running != nil })
	r.playing.Store(true)
	r.until("back in the queue", func() bool {
		recs, _ := r.store.Fixes()
		return recs[0].State == StateQueued && r.w.Status().Running == nil
	})
	id := r.mustOneID()
	dir, _ := fix.KeptDir(r.scratch, id)
	if gone(t, dir) {
		t.Fatal("a queued fix lost its kept conversion")
	}
	r.playing.Store(false)
	close(block)
	r.until("done", func() bool { return r.state(id).State == StateDone })
	r.mu.Lock()
	jobs := append([]fix.Job(nil), r.jobs...)
	r.mu.Unlock()
	if len(jobs) != 2 || jobs[0].Keep != id || jobs[1].Keep != id || jobs[0].ID == jobs[1].ID {
		t.Fatalf("jobs %+v", jobs)
	}
	r.until("kept folder removed", func() bool { return gone(t, dir) })
}

// A fix that fails for good, is stopped by a person, or is cancelled while
// queued loses its kept conversion.
func TestKeptConversionIsRemovedWhenTheFixEnds(t *testing.T) {
	t.Run("failed", func(t *testing.T) {
		r := newRig(t)
		r.run = func(_ context.Context, j fix.Job) (fix.Result, error) {
			r.keptFolder(j.Keep)
			return fix.Result{}, os.ErrInvalid
		}
		r.start()
		r.enqueue(r.film("A", 10))
		id := r.mustOneID()
		r.until("failed", func() bool { return r.state(id).State == StateFailed })
		dir, _ := fix.KeptDir(r.scratch, id)
		r.until("kept folder removed", func() bool { return gone(t, dir) })
	})
	t.Run("stopped by a person", func(t *testing.T) {
		r := newRig(t)
		r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
			r.keptFolder(j.Keep)
			<-ctx.Done()
			return fix.Result{}, ctx.Err()
		}
		r.start()
		r.enqueue(r.film("A", 10))
		r.until("running", func() bool { return r.w.Status().Running != nil })
		if _, err := r.w.Stop(); err != nil {
			t.Fatal(err)
		}
		id := r.mustOneID()
		r.until("failed", func() bool { return r.state(id).State == StateFailed })
		dir, _ := fix.KeptDir(r.scratch, id)
		r.until("kept folder removed", func() bool { return gone(t, dir) })
	})
	t.Run("cancelled while queued", func(t *testing.T) {
		r := newRig(t)
		r.playing.Store(true) // nothing starts
		r.start()
		res := r.enqueue(r.film("A", 10))
		id := r.mustOneID()
		dir := r.keptFolder(id)
		if _, err := r.w.CancelBatch(res.Batch); err != nil {
			t.Fatal(err)
		}
		if r.state(id).State != StateCancelled || !gone(t, dir) {
			t.Fatalf("state %s, kept folder gone: %v", r.state(id).State, gone(t, dir))
		}
	})
}

// At a start, and before every attempt, kept folders of fixes that ended (or
// are gone from the store) are removed; a queued fix's stays.
func TestKeptFoldersOfEndedFixesAreSweptAtStart(t *testing.T) {
	r := newRig(t)
	r.playing.Store(true) // the queued fix waits
	target := r.film("A", 10)
	queued := Record{ID: "queued1", Batch: "b", SourceID: target.SourceID, ServerPath: target.ServerPath, Remedy: RemedyP7MELToP81,
		State: StateQueued, QueuedAt: r.clk.now, AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime}
	done := queued
	done.ID, done.State, done.SourceID = "done1", StateDone, "src-other"
	r.store.SaveFix(queued)
	r.store.SaveFix(done)
	keepDir := r.keptFolder("queued1")
	doneDir := r.keptFolder("done1")
	strayDir := r.keptFolder("nofix1")
	other := filepath.Join(r.scratch, "something-else")
	os.MkdirAll(other, 0o700)
	r.start()
	r.until("swept", func() bool { return gone(t, doneDir) && gone(t, strayDir) })
	if gone(t, keepDir) {
		t.Fatal("a queued fix's kept conversion was swept")
	}
	if gone(t, other) {
		t.Fatal("a folder that is not a kept conversion was removed")
	}
}
