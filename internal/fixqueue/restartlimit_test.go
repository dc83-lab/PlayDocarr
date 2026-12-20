package fixqueue

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
)

// crashOnce stands for one start of the service after it died during the
// fix's attempt: a fresh worker finds the record running and settles it.
func (r *rig) crashOnce() Record {
	r.t.Helper()
	r.build()
	if err := r.w.requeueInterrupted(); err != nil {
		r.t.Fatal(err)
	}
	return r.state("old")
}

// runningAgain stores the fix as its next attempt running, as runNext would
// before the service died during it.
func (r *rig) runningAgain(rec Record) {
	rec.Attempts++
	rec.State, rec.StartedAt, rec.LastStart = StateRunning, r.clk.now, r.clk.now
	r.store.SaveFix(rec)
}

func (r *rig) crashedFix(target Target) {
	r.store.SaveFix(Record{ID: "old", Batch: "b", SourceID: target.SourceID, ServerPath: target.ServerPath,
		Remedy: RemedyP7MELToP81, State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now,
		AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime})
}

func (r *rig) failures() []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Record
	for _, rec := range r.finished {
		if rec.State == StateFailed {
			out = append(out, rec)
		}
	}
	return out
}

func TestThreeCrashesFailTheFixAndARetryResetsTheCount(t *testing.T) {
	r := newRig(t)
	r.crashedFix(r.film("A", 10))
	for i := 1; i < MaxCrashes; i++ {
		got := r.crashOnce()
		if got.State != StateQueued || got.Crashes != i || got.Stops != 0 || got.Error != "" {
			t.Fatalf("crash %d: %+v", i, got)
		}
		r.runningAgain(got)
	}
	got := r.crashOnce()
	if got.State != StateFailed || got.Error != CrashLimitReason || got.Crashes != MaxCrashes || got.Partial != "" {
		t.Fatalf("after %d crashes: %+v", MaxCrashes, got)
	}
	if f := r.failures(); len(f) != 1 || f[0].ID != "old" || f[0].Error != CrashLimitReason {
		t.Fatalf("the failure was not told: %+v", f)
	}

	// A person's retry queues it with both counts back at zero; the attempt
	// count goes on, so the next attempt has a new job id.
	back, err := r.w.Requeue("old")
	if err != nil {
		t.Fatal(err)
	}
	if back.State != StateQueued || back.Crashes != 0 || back.Stops != 0 || back.Attempts != MaxCrashes || back.Error != "" {
		t.Fatalf("requeued: %+v", back)
	}
	r.start()
	r.until("done after the retry", func() bool { return r.state("old").State == StateDone })
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.jobs) != 1 || r.jobs[0].ID != "old-4" {
		t.Fatalf("jobs %+v", r.jobs)
	}
}

func TestTwoCrashesThenAFinishedAttemptIsDone(t *testing.T) {
	r := newRig(t)
	r.crashedFix(r.film("A", 10))
	r.runningAgain(r.crashOnce())
	if got := r.crashOnce(); got.State != StateQueued || got.Crashes != 2 {
		t.Fatalf("second crash: %+v", got)
	}
	r.start()
	r.until("done", func() bool { return r.state("old").State == StateDone })
	if f := r.failures(); len(f) != 0 {
		t.Fatalf("failed: %+v", f)
	}
}

// Playback, the window and blackouts stop an attempt by design; they never
// count as crashes, but fifty of them without one finished attempt fail the
// fix too.
func TestFiftyStopsFailTheFixButNeverCountAsCrashes(t *testing.T) {
	r := newRig(t)
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		<-ctx.Done()
		return fix.Result{Stages: []fix.StageTime{{Name: fix.StageMux, Seconds: 7}}, PeakScratchBytes: 3e9}, ctx.Err()
	}
	r.start()
	// Let run outside the window, so the hours the fake clock passes never close it.
	res, err := r.w.EnqueuePlan("p1", true, []Target{r.film("A", 10)})
	if err != nil || res.Queued != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	recs, _ := r.store.Fixes()
	id := recs[0].ID
	for i := 1; i <= MaxStops; i++ {
		r.until("running", func() bool { return r.w.Status().Running != nil })
		r.playing.Store(true)
		r.until("stopped", func() bool {
			s := r.state(id).State
			return (s == StateQueued || s == StateFailed) && r.w.Status().Running == nil
		})
		r.playing.Store(false)
		got := r.state(id)
		if got.Stops != i || got.Crashes != 0 {
			t.Fatalf("stop %d: %+v", i, got)
		}
		if i < MaxStops && got.State != StateQueued {
			t.Fatalf("stop %d ended it: %+v", i, got)
		}
	}
	got := r.state(id)
	if got.State != StateFailed || !strings.HasPrefix(got.Error, StopLimitReason+". What ended the last one: ") {
		t.Fatalf("after %d stops: %+v", MaxStops, got)
	}
	// The attempt that hit the limit keeps its measures, like any failure.
	if len(got.Stages) != 1 || got.PeakScratchBytes != 3e9 || got.FinishedAt.IsZero() {
		t.Fatalf("the last attempt's measures: %+v", got)
	}
	r.until("the failure told", func() bool { return len(r.failures()) == 1 })
	if n := r.jobCount(); n != MaxStops {
		t.Fatalf("attempts %d", n)
	}

	r.mu.Lock()
	r.run = func(_ context.Context, j fix.Job) (fix.Result, error) {
		return fix.Result{Sibling: "copy.mkv"}, nil
	}
	r.mu.Unlock()
	back, err := r.w.Requeue(id)
	if err != nil || back.Stops != 0 || back.Crashes != 0 {
		t.Fatalf("requeued: %+v %v", back, err)
	}
	r.until("done after the retry", func() bool { return r.state(id).State == StateDone })
}

// A record stored before the counts were kept reads them as zero.
func TestAnOldRecordHasNoRestartCounts(t *testing.T) {
	var rec Record
	if err := json.Unmarshal([]byte(`{"id":"x","state":"queued","attempts":7}`), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Crashes != 0 || rec.Stops != 0 || rec.Attempts != 7 {
		t.Fatalf("%+v", rec)
	}
}
