package plans

import (
	"errors"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// Design user-flow-v1 condition 7: every waiting test keeps "fix the
// remaining films anyway, untested", from the moment its copy is made — also
// while the media server has not listed the copy and no question is open.

var p7 = string(fix.RecipeP7ToP81)

// listingRig is a scan-gated test-first plan of one P7 kind: "a" the test,
// "b" held, "f" held and lossy. The test copy is not published yet.
func listingRig(t *testing.T) (*rig, Plan) {
	t.Helper()
	r := testRig(t)
	r.svc.cfg.ScanGated = true
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("f", 30, fixqueue.RemedyP7FELToP81)
	p := r.proposeAs("", agent, "a", "b", "f")
	if !item(p, "a").Test || item(p, "b").State != ItemHeld || item(p, "f").State != ItemHeld {
		t.Fatalf("setup: %+v", p.Items)
	}
	return r, p
}

func TestReleaseUntestedWhileTheCopyWaitsForTheListing(t *testing.T) {
	r, p := listingRig(t)

	// Before the copy is made there is nothing to release yet.
	if _, err := r.svc.ReleaseUntested(p.ID, p7, Answer{}, owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("released before the test copy was made: %v", err)
	}
	rec := r.publish(p, "a")
	if ds := r.all(KindCanary, "", rec.ID); len(ds) != 0 {
		t.Fatalf("a question before the copy was listed: %+v", ds)
	}

	// An agent may not; a wrong kind or when is refused; nothing moved.
	if _, err := r.svc.ReleaseUntested(p.ID, p7, Answer{}, agent); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("an agent released: %v", err)
	}
	if _, err := r.svc.ReleaseUntested(p.ID, "no_such_kind", Answer{}, owner); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown kind: %v", err)
	}
	if _, err := r.svc.ReleaseUntested(p.ID, p7, Answer{When: "someday"}, owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("a bad when: %v", err)
	}
	if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("a refused release moved the test: %+v", got)
	}

	got, err := r.svc.ReleaseUntested(p.ID, p7, Answer{When: ResolutionTonight}, owner)
	if err != nil {
		t.Fatal(err)
	}
	if it, fx := item(got, "b"), r.recOf(got, "b"); it.State != string(fixqueue.StateQueued) || !fx.NoCanary {
		t.Fatalf("b not queued: %+v %+v", it, fx)
	}
	// The lossy film still waits for its own yes.
	if item(got, "f").State != ItemPending || len(r.open(KindLossy, p.ID, "")) != 1 {
		t.Fatalf("the lossy film: %+v", item(got, "f"))
	}
	if a := r.recOf(got, "a"); a.CanaryStatus() != fixqueue.CanaryPassed || a.CanaryBy != fixqueue.CanaryByUntested {
		t.Fatalf("the test still holds its batch: %+v", a)
	}
	st := r.status("dev1", fix.RecipeP7ToP81)
	if st.State != KindNotTested || st.Record == nil || st.Record.How != HowUntested {
		t.Fatalf("memory: %+v %+v", st, st.Record)
	}

	// The listing that comes later asks nothing: the test was answered.
	r.svc.CopyListed(r.recOf(got, "a"), ListedCopy{Device: "TV", At: r.clock()})
	if ds := r.all(KindCanary, "", rec.ID); len(ds) != 0 {
		t.Fatalf("a question after the release: %+v", ds)
	}

	// A second release is refused and changes nothing.
	if _, err := r.svc.ReleaseUntested(p.ID, p7, Answer{}, owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("released twice: %v", err)
	}
	if again, _ := r.svc.Get(p.ID); item(again, "f").State != ItemPending {
		t.Fatalf("the second release touched the lossy film: %+v", item(again, "f"))
	}
}

// With the question open already, the release is the same answer and closes it.
func TestReleaseUntestedClosesAnOpenQuestion(t *testing.T) {
	r, p, rec, q := scenarioRig(t)
	if _, err := r.svc.ReleaseUntested(p.ID, p7, Answer{}, owner); err != nil {
		t.Fatal(err)
	}
	d, err := r.svc.Decision(q.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.State != store.DecisionResolved || d.Resolution != ResolutionReleaseUntested {
		t.Fatalf("the question: %+v", d)
	}
	if got := r.recOf(p, "a"); got.ID != rec.ID || got.CanaryBy != fixqueue.CanaryByUntested {
		t.Fatalf("the test: %+v", got)
	}
}

// Cancel still works on a plan whose test waits for the listing, and after
// a release made while it waited.
func TestCancelWhileTheCopyWaitsForTheListing(t *testing.T) {
	t.Run("before the release", func(t *testing.T) {
		r, p := listingRig(t)
		r.publish(p, "a")
		got, err := r.svc.Cancel(p.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != StateCancelled || item(got, "b").State != "cancelled" {
			t.Fatalf("cancelled plan: %+v", got.Items)
		}
		if _, err := r.svc.ReleaseUntested(p.ID, p7, Answer{}, owner); !errors.Is(err, ErrPlanNotOpen) {
			t.Fatalf("released a cancelled plan: %v", err)
		}
	})
	t.Run("after the release", func(t *testing.T) {
		r, p := listingRig(t)
		r.publish(p, "a")
		if _, err := r.svc.ReleaseUntested(p.ID, p7, Answer{}, owner); err != nil {
			t.Fatal(err)
		}
		got, err := r.svc.Cancel(p.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != StateCancelled || item(got, "b").State != "cancelled" || item(got, "f").State != "cancelled" {
			t.Fatalf("cancelled plan: %+v", got.Items)
		}
		if fx := r.recOf(got, "b"); fx.State != fixqueue.StateCancelled {
			t.Fatalf("b's fix after the cancel: %+v", fx)
		}
	})
}

// Letting held films go approves them: under an untested server version the
// release is refused before anything moves, by the route and by its decision.
func TestReleaseUntestedHonoursTheApproveGate(t *testing.T) {
	r, p := listingRig(t)
	r.publish(p, "a")
	refusal := errors.New("Jellyfin 12.5.0 has not been tested with this release")
	r.svc.cfg.ApproveGate = func() error { return refusal }
	if _, err := r.svc.ReleaseUntested(p.ID, p7, Answer{When: ResolutionTonight}, owner); !errors.Is(err, refusal) {
		t.Fatalf("released under the gate: %v", err)
	}
	if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("a refused release moved the test: %+v", got)
	}
	got, _ := r.svc.Get(p.ID)
	if item(got, "b").State != ItemHeld {
		t.Fatalf("b moved under the gate: %+v", item(got, "b"))
	}
}
