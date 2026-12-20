package plans

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

const (
	p7Batch  = "plan1/" + string(fix.RecipeP7ToP81)
	h10Batch = "plan1/" + string(fix.RecipeHDR10PlusToHDR10)
)

// fileAs adds a file the report offers a fix for, with its remedy.
func (r *rig) fileAs(id string, size int64, remedy string) {
	r.file(id, size, fixqueue.Lossy(remedy))
	c := r.cands[id]
	c.Target.Remedy = remedy
	r.cands[id] = c
}

// proposeAs proposes the named files in a mode, by an actor.
func (r *rig) proposeAs(mode string, by Actor, ids ...string) Plan {
	r.t.Helper()
	p, created, err := r.svc.Propose(context.Background(), ProposeRequest{
		BuildRequest: BuildRequest{Device: "dev1", SourceIDs: ids}, Mode: mode, By: by})
	if err != nil || !created {
		r.t.Fatalf("propose %v: %v %v", ids, created, err)
	}
	return p
}

// recOf is the fix record of an item.
func (r *rig) recOf(p Plan, src string) fixqueue.Record {
	r.t.Helper()
	id := item(p, src).FixID
	recs, _ := r.fixes.Records()
	for _, x := range recs {
		if x.ID == id {
			return x
		}
	}
	r.t.Fatalf("no fix for %s: %+v", src, item(p, src))
	return fixqueue.Record{}
}

// testRig is a rig whose plans default to test first, with one bound app on
// dev1.
func testRig(t *testing.T) *rig {
	r := kindRig(t, map[string][]string{"dev1": {"App"}})
	r.svc.cfg.DefaultMode = ""
	return r
}

// A test-first plan sorts its films by kind: per kind one test film —
// typical (the most common remedy), then quickest (the smallest) — queued
// alone as the canary of its own batch, and the kind's other films held
// (lossy ones too: they wait for the test, not for a loss decision).
func TestATestFirstPlanTestsOneFilmPerKind(t *testing.T) {
	r := testRig(t)
	r.fileAs("big", 30, fixqueue.RemedyP7MELToP81)
	r.fileAs("small", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("fel", 5, fixqueue.RemedyP7FELToP81) // smaller, but not the kind's typical remedy
	r.fileAs("h", 20, fixqueue.RemedyHDR10PlusToHDR10)
	p := r.proposeAs("", agent, "big", "small", "fel", "h")
	if p.Mode != ModeTestFirst || p.TestWhen != WhenTonight || p.State != StateApproved {
		t.Fatalf("plan: %+v", p)
	}
	small, h := item(p, "small"), item(p, "h")
	if !small.Test || small.Batch != p7Batch || small.State != string(fixqueue.StateQueued) || small.Recipe != string(fix.RecipeP7ToP81) {
		t.Fatalf("the P7 test: %+v", small)
	}
	if !h.Test || h.Batch != h10Batch || h.State != string(fixqueue.StateQueued) {
		t.Fatalf("the HDR10+ test: %+v", h)
	}
	for _, src := range []string{"big", "fel"} {
		if it := item(p, src); it.State != ItemHeld || it.Test || it.FixID != "" || it.Recipe != string(fix.RecipeP7ToP81) {
			t.Fatalf("%s not held: %+v", src, it)
		}
	}
	if rec := r.recOf(p, "small"); rec.Batch != p7Batch || rec.NoCanary || !rec.ExpiresAt.IsZero() || !rec.LapseUntilStart {
		t.Fatalf("the test's fix: %+v", rec)
	}
	if p.Waiting == nil || p.Waiting.Reason != WaitTest || !strings.Contains(p.Waiting.Detail, "2 films wait") {
		t.Fatalf("waiting: %+v", p.Waiting)
	}
	if ds := r.open("", p.ID, ""); len(ds) != 0 {
		t.Fatalf("a held film opened a decision: %+v", ds)
	}
	if !p.ExpiresAt.IsZero() {
		t.Fatalf("a plan with held films expires: %v", p.ExpiresAt)
	}
	// A plan approval does not release held films.
	p, err := r.svc.Approve(p.ID, p.PlanHash, false, owner, "")
	if err != nil || item(p, "big").State != ItemHeld || item(p, "fel").State != ItemHeld {
		t.Fatalf("approve released held films: %+v %v", p, err)
	}
	// Ending the plan ends its held films too.
	p, err = r.svc.Cancel(p.ID, owner)
	if err != nil || p.State != StateCancelled || item(p, "big").State != string(fixqueue.StateCancelled) ||
		r.recOf(p, "small").State != fixqueue.StateCancelled {
		t.Fatalf("cancel: %+v %v", p, err)
	}
}

// A kind the device confirmed queues at once with no first-copy check; a
// kind the owner said does not work there is refused, naming the device; the
// test picks a lossless film on a tie of remedies.
func TestConfirmedKindsSkipTheTestAndDoesNotWorkIsRefused(t *testing.T) {
	r := testRig(t)
	if _, err := r.svc.SetKind(owner, KindChange{DeviceID: "dev1", Recipe: fix.RecipeP7ToP81, State: KindConfirmed, How: HowSeenDirect}); err != nil {
		t.Fatal(err)
	}
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("h", 20, fixqueue.RemedyHDR10PlusToHDR10)
	p := r.proposeAs(ModeTestFirst, owner, "a", "b", "h")
	for _, src := range []string{"a", "b"} {
		it := item(p, src)
		rec := r.recOf(p, src)
		if it.Test || !it.NoCanary || it.Batch != p7Batch || rec.Batch != p7Batch || !rec.NoCanary || rec.ExpiresAt.IsZero() {
			t.Fatalf("confirmed kind %s: %+v %+v", src, it, rec)
		}
	}
	if it := item(p, "h"); !it.Test || it.NoCanary {
		t.Fatalf("the other kind is still tested: %+v", it)
	}
	// An owner's test runs now: outside the window too, without a question.
	if rec := r.recOf(p, "h"); !rec.OutsideWindow || p.TestWhen != WhenNow {
		t.Fatalf("owner's test now: %+v %+v", rec, p)
	}
	if rec := r.recOf(p, "a"); rec.OutsideWindow {
		t.Fatalf("a confirmed kind ran now without being asked: %+v", rec)
	}

	r.fileAs("h2", 5, fixqueue.RemedyHDR10PlusToHDR10)
	if _, err := r.svc.SetKind(owner, KindChange{DeviceID: "dev1", Recipe: fix.RecipeHDR10PlusToHDR10, State: KindDoesNotWork, How: HowDontOffer}); err != nil {
		t.Fatal(err)
	}
	r.deviceName = "Living room TV"
	q := r.proposeAs(ModeTestFirst, owner, "h2")
	if len(q.Items) != 0 || len(q.Refused) != 1 || q.Refused[0].Code != RefuseDoesNotWork ||
		!strings.Contains(q.Refused[0].Reason, "does not work on Living room TV") {
		t.Fatalf("does_not_work: %+v", q)
	}
	if q.State != StateDone {
		t.Fatalf("an empty plan stays open: %+v", q)
	}

	// typical, then quickest: on a tie the lossless remedy is typical.
	items := []Item{{SourceID: "x", Remedy: fixqueue.RemedyP7FELToP81, AnalysedSize: 1},
		{SourceID: "y", Remedy: fixqueue.RemedyP7MELToP81, AnalysedSize: 9}}
	if got := testItem(items, []int{0, 1}); got != 1 {
		t.Fatalf("tie: picked %d", got)
	}
}

// "Fix everything without a test": every kind queues at once with no
// first-copy check — by the owner; an agent's untested plan waits for the
// owner's approval.
func TestAnUntestedPlanSkipsTheTestAndAnAgentsWaits(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("h", 10, fixqueue.RemedyHDR10PlusToHDR10)
	p := r.proposeAs(ModeUntested, owner, "a", "h")
	if p.Mode != ModeUntested || p.TestWhen != "" {
		t.Fatalf("plan: %+v", p)
	}
	for _, src := range []string{"a", "h"} {
		if it := item(p, src); it.Test || !it.NoCanary || it.State != string(fixqueue.StateQueued) || it.ApprovedBy != RoleServer {
			t.Fatalf("%s: %+v", src, it)
		}
	}
	if recs, _ := r.fixes.Records(); len(recs) != 2 || recs[0].Batch == recs[1].Batch {
		t.Fatalf("one batch per kind: %+v", recs)
	}
	if ks, _ := r.db.FixKinds("dev1"); len(ks) != 0 {
		t.Fatalf("an untested plan remembered something: %+v", ks)
	}

	r2 := testRig(t)
	r2.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	q := r2.proposeAs(ModeUntested, agent, "a")
	if it := item(q, "a"); it.State != ItemPending || len(r2.open(KindPlan, q.ID, "")) != 1 {
		t.Fatalf("an agent's untested plan was approved: %+v", q)
	}
	if _, _, err := r2.svc.Propose(context.Background(), ProposeRequest{BuildRequest: BuildRequest{Device: "dev1",
		SourceIDs: []string{"a"}}, Mode: "later", By: agent}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("unknown mode: %v", err)
	}
	if _, _, err := r2.svc.Propose(context.Background(), ProposeRequest{BuildRequest: BuildRequest{Device: "dev1",
		SourceIDs: []string{"a"}}, TestWhen: "soon", By: agent}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("unknown test_when: %v", err)
	}
}

// An agent's tests "now" outside the work window ask the owner first (a
// when_now decision); its default is the plan's when.
func TestAnAgentsTestNowAsksTheOwner(t *testing.T) {
	r := testRig(t)
	r.now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) // the window is 01:00–07:00
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	p, _, err := r.svc.Propose(context.Background(), ProposeRequest{BuildRequest: BuildRequest{Device: "dev1",
		SourceIDs: []string{"a"}}, TestWhen: WhenNow, By: agent})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.open(KindWhenNow, p.ID, "")) != 1 || r.recOf(p, "a").OutsideWindow {
		t.Fatalf("an agent's test ran now unasked: %+v", p)
	}
	if _, err := r.svc.Resolve(r.open(KindWhenNow, p.ID, "")[0].ID, ResolutionApprove, "", owner, ""); err != nil {
		t.Fatal(err)
	}
	if !r.recOf(p, "a").OutsideWindow {
		t.Fatal("the answer did not let the test batch run now")
	}
	q := r.proposeAs("", agent, "a")
	if q.TestWhen != WhenTonight || len(r.open(KindWhenNow, q.ID, "")) != 0 {
		t.Fatalf("an agent's default: %+v", q)
	}
}

// Scenario (i) of the design, the lapse part: held films and an open test
// never lapse — a test answered on day 8 finds its plan and its held films as
// they were. An approval lapses seven days after its own click, only until a
// fix of its batch started.
func TestHeldFilmsAndOpenTestsNeverLapse(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "a", "b")
	test := r.recOf(p, "a")
	r.advanceClock(8 * 24 * time.Hour) // the test never got its turn
	p, _ = r.svc.Get(p.ID)
	if !p.Open() || item(p, "a").State != string(fixqueue.StateQueued) || item(p, "b").State != ItemHeld {
		t.Fatalf("day 8, test not run: %+v", p)
	}
	r.fixes.set(test.ID, func(x *fixqueue.Record) {
		x.State, x.StartedAt, x.Canary, x.CanaryState = fixqueue.StateDone, r.clock(), true, fixqueue.CanaryWaiting
	})
	r.advanceClock(8 * 24 * time.Hour) // nobody answered for another week
	p, _ = r.svc.Get(p.ID)
	if !p.Open() || p.State != StateRunning || item(p, "b").State != ItemHeld || !p.ExpiresAt.IsZero() ||
		item(p, "a").CanaryState != fixqueue.CanaryWaiting {
		t.Fatalf("day 16, test unanswered: %+v", p)
	}
}

func TestAnApprovalLapsesPerItemUntilItsBatchStarts(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 10, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs(ModeUntested, owner, "a", "b")
	if want := r.clock().Add(ExpireAfter); !p.ExpiresAt.Equal(want) || !r.recOf(p, "a").ExpiresAt.Equal(want) {
		t.Fatalf("expires %v, fix %v, want %v", p.ExpiresAt, r.recOf(p, "a").ExpiresAt, want)
	}
	r.advanceClock(ExpireAfter)
	p, _ = r.svc.Get(p.ID)
	if p.State != StateExpired || r.recOf(p, "a").Reason != fixqueue.ExpiredReason {
		t.Fatalf("nothing started in 7 days: %+v", p)
	}

	// A started batch runs to its end.
	r2 := testRig(t)
	r2.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r2.fileAs("b", 10, fixqueue.RemedyP7MELToP81)
	q := r2.proposeAs(ModeUntested, owner, "a", "b")
	r2.advanceClock(24 * time.Hour)
	r2.fixes.set(r2.recOf(q, "a").ID, func(x *fixqueue.Record) { x.State, x.StartedAt = fixqueue.StateRunning, r2.clock() })
	r2.advanceClock(ExpireAfter)
	q, _ = r2.svc.Get(q.ID)
	if !q.Open() || item(q, "b").State != string(fixqueue.StateQueued) || !q.ExpiresAt.IsZero() {
		t.Fatalf("a started batch lapsed: %+v", q)
	}
}

// The owner swaps the test film before it starts: the old test goes back to
// held (its queued fix cancelled), the new one queues in the kind's batch.
// Not an agent, not a film that is not held, not after the test started.
func TestTheOwnerSwapsTheTestFilmBeforeItStarts(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("c", 30, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "a", "b", "c")
	old := r.recOf(p, "a")
	if _, err := r.svc.SwapTest(p.ID, "b", agent); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("an agent swapped: %v", err)
	}
	if _, err := r.svc.SwapTest(p.ID, "a", owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("the test itself: %v", err)
	}
	if _, err := r.svc.SwapTest(p.ID, "nope", owner); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such film: %v", err)
	}
	p, err := r.svc.SwapTest(p.ID, "b", owner)
	if err != nil {
		t.Fatal(err)
	}
	a, b := item(p, "a"), item(p, "b")
	if a.State != ItemHeld || a.Test || a.FixID != "" || !b.Test || b.State != string(fixqueue.StateQueued) || b.ApprovedBy != RoleOwner {
		t.Fatalf("after the swap: %+v %+v", a, b)
	}
	if rec := r.recOf(p, "b"); rec.Batch != p7Batch {
		t.Fatalf("the new test's batch: %+v", rec)
	}
	recs, _ := r.fixes.Records()
	for _, x := range recs {
		if x.ID == old.ID && x.State != fixqueue.StateCancelled {
			t.Fatalf("the old test's fix: %+v", x)
		}
	}
	p, _ = r.svc.Get(p.ID) // a read links nothing back to the cancelled fix
	if it := item(p, "a"); it.State != ItemHeld || it.FixID != "" {
		t.Fatalf("held film after a read: %+v", it)
	}
	r.fixes.set(r.recOf(p, "b").ID, func(x *fixqueue.Record) { x.State, x.StartedAt = fixqueue.StateRunning, r.clock() })
	if _, err := r.svc.SwapTest(p.ID, "c", owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("swapped a started test: %v", err)
	}
	// A film whose file changed is not made the test.
	r2 := testRig(t)
	r2.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r2.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	q := r2.proposeAs("", agent, "a", "b")
	r2.fixes.mu.Lock()
	r2.fixes.sources["/media/b.mkv"] = source{21, mod0}
	r2.fixes.mu.Unlock()
	var changed *ChangedError
	if _, err := r2.svc.SwapTest(q.ID, "b", owner); !errors.As(err, &changed) || len(changed.Stale) != 1 {
		t.Fatalf("a changed file became the test: %v", err)
	}
	if q, _ = r2.svc.Get(q.ID); !item(q, "a").Test || item(q, "b").State != ItemStale {
		t.Fatalf("after a refused swap: %+v", q)
	}
}

// A test whose fix failed made no copy and asks nothing: another held film may
// become the test, in a fresh batch of the kind; the failed one keeps its end,
// its error card closes, and it is not retried beside the new test.
func TestAFailedTestCanBeSwapped(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "a", "b")
	failed := r.fixes.set(r.recOf(p, "a").ID, func(x *fixqueue.Record) {
		x.State, x.StartedAt, x.Error = fixqueue.StateFailed, r.clock(), "the tool could not read the file"
	})
	r.svc.FixFinished(failed)
	if len(r.open(KindError, "", failed.ID)) != 1 {
		t.Fatal("setup: no error card")
	}
	p, err := r.svc.SwapTest(p.ID, "b", owner)
	if err != nil {
		t.Fatalf("a failed test could not be swapped: %v", err)
	}
	a, b := item(p, "a"), item(p, "b")
	if a.Test || a.State != string(fixqueue.StateFailed) || !b.Test || b.State != string(fixqueue.StateQueued) ||
		b.Batch == p7Batch || r.recOf(p, "b").Batch != b.Batch {
		t.Fatalf("after the swap: %+v %+v", a, b)
	}
	if ds := r.open(KindError, "", failed.ID); len(ds) != 0 {
		t.Fatalf("the failed test's error card stays open: %+v", ds)
	}
	if _, err := r.svc.Retry(failed.ID, owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("the swapped-out test was retried: %v", err)
	}
}

// A failed film of a kind the owner said not to offer is not retried.
func TestRetryRefusesAKindThatDoesNotWork(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs(ModeUntested, owner, "a")
	failed := r.fixes.set(r.recOf(p, "a").ID, func(x *fixqueue.Record) {
		x.State, x.StartedAt, x.Error = fixqueue.StateFailed, r.clock(), "the tool could not read the file"
	})
	if _, err := r.svc.SetKind(owner, KindChange{DeviceID: "dev1", Recipe: fix.RecipeP7ToP81, State: KindDoesNotWork,
		How: HowDontOffer}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Retry(failed.ID, owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("retried a kind that does not work: %v", err)
	}
}

// An agent's untested plan waits for the owner, its lossy films too: the
// agent's own approve-lossy (switch on) does not let it run without a test.
func TestAnAgentCannotRunItsUntestedPlanThroughApproveLossy(t *testing.T) {
	r := testRig(t)
	r.ws.AgentMayApproveLossy = true
	r.fileAs("fel", 10, fixqueue.RemedyP7FELToP81)
	p := r.proposeAs(ModeUntested, agent, "fel")
	if _, err := r.svc.ApproveLossy(p.ID, p.PlanHash, agent, ""); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("an agent approved the loss of its untested plan: %v", err)
	}
	ds := r.open(KindLossy, p.ID, "")
	if len(ds) != 1 {
		t.Fatalf("lossy decision: %+v", ds)
	}
	if _, err := r.svc.Resolve(ds[0].ID, ResolutionApprove, "", agent, ""); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("through the decision: %v", err)
	}
	if p, _ = r.svc.Get(p.ID); item(p, "fel").State != ItemPending {
		t.Fatalf("queued: %+v", item(p, "fel"))
	}
	if p, err := r.svc.ApproveLossy(p.ID, p.PlanHash, owner, ""); err != nil || item(p, "fel").State != string(fixqueue.StateQueued) {
		t.Fatalf("the owner: %+v %v", p, err)
	}
}
