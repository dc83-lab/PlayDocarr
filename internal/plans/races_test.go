package plans

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// A proposal reads what the device remembers about a kind under the plan
// lock "Don't offer" takes: a "Don't offer" answered while a proposal sorts
// its kinds waits for it, then refuses the new plan's films too. A kind
// refused a moment earlier is never queued by a proposal that started before
// the refusal.
func TestDontOfferDuringAProposalRefusesItsFilms(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "a", "b")
	rec := r.publish(p, "a")
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: "no_picture"})
	w := r.open(KindWrong, "", rec.ID)
	if len(w) != 1 {
		t.Fatalf("wrong decision: %+v", w)
	}
	r.fileAs("x", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("y", 20, fixqueue.RemedyP7MELToP81)

	// The owner answers "Don't offer" while the proposal reads the device's
	// memory of the kind (its bound apps are read first).
	bound := r.svc.cfg.BoundClients
	var fired atomic.Bool
	answered := make(chan error, 1)
	early := false
	r.svc.cfg.BoundClients = func(id string) ([]string, error) {
		if fired.CompareAndSwap(false, true) {
			go func() {
				_, err := r.svc.ResolveWith(w[0].ID, Answer{Resolution: ResolutionDontOffer}, owner)
				answered <- err
			}()
			select {
			case err := <-answered:
				early = true // the answer ran inside the proposal's read: the race is open
				answered <- err
			case <-time.After(100 * time.Millisecond):
			}
		}
		return bound(id)
	}
	q, created, err := r.svc.Propose(context.Background(), ProposeRequest{
		BuildRequest: BuildRequest{Device: "dev1", SourceIDs: []string{"x", "y"}}, By: agent})
	if err != nil || !created {
		t.Fatalf("propose: %v %v", created, err)
	}
	if err := <-answered; err != nil {
		t.Fatalf("don't offer: %v", err)
	}
	if early {
		t.Fatal("\"Don't offer\" was answered while a proposal read the kind's memory")
	}
	q, _ = r.svc.Get(q.ID)
	for _, src := range []string{"x", "y"} {
		if it := item(q, src); it.State != string(fixqueue.StateRefused) {
			t.Fatalf("%s of a proposal that raced \"Don't offer\": %+v", src, it)
		}
	}
	recs, _ := r.fixes.Records()
	for _, x := range recs {
		if x.PlanID == q.ID && x.State == fixqueue.StateQueued {
			t.Fatalf("a refused kind is queued: %+v", x)
		}
	}
}

// A swap whose cancel of the old test fails — the worker started it just
// then, or the queue refused — keeps the old test: it stays the kind's test,
// its fix is not cancelled or marked, and the chosen film stays held.
func TestASwapWhoseCancelFailsKeepsTheOldTest(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "a", "b")
	old := r.recOf(p, "a")
	r.fixes.beforeCancel = func() {
		r.fixes.set(old.ID, func(x *fixqueue.Record) { x.State, x.StartedAt = fixqueue.StateRunning, r.clock() })
	}
	got, err := r.svc.SwapTest(p.ID, "b", owner)
	if !errors.Is(err, ErrBadRequest) {
		t.Fatalf("a swap of a test that started meanwhile: %v", err)
	}
	if a, b := item(got, "a"), item(got, "b"); !a.Test || a.State != string(fixqueue.StateRunning) || b.Test || b.State != ItemHeld {
		t.Fatalf("after a late swap: %+v %+v", a, b)
	}
	if x := r.recOf(p, "a"); x.State != fixqueue.StateRunning || x.CancelRequested != "" {
		t.Fatalf("the started test's fix: %+v", x)
	}

	r2 := testRig(t)
	r2.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r2.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	q := r2.proposeAs("", agent, "a", "b")
	r2.fixes.cancelErr = errors.New("queue unavailable")
	if _, err := r2.svc.SwapTest(q.ID, "b", owner); err == nil {
		t.Fatal("a swap whose cancel failed went on")
	}
	q, _ = r2.svc.Get(q.ID)
	if a, b := item(q, "a"), item(q, "b"); !a.Test || a.State != string(fixqueue.StateQueued) || b.Test || b.State != ItemHeld {
		t.Fatalf("after a failed cancel: %+v %+v", a, b)
	}
	if x := r2.recOf(q, "a"); x.State != fixqueue.StateQueued {
		t.Fatalf("the old test's fix: %+v", x)
	}
}
