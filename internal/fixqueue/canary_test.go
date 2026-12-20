package fixqueue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
)

// Two batches each publish a canary; rejecting one fails only that canary and
// cancels only its own batch, while the other batch goes on once confirmed.
func TestRejectingACanaryEndsOnlyItsBatch(t *testing.T) {
	r := newRig(t)
	r.start()
	one := r.enqueue(r.film("A", 10), r.film("B", 10))
	two := r.enqueue(r.film("C", 10), r.film("D", 10))
	if one.Batch == "" || two.Batch == "" || one.Batch == two.Batch {
		t.Fatalf("batches %q %q", one.Batch, two.Batch)
	}
	bySource := func() map[string]Record {
		recs, _ := r.store.Fixes()
		m := map[string]Record{}
		for _, x := range recs {
			m[x.SourceID] = x
		}
		return m
	}
	r.until("both canaries published", func() bool {
		m := bySource()
		return m["src-A"].State == StateDone && m["src-C"].State == StateDone
	})
	m := bySource()
	a, b, c, d := m["src-A"], m["src-B"], m["src-C"], m["src-D"]
	for _, x := range []Record{a, c} {
		if !x.Canary || x.CanaryState != CanaryWaiting || x.CanaryStatus() != CanaryWaiting || !x.AwaitsCanaryAnswer() {
			t.Fatalf("canary not waiting: %+v", x)
		}
	}
	if b.State != StateQueued || d.State != StateQueued {
		t.Fatalf("a batch did not wait on its canary: %+v %+v", b, d)
	}

	got, n, err := r.w.Reject(a.ID)
	if err != nil || n != 1 {
		t.Fatalf("reject: %d %v", n, err)
	}
	if got.State != StateDone || got.CanaryState != CanaryFailed || got.CanaryBy != CanaryByOwner || !got.ConfirmedAt.IsZero() {
		t.Fatalf("rejected canary: %+v", got)
	}
	if x := r.state(b.ID); x.State != StateCancelled || x.Reason == "" {
		t.Fatalf("the rest of the rejected batch: %+v", x)
	}
	if x := r.state(d.ID); x.State != StateQueued {
		t.Fatalf("the other batch was touched: %+v", x)
	}
	// A rejected canary is answered: neither a second reject nor a confirm.
	if _, _, err := r.w.Reject(a.ID); !errors.Is(err, ErrNotCanary) {
		t.Fatalf("rejected twice: %v", err)
	}
	if _, err := r.w.Confirm(a.ID); !errors.Is(err, ErrNotCanary) {
		t.Fatalf("confirmed a rejected canary: %v", err)
	}
	if _, _, err := r.w.Reject(d.ID); !errors.Is(err, ErrNotCanary) {
		t.Fatalf("rejected a queued fix: %v", err)
	}
	if _, _, err := r.w.Reject("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected an unknown fix: %v", err)
	}

	if _, err := r.w.ConfirmBy(c.ID, "someone"); err == nil {
		t.Fatal("an unknown settler confirmed a canary")
	}
	// Decision F: playback never passes a canary, not even a waiting one.
	if _, err := r.w.ConfirmBy(c.ID, CanaryByPlayback); err == nil || r.state(c.ID).CanaryState != CanaryWaiting {
		t.Fatalf("playback passed a canary: %v %+v", err, r.state(c.ID))
	}
	conf, err := r.w.ConfirmBy(c.ID, CanaryByOwner)
	if err != nil || conf.CanaryState != CanaryPassed || conf.CanaryBy != CanaryByOwner || conf.ConfirmedAt.IsZero() {
		t.Fatalf("confirm: %+v %v", conf, err)
	}
	if x := r.state(c.ID); x.CanaryBy != CanaryByOwner {
		t.Fatalf("stored: %+v", x)
	}
	r.until("the other batch went on", func() bool { return r.state(d.ID).State == StateDone })
	if x := r.state(d.ID); x.Canary || x.CanaryState != "" {
		t.Fatalf("a second canary in one batch: %+v", x)
	}
	if x := r.state(b.ID); x.State != StateCancelled || r.jobCount() != 3 {
		t.Fatalf("the cancelled fix ran: %+v, %d jobs", x, r.jobCount())
	}
}

// CancelBatch cancels one batch's queued fixes and leaves the others queued.
func TestCancelBatchKeepsTheRecordsAndOtherBatches(t *testing.T) {
	r := newRig(t)
	r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) // closed: nothing starts
	r.start()
	one := r.enqueue(r.film("A", 10), r.film("B", 10))
	two := r.enqueue(r.film("C", 10))
	n, err := r.w.CancelBatch(one.Batch)
	if err != nil || n != 2 {
		t.Fatalf("cancel: %d %v", n, err)
	}
	recs, _ := r.store.Fixes()
	if len(recs) != 3 {
		t.Fatalf("records deleted: %+v", recs)
	}
	for _, x := range recs {
		want := StateCancelled
		if x.Batch == two.Batch {
			want = StateQueued
		}
		if x.State != want {
			t.Fatalf("%s: %s, want %s", x.SourceID, x.State, want)
		}
	}
	if n, err := r.w.CancelBatch(one.Batch); err != nil || n != 0 {
		t.Fatalf("second cancel: %d %v", n, err)
	}
	if rec, _ := next(recs); rec == nil || rec.Batch != two.Batch {
		t.Fatalf("next picked %+v", rec)
	}
}

// A batch whose canary runs when it is cancelled: the running fix finishes,
// the rest of the batch is cancelled.
func TestCancelBatchLetsTheRunningFixFinish(t *testing.T) {
	r := newRig(t)
	release := make(chan struct{})
	base := r.run
	r.run = func(ctx2 context.Context, j fix.Job) (fix.Result, error) {
		<-release
		return base(ctx2, j)
	}
	r.start()
	res := r.enqueue(r.film("A", 10), r.film("B", 10))
	r.until("first running", func() bool { return r.w.Status().Running != nil })
	running := r.w.Status().Running.ID
	if n, err := r.w.CancelBatch(res.Batch); err != nil || n != 1 {
		t.Fatalf("cancel: %d %v", n, err)
	}
	close(release)
	r.until("the running fix finished", func() bool { return r.state(running).State == StateDone })
	recs, _ := r.store.Fixes()
	for _, x := range recs {
		if x.ID != running && x.State != StateCancelled {
			t.Fatalf("not cancelled: %+v", x)
		}
	}
}

// Records stored before canary states were kept read as they did then.
func TestOldRecordsReadTheirCanaryState(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		rec  Record
		want string
	}{
		{Record{State: StateDone}, ""},
		{Record{State: StateDone, Canary: true}, CanaryWaiting},
		{Record{State: StateDone, Canary: true, ConfirmedAt: at}, CanaryPassed},
		{Record{State: StateDone, Canary: true, CanaryState: CanaryFailed}, CanaryFailed},
	} {
		if got := c.rec.CanaryStatus(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.rec, got, c.want)
		}
	}
	// An old unconfirmed canary still holds its batch; an old confirmed one does not.
	held := []Record{
		{ID: "c", Batch: "b", State: StateDone, Canary: true},
		{ID: "q", Batch: "b", State: StateQueued},
	}
	if rec, queued := next(held); rec != nil || !queued {
		t.Fatalf("an old waiting canary did not hold its batch: %+v", rec)
	}
	held[0].ConfirmedAt = at
	if rec, _ := next(held); rec == nil || rec.ID != "q" {
		t.Fatalf("an old confirmed canary held its batch: %+v", rec)
	}
	held[0].CanaryState = CanaryFailed
	if rec, _ := next(held); rec != nil {
		t.Fatalf("a failed canary let its batch go on: %+v", rec)
	}
}

// "Fix the rest untested" lets the batch go on (its canary passes) but
// confirms nothing: no confirmed_at.
func TestAnUntestedReleasePassesWithoutConfirming(t *testing.T) {
	r := newRig(t)
	r.start()
	res := r.enqueue(r.film("A", 10), r.film("B", 10))
	a := res.FixIDs["src-A"]
	r.until("the canary waits", func() bool { return r.state(a).CanaryStatus() == CanaryWaiting })
	got, err := r.w.ConfirmBy(a, CanaryByUntested)
	if err != nil || got.CanaryStatus() != CanaryPassed || got.CanaryBy != CanaryByUntested || !got.ConfirmedAt.IsZero() {
		t.Fatalf("untested release: %+v %v", got, err)
	}
	r.until("the rest ran", func() bool { return r.state(res.FixIDs["src-B"]).State == StateDone })
}
