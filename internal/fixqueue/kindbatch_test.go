package fixqueue

import (
	"testing"
	"time"
)

// A plan queues each kind of fix in its own batch: a test batch's first copy
// is its canary and holds the rest of that batch only; a batch marked
// NoCanary (a confirmed kind, an untested plan) has no canary and runs to its
// end; CancelPlanFor reaches every batch of the plan, CancelFixesFor only the
// named fixes.
func TestPerKindBatches(t *testing.T) {
	r := newRig(t)
	r.start()
	test, err := r.w.EnqueueBatch("plan-1", "plan-1/kind-a", false, []Target{r.film("A", 10), r.film("B", 10)})
	if err != nil || test.Batch != "plan-1/kind-a" {
		t.Fatalf("test batch: %+v %v", test, err)
	}
	a, b := test.FixIDs["src-A"], test.FixIDs["src-B"]
	c, d := r.film("C", 10), r.film("D", 10)
	c.NoCanary, d.NoCanary = true, true
	free, err := r.w.EnqueueBatch("plan-1", "plan-1/kind-b", false, []Target{c, d})
	if err != nil {
		t.Fatal(err)
	}
	cid, did := free.FixIDs["src-C"], free.FixIDs["src-D"]
	r.until("the unchecked batch ran", func() bool {
		return r.state(cid).State == StateDone && r.state(did).State == StateDone && r.state(a).State == StateDone
	})
	if x := r.state(a); !x.Canary || x.CanaryStatus() != CanaryWaiting || x.PlanID != "plan-1" {
		t.Fatalf("the test copy is not its batch's canary: %+v", x)
	}
	for _, id := range []string{cid, did} {
		if x := r.state(id); x.Canary || !x.NoCanary || x.Batch != "plan-1/kind-b" || x.PlanID != "plan-1" {
			t.Fatalf("an unchecked batch got a canary: %+v", x)
		}
	}
	if x := r.state(b); x.State != StateQueued {
		t.Fatalf("the test batch did not wait on its canary: %+v", x)
	}
	if _, err := r.w.EnqueueBatch("plan-1", "", false, nil); err == nil {
		t.Fatal("a batch without a name")
	}

	// A third batch of the plan waits behind nothing; cancel one fix of it,
	// then the plan's rest.
	more, err := r.w.EnqueueBatch("plan-1", "plan-1/kind-a", false, []Target{r.film("E", 10)})
	if err != nil {
		t.Fatal(err)
	}
	e := more.FixIDs["src-E"]
	if n, err := r.w.CancelFixesFor([]string{e, cid}, "swapped"); err != nil || n != 1 {
		t.Fatalf("cancel one: %d %v", n, err)
	}
	if x := r.state(e); x.State != StateCancelled || x.Reason != "swapped" {
		t.Fatalf("named fix: %+v", x)
	}
	if n, err := r.w.CancelPlanFor("plan-1", "its plan was cancelled"); err != nil || n != 1 {
		t.Fatalf("cancel the plan: %d %v", n, err)
	}
	if x := r.state(b); x.State != StateCancelled {
		t.Fatalf("the plan's queued fix: %+v", x)
	}
	if x := r.state(cid); x.State != StateDone {
		t.Fatalf("a done fix was touched: %+v", x)
	}
}

// An approval marked LapseUntilStart lapses at its time only while no fix of
// its batch has started; a started batch runs to its end.
func TestLapseUntilTheBatchStarts(t *testing.T) {
	now := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	q := Record{ID: "q", Batch: "b", State: StateQueued, ExpiresAt: past, LapseUntilStart: true}
	if !Lapsed(q, []Record{q}, now) {
		t.Fatal("nothing of its batch started, yet it did not lapse")
	}
	ran := Record{ID: "r", Batch: "b", State: StateDone, StartedAt: past}
	if Lapsed(q, []Record{q, ran}, now) {
		t.Fatal("a started batch lapsed")
	}
	other := Record{ID: "o", Batch: "other", State: StateRunning}
	if !Lapsed(q, []Record{q, other}, now) {
		t.Fatal("another batch's start kept it")
	}
	plain := q
	plain.LapseUntilStart = false
	if !Lapsed(plain, []Record{plain, ran}, now) {
		t.Fatal("a plain approval kept past its time")
	}
	// The batch's first fix started before its lapse and was interrupted back
	// to queued: its own earlier start keeps it.
	again := q
	again.LastStart = past.Add(-time.Hour)
	if Lapsed(again, []Record{again}, now) {
		t.Fatal("a fix whose own attempt started lapsed")
	}
	if Lapsed(q, []Record{q}, past.Add(-time.Hour)) || Lapsed(Record{State: StateQueued}, nil, now) {
		t.Fatal("lapsed before its time, or without one")
	}

	// In the worker: the queued second fix of a started batch runs.
	r := newRig(t)
	r.start()
	a, b := r.film("A", 10), r.film("B", 10)
	a.NoCanary, b.NoCanary = true, true
	b.ExpiresAt, b.LapseUntilStart = r.clk.Now().Add(-time.Second), true
	res, err := r.w.EnqueueBatch("plan-1", "plan-1/k", false, []Target{a, b})
	if err != nil {
		t.Fatal(err)
	}
	r.until("both ran", func() bool { return r.state(res.FixIDs["src-B"]).State == StateDone })
}
