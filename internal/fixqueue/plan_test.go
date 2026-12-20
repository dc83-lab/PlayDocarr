package fixqueue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// A plan queues its files over several calls into one batch named by its
// id, so it has one canary; the result names each queued fix and why the
// others were skipped.
func TestAPlanIsOneBatch(t *testing.T) {
	r := newRig(t)
	r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) // nothing runs meanwhile
	r.start()
	a, b := r.film("A", 10), r.film("B", 10)
	one, err := r.w.EnqueuePlan("plan-1", false, []Target{a})
	if err != nil || one.Batch != "plan-1" || one.FixIDs["src-A"] == "" {
		t.Fatalf("%+v %v", one, err)
	}
	two, err := r.w.EnqueuePlan("plan-1", false, []Target{a, b})
	if err != nil || two.Batch != "plan-1" || two.Skipped["src-A"] != AlreadyQueuedCode || two.FixIDs["src-B"] == "" {
		t.Fatalf("%+v %v", two, err)
	}
	for _, id := range []string{one.FixIDs["src-A"], two.FixIDs["src-B"]} {
		if x := r.state(id); x.Batch != "plan-1" || x.PlanID != "plan-1" || x.OutsideWindow {
			t.Fatalf("plan fix: %+v", x)
		}
	}
	if _, err := r.w.EnqueuePlan("", false, []Target{a}); err == nil {
		t.Fatal("a plan without an id")
	}
	direct := r.enqueue(r.film("C", 10))
	if x := r.state(direct.FixIDs["src-C"]); x.PlanID != "" || x.Batch == "plan-1" || x.Batch == "" {
		t.Fatalf("direct fix: %+v", x)
	}
}

// Outside the work window only a batch a person let run now starts; the
// others keep waiting for the window.
func TestOnlyABatchAllowedToRunNowStartsOutsideTheWindow(t *testing.T) {
	r := newRig(t)
	r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) // the window is 01:00–07:00
	r.start()
	direct := r.enqueue(r.film("A", 10))
	plan, err := r.w.EnqueuePlan("plan-1", false, []Target{r.film("B", 10)})
	if err != nil {
		t.Fatal(err)
	}
	r.until("outside the window", r.waitingFor(WaitWindow))
	if n, err := r.w.AllowOutsideWindow("plan-1"); err != nil || n != 1 {
		t.Fatalf("allow: %d %v", n, err)
	}
	b := plan.FixIDs["src-B"]
	r.until("the allowed plan ran", func() bool { return r.state(b).State == StateDone })
	if x := r.state(direct.FixIDs["src-A"]); x.State != StateQueued {
		t.Fatalf("a window-bound fix ran outside the window: %+v", x)
	}
	// Queued as allowed from the start.
	later, err := r.w.EnqueuePlan("plan-2", true, []Target{r.film("C", 10)})
	if err != nil || !r.state(later.FixIDs["src-C"]).OutsideWindow {
		t.Fatalf("%+v %v", later, err)
	}
	r.until("the second plan ran", func() bool { return r.state(later.FixIDs["src-C"]).State == StateDone })
	if r.jobCount() != 2 {
		t.Fatalf("jobs %d", r.jobCount())
	}
}

// A fix whose approval lapsed is cancelled at its turn, without running.
func TestAnExpiredApprovalIsCancelledAtItsTurn(t *testing.T) {
	r := newRig(t)
	r.start()
	tg := r.film("A", 10)
	tg.ExpiresAt = r.clk.Now().Add(-time.Second)
	res, err := r.w.EnqueuePlan("plan-1", false, []Target{tg})
	if err != nil {
		t.Fatal(err)
	}
	id := res.FixIDs["src-A"]
	r.until("cancelled", func() bool { return r.state(id).State == StateCancelled })
	if x := r.state(id); x.Reason != ExpiredReason || r.jobCount() != 0 {
		t.Fatalf("%+v jobs %d", x, r.jobCount())
	}
}

// A failed fix is queued again in its own batch and runs.
func TestRequeueQueuesAFailedFixAgain(t *testing.T) {
	r := newRig(t)
	fail, publish := true, r.run
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		r.mu.Lock()
		f := fail
		r.mu.Unlock()
		if f {
			return fix.Result{}, errors.New("disk full")
		}
		return publish(ctx, j)
	}
	r.start()
	res := r.enqueue(r.film("A", 10))
	id := res.FixIDs["src-A"]
	r.until("failed", func() bool { return r.state(id).State == StateFailed })
	if _, err := r.w.Requeue("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	r.mu.Lock()
	fail = false
	r.mu.Unlock()
	got, err := r.w.Requeue(id)
	if err != nil || got.State != StateQueued || got.Error != "" || got.Batch != res.Batch {
		t.Fatalf("requeue: %+v %v", got, err)
	}
	r.until("done", func() bool { return r.state(id).State == StateDone })
	if x := r.state(id); x.Attempts != 2 || !x.Canary {
		t.Fatalf("after the retry: %+v", x)
	}
	if _, err := r.w.Requeue(id); !errors.Is(err, ErrNotRetryable) {
		t.Fatalf("requeued a done fix: %v", err)
	}
}

// An agent undoes at most one fix per plan and one per 24 hours; a person is
// not limited.
func TestAnAgentUndoesOneFixPerPlanAndPerDay(t *testing.T) {
	r, _, a := publishedRig(t, hideOnDisk)
	if _, err := r.w.Confirm(a.ID); err != nil {
		t.Fatal(err)
	}
	same, err := r.w.EnqueuePlan(a.Batch, false, []Target{r.film("C", 10)})
	if err != nil {
		t.Fatal(err)
	}
	c := same.FixIDs["src-C"]
	r.until("C published", func() bool { return r.state(c).State == StateDone })
	other := r.enqueue(r.film("B", 10))
	b := other.FixIDs["src-B"]
	r.until("B published", func() bool { return r.state(b).State == StateDone })

	got, _, err := r.w.UndoAs(a.ID, true)
	if err != nil || got.State != StateUndone || got.UndoneBy != UndoneByAgent {
		t.Fatalf("first agent undo: %+v %v", got, err)
	}
	if _, _, err := r.w.UndoAs(c, true); !errors.Is(err, ErrAgentUndoLimit) {
		t.Fatalf("second undo in the same plan: %v", err)
	}
	if _, _, err := r.w.UndoAs(b, true); !errors.Is(err, ErrAgentUndoLimit) {
		t.Fatalf("second undo within 24 hours: %v", err)
	}
	r.clk.Advance(AgentUndoWindow)
	if got, _, err := r.w.UndoAs(b, true); err != nil || got.UndoneBy != UndoneByAgent {
		t.Fatalf("an agent undo a day later: %+v %v", got, err)
	}
	if _, _, err := r.w.UndoAs(c, true); !errors.Is(err, ErrAgentUndoLimit) {
		t.Fatalf("the plan's limit does not lapse: %v", err)
	}
	if got, _, err := r.w.Undo(c); err != nil || got.UndoneBy != UndoneByOwner {
		t.Fatalf("a person's undo: %+v %v", got, err)
	}
}

// Revmux round 01: a failed fix is not retried while its last placement is
// unfinished in the journal (the next start settles it), nor when its attempt
// left a copy in place.
func TestRequeueRefusesAnUnfinishedPlacementOrAKeptCopy(t *testing.T) {
	r := newRig(t)
	j := newMemJournal()
	r.journal = j
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) { return fix.Result{}, errors.New("disk full") }
	r.start()
	res := r.enqueue(r.film("A", 10))
	id := res.FixIDs["src-A"]
	r.until("failed", func() bool { return r.state(id).State == StateFailed })
	rec := r.state(id)
	j.Save(swap.Record{JobID: rec.JobID(), Op: swap.OpKeepBoth, Path: rec.ServerPath + ".copy", State: swap.StatePlanned})
	if _, err := r.w.Requeue(id); !errors.Is(err, ErrNotRetryable) || !strings.Contains(err.Error(), "unfinished") {
		t.Fatalf("retried over an unfinished placement: %v", err)
	}
	j.Save(swap.Record{JobID: rec.JobID(), Op: swap.OpKeepBoth, Path: rec.ServerPath + ".copy", State: swap.StateConflict})
	rec.Result = &fix.Result{KeptCopy: rec.ServerPath + ".kept"}
	r.store.SaveFix(rec)
	if _, err := r.w.Requeue(id); !errors.Is(err, ErrNotRetryable) || !strings.Contains(err.Error(), "copy in place") {
		t.Fatalf("retried over a kept copy: %v", err)
	}
	rec.Result = &fix.Result{HeldOriginal: rec.ServerPath + ".held"}
	r.store.SaveFix(rec)
	if _, err := r.w.Requeue(id); !errors.Is(err, ErrNotRetryable) || !strings.Contains(err.Error(), rec.ServerPath+".held") {
		t.Fatalf("a retry would forget where the original is held: %v", err)
	}
}

// Revmux round 01: a canary that failed, or was undone before it passed,
// ends its batch: nothing queued or retried into it runs, and nothing more is
// queued into it.
func TestAnEndedCanaryHoldsItsBatchForGood(t *testing.T) {
	for _, tc := range []struct {
		name string
		rec  Record
	}{
		{"failed and undone", Record{CanaryState: CanaryFailed, State: StateUndone}},
		{"unanswered and undone", Record{CanaryState: CanaryWaiting, State: StateUndone}},
		{"failed, still published", Record{CanaryState: CanaryFailed, State: StateDone}},
	} {
		c := tc.rec
		c.ID, c.Batch, c.Canary = "c", "p1", true
		q := Record{ID: "q", Batch: "p1", State: StateQueued}
		if got, queued := nextWhere([]Record{c, q}, func(Record) bool { return true }); got != nil || !queued {
			t.Errorf("%s: the batch ran on: %v", tc.name, got)
		}
		if !endsBatch(c) {
			t.Errorf("%s: the batch is not ended", tc.name)
		}
	}
	passed := Record{ID: "c", Batch: "p1", Canary: true, CanaryState: CanaryPassed, State: StateUndone}
	if got, _ := nextWhere([]Record{passed, {ID: "q", Batch: "p1", State: StateQueued}}, func(Record) bool { return true }); got == nil {
		t.Error("a passed canary that was undone later must not hold its batch")
	}

	r := newRig(t)
	r.start()
	r.store.SaveFix(Record{ID: "c", Batch: "p1", PlanID: "p1", SourceID: "src-X", Canary: true, CanaryState: CanaryFailed, State: StateDone})
	if _, err := r.w.EnqueuePlan("p1", false, []Target{r.film("A", 10)}); !errors.Is(err, ErrBatchEnded) {
		t.Fatalf("queued into an ended batch: %v", err)
	}
}

// The agent's one undo per plan holds across the plan's batches: a plan
// queues each kind of fix (and each release of a kind) in a batch of its own.
func TestAnAgentUndoesOneFixPerPlanAcrossItsBatches(t *testing.T) {
	r, _, _ := publishedRig(t, hideOnDisk)
	x, y := r.film("X", 10), r.film("Y", 10)
	x.NoCanary, y.NoCanary = true, true
	kx, err := r.w.EnqueueBatch("plan-9", "plan-9/kind-a", false, []Target{x})
	if err != nil {
		t.Fatal(err)
	}
	ky, err := r.w.EnqueueBatch("plan-9", "plan-9/kind-b", false, []Target{y})
	if err != nil {
		t.Fatal(err)
	}
	xid, yid := kx.FixIDs["src-X"], ky.FixIDs["src-Y"]
	r.until("both published", func() bool { return r.state(xid).State == StateDone && r.state(yid).State == StateDone })
	if _, _, err := r.w.UndoAs(xid, true); err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(AgentUndoWindow)
	if _, _, err := r.w.UndoAs(yid, true); !errors.Is(err, ErrAgentUndoLimit) {
		t.Fatalf("a second agent undo in the same plan, another batch: %v", err)
	}
}

// A batch a person let run outside the window still waits out a blackout (a
// backup, a parity check), then runs.
func TestARunNowBatchWaitsOutABlackout(t *testing.T) {
	r := newRig(t)
	r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) // the window is 01:00–07:00
	r.ws.Blackouts = []work.Blackout{{Start: "11:00", End: "13:00"}}
	r.start()
	plan, err := r.w.EnqueuePlan("plan-1", true, []Target{r.film("B", 10)})
	if err != nil {
		t.Fatal(err)
	}
	r.until("waiting out the blackout", r.waitingFor(WaitWindow))
	b := plan.FixIDs["src-B"]
	if x := r.state(b); x.State != StateQueued {
		t.Fatalf("ran in a blackout: %+v", x)
	}
	r.clk.Advance(61 * time.Minute)
	r.until("ran after the blackout", func() bool { return r.state(b).State == StateDone })
}
