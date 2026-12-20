package plans

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// twoPlans proposes two test-first plans of the P7 kind on dev1: plan A
// (test "a", held "b") and plan B (test "x", held "y"), and publishes A's
// test.
func twoPlans(t *testing.T) (*rig, Plan, Plan, fixqueue.Record) {
	r := testRig(t)
	for _, id := range []string{"a", "b", "x", "y"} {
		r.fileAs(id, map[string]int64{"a": 10, "b": 20, "x": 10, "y": 20}[id], fixqueue.RemedyP7MELToP81)
	}
	a := r.proposeAs("", agent, "a", "b")
	b := r.proposeAs("", agent, "x", "y")
	if !item(a, "a").Test || !item(b, "x").Test || item(b, "x").State != string(fixqueue.StateQueued) {
		t.Fatalf("setup: %+v %+v", a.Items, b.Items)
	}
	return r, a, b, r.publish(a, "a")
}

// A problem with a kind holds it on the device: another plan's test of the
// kind that has not started stops being a test and waits too, even when that
// plan's stored row lags its fix (a fix interrupted back to queued does not
// save its plan). "Don't offer" then refuses every film of the kind that has
// not started, on every open plan of the device.
func TestAProblemHoldsAnotherPlansUnstartedTestAndDontOfferRefusesIt(t *testing.T) {
	r, _, b, rec := twoPlans(t)
	x := r.recOf(b, "x")
	// The worker picked x up (a read saves it as running), then playback
	// interrupted it back to queued; nobody read the plan since.
	r.fixes.set(x.ID, func(f *fixqueue.Record) { f.State, f.StartedAt = fixqueue.StateRunning, r.clock() })
	if b, _ = r.svc.Get(b.ID); item(b, "x").State != string(fixqueue.StateRunning) {
		t.Fatalf("setup: %+v", item(b, "x"))
	}
	r.fixes.set(x.ID, func(f *fixqueue.Record) { f.State, f.StartedAt = fixqueue.StateQueued, time.Time{} })

	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: "no_picture"})
	if got := r.recOf(b, "x"); got.State != fixqueue.StateCancelled {
		t.Fatalf("another plan's unstarted test still runs: %+v", got)
	}
	b, _ = r.svc.Get(b.ID)
	if it := item(b, "x"); it.State != ItemHeld || it.Test || it.FixID != "" {
		t.Fatalf("another plan's test after the problem: %+v", it)
	}
	// An untested plan proposed meanwhile queues the kind (the owner's own
	// choice); "don't offer" refuses it too.
	r.fileAs("u", 10, fixqueue.RemedyP7MELToP81)
	u := r.proposeAs(ModeUntested, owner, "u")
	if item(u, "u").State != string(fixqueue.StateQueued) {
		t.Fatalf("setup: %+v", item(u, "u"))
	}
	w := r.open(KindWrong, "", rec.ID)
	if len(w) != 1 {
		t.Fatalf("wrong decision: %+v", w)
	}
	r.answer(w[0].ID, Answer{Resolution: ResolutionDontOffer})
	b, _ = r.svc.Get(b.ID)
	u, _ = r.svc.Get(u.ID)
	for _, it := range []Item{item(b, "x"), item(b, "y"), item(u, "u")} {
		if it.State != string(fixqueue.StateRefused) {
			t.Fatalf("%s after don't offer: %+v", it.SourceID, it)
		}
	}
	recs, _ := r.fixes.Records()
	for _, x := range recs {
		if x.PlanID == u.ID && x.State != fixqueue.StateCancelled {
			t.Fatalf("the untested plan's queued fix still runs: %+v", x)
		}
	}
}

// A confirmed test frees the kind on the whole device: another plan's test
// of the kind that has not started waits with that plan's films, and each
// plan that holds films of the kind gets its own release. A problem reported
// before a release is answered closes the release: the films hold again.
func TestAConfirmedKindIsReleasedInEveryPlanAndAProblemClosesTheRelease(t *testing.T) {
	r, a, b, rec := twoPlans(t)
	r.seenDirect(rec)
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionPlayedRight})
	b, _ = r.svc.Get(b.ID)
	if it := item(b, "x"); it.State != ItemHeld || it.Test {
		t.Fatalf("the other plan still tests a confirmed kind: %+v", it)
	}
	ra, rb := r.open(KindRelease, a.ID, ""), r.open(KindRelease, b.ID, "")
	if len(ra) != 1 || len(rb) != 1 || rb[0].Remainder == nil || rb[0].Remainder.Films != 2 {
		t.Fatalf("releases: %+v %+v", ra, rb)
	}
	// A problem with the copy before the release is answered.
	if _, err := r.svc.ReportProblem(rec.ID, "stutter", owner); err != nil {
		t.Fatal(err)
	}
	if got := r.open(KindRelease, "", ""); len(got) != 0 {
		t.Fatalf("a release stayed open after a problem: %+v", got)
	}
	if _, err := r.svc.ResolveWith(ra[0].ID, Answer{Resolution: ResolutionTonight}, owner); !errors.Is(err, ErrDecisionResolved) {
		t.Fatalf("the old release card still releases: %v", err)
	}
	a, _ = r.svc.Get(a.ID)
	if item(a, "b").State != ItemHeld {
		t.Fatalf("released after a problem: %+v", item(a, "b"))
	}
}

// "Fix the rest without waiting" with nothing of the kind waiting changes
// nothing: the test keeps its question and its answers.
func TestReleaseUntestedWithNothingHeldChangesNothing(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "a")
	rec := r.publish(p, "a")
	q := r.question(rec.ID)
	if _, err := r.svc.ResolveWith(q.ID, Answer{Resolution: ResolutionReleaseUntested}, owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("release untested with nothing held: %v", err)
	}
	if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("the test passed anyway: %+v", got)
	}
	if st := r.status("dev1", fix.RecipeP7ToP81); st.Record != nil {
		t.Fatalf("something was remembered: %+v", st.Record)
	}
	r.seenDirect(rec)
	if d := r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight}); d.State != store.DecisionResolved {
		t.Fatalf("the question cannot be answered: %+v", d)
	}
}

// A "played right" the server did not back, then a direct sighting and a
// second "played right": the resolved question no longer says nothing was
// remembered.
func TestAConfirmedTestDropsAnEarlierUnconfirmedReason(t *testing.T) {
	r, _, rec := twoKindPlan(t)
	q := r.question(rec.ID)
	if d := r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight}); d.UnconfirmedReason != UnconfirmedNotSeen {
		t.Fatalf("first answer: %+v", d)
	}
	r.seenDirect(rec)
	d := r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	if d.State != store.DecisionResolved || d.UnconfirmedReason != "" || d.UnconfirmedWords != "" || d.Answered != "" || d.AnswerWords != "" {
		t.Fatalf("the confirmed question: %+v", d)
	}
}

// A release clicked after the plan's deadline is a fresh approval: its films
// queue and do not lapse at once, and a lossy one keeps waiting for its yes.
func TestAReleaseAfterTheDeadlineIsAFreshApproval(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("f", 30, fixqueue.RemedyP7FELToP81)
	p, _, err := r.svc.Propose(context.Background(), ProposeRequest{BuildRequest: BuildRequest{Device: "dev1",
		SourceIDs: []string{"a", "b", "f"}}, Deadline: r.clock().Add(24 * time.Hour), By: agent})
	if err != nil {
		t.Fatal(err)
	}
	rec := r.publish(p, "a")
	r.advanceClock(48 * time.Hour)
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionReleaseUntested})
	p, _ = r.svc.Get(p.ID)
	it, fx := item(p, "b"), r.recOf(p, "b")
	if it.State != string(fixqueue.StateQueued) || !fx.ExpiresAt.Equal(r.clock().Add(ExpireAfter)) {
		t.Fatalf("the released film after the deadline: %+v %+v", it, fx)
	}
	// A lossy film released without its yes waits for it, past the deadline too.
	r.advanceClock(time.Hour)
	if p, _ = r.svc.Get(p.ID); item(p, "f").State != ItemPending || len(r.open(KindLossy, p.ID, "")) != 1 {
		t.Fatalf("the lossy film waiting for its yes: %+v", item(p, "f"))
	}
}

// An approved when_now answers what the plan asked: an agent's tests now
// (its when tonight) run outside the window, the kinds the device confirmed
// do not, and a kind's films released "tonight" wait for the window.
func TestRunNowCoversOnlyWhatThePlanAsked(t *testing.T) {
	r := testRig(t)
	r.now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) // the window is 01:00–07:00
	if _, err := r.svc.SetKind(owner, KindChange{DeviceID: "dev1", Recipe: fix.RecipeP7ToP81, State: KindConfirmed, How: HowSeenDirect}); err != nil {
		t.Fatal(err)
	}
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("h", 10, fixqueue.RemedyHDR10PlusToHDR10)
	r.fileAs("h2", 20, fixqueue.RemedyHDR10PlusToHDR10)
	p, _, err := r.svc.Propose(context.Background(), ProposeRequest{BuildRequest: BuildRequest{Device: "dev1",
		SourceIDs: []string{"a", "h", "h2"}}, TestWhen: WhenNow, By: agent})
	if err != nil {
		t.Fatal(err)
	}
	wn := r.open(KindWhenNow, p.ID, "")
	if len(wn) != 1 || p.Waiting == nil || p.Waiting.Reason != fixqueue.WaitWhenNow {
		t.Fatalf("when_now: %+v %+v", wn, p.Waiting)
	}
	r.answer(wn[0].ID, Answer{Resolution: ResolutionApprove})
	if !r.recOf(p, "h").OutsideWindow {
		t.Fatal("the test does not run now")
	}
	if r.recOf(p, "a").OutsideWindow {
		t.Fatal("a confirmed kind runs outside the window: only the tests asked to")
	}
	rec := r.publish(p, "h")
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionReleaseUntested, When: ResolutionTonight})
	p, _ = r.svc.Get(p.ID)
	if fx := r.recOf(p, "h2"); fx.State != fixqueue.StateQueued || fx.OutsideWindow {
		t.Fatalf("a film released tonight runs now: %+v", fx)
	}
}

// The MCP bridge is held to the agent's limits whatever token it carries:
// on the owner role it neither auto-approves an untested plan, nor tests
// "now" by default, nor approves the loss of an untested plan.
func TestTheMCPBridgeOnTheOwnerRoleIsHeldToTheAgentsLimits(t *testing.T) {
	r := testRig(t)
	r.now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) // the window is 01:00–07:00
	r.ws.AgentMayApproveLossy = true
	bridge := Actor{TokenName: "owner", Role: RoleOwner, Client: ClientMCP}
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("fel", 10, fixqueue.RemedyP7FELToP81)
	u := r.proposeAs(ModeUntested, bridge, "a")
	if it := item(u, "a"); it.State != ItemPending {
		t.Fatalf("the bridge's untested plan ran unapproved: %+v", it)
	}
	if _, err := r.svc.ApproveLossy(u.ID, u.PlanHash, bridge, ""); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("the bridge approved an untested plan: %v", err)
	}
	r2 := testRig(t)
	r2.now = r.now
	r2.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	p := r2.proposeAs("", bridge, "a")
	if p.TestWhen == WhenNow || r2.recOf(p, "a").OutsideWindow {
		t.Fatalf("the bridge's test runs now unasked: %+v", p)
	}
}

// Both plans publish their test. The first plays right; "fix the rest
// untested" on the second keeps the confirmation the device already has, and
// a second confirmation opens no second release card per plan.
func TestASecondTestOfAConfirmedKindKeepsTheConfirmationAndOneReleasePerPlan(t *testing.T) {
	r, a, b, rec := twoPlans(t)
	x := r.publish(b, "x")
	r.seenDirect(rec)
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionPlayedRight})
	if len(r.open(KindRelease, a.ID, "")) != 1 || len(r.open(KindRelease, b.ID, "")) != 1 {
		t.Fatal("setup: one release per plan")
	}
	// H6: the second test played right too.
	r.seenDirect(x)
	r.answer(r.question(x.ID).ID, Answer{Resolution: ResolutionPlayedRight})
	if ra, rb := r.open(KindRelease, a.ID, ""), r.open(KindRelease, b.ID, ""); len(ra) != 1 || len(rb) != 1 {
		t.Fatalf("a second confirmation opened more releases: %+v %+v", ra, rb)
	}
}

func TestReleasingUntestedKeepsAKindConfirmedElsewhere(t *testing.T) {
	r, _, b, rec := twoPlans(t)
	x := r.publish(b, "x")
	r.seenDirect(rec)
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionPlayedRight})
	r.answer(r.question(x.ID).ID, Answer{Resolution: ResolutionReleaseUntested})
	if st, err := r.svc.KindStatus("dev1", fix.RecipeP7ToP81); err != nil || st.State != KindConfirmed {
		t.Fatalf("the untested release erased a confirmation: %+v %v", st, err)
	}
	if b, _ = r.svc.Get(b.ID); item(b, "y").State != string(fixqueue.StateQueued) {
		t.Fatalf("the rest was not released: %+v", item(b, "y"))
	}
}

// "Hide every copy" from a wrong decision hides another plan's waiting test
// but keeps that plan's held films: the wrong decision still offers them.
func TestHidingEveryCopyKeepsAnotherPlansHeldFilms(t *testing.T) {
	r, _, b, rec := twoPlans(t)
	x := r.publish(b, "x")
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: "no_picture"})
	w := r.open(KindWrong, "", rec.ID)
	if len(w) != 1 {
		t.Fatalf("wrong decision: %+v", w)
	}
	r.answer(w[0].ID, Answer{Resolution: ResolutionHideKind})
	if got := r.open(KindCanary, "", x.ID); len(got) != 0 {
		t.Fatalf("the hidden test still asks: %+v", got)
	}
	if b, _ = r.svc.Get(b.ID); item(b, "y").State != ItemHeld {
		t.Fatalf("the other plan's held film: %+v", item(b, "y"))
	}
	if got := r.open(KindWrong, "", rec.ID); len(got) != 1 {
		t.Fatalf("the wrong decision closed with films still held: %+v", got)
	}
}

// Items keep proposal order and a failed test keeps Test: a second test that
// sits earlier in the list and fails is still the one a swap replaces.
func TestASwapReplacesTheSecondTestNotTheFailedFirst(t *testing.T) {
	r := testRig(t)
	r.fileAs("big", 30, fixqueue.RemedyP7MELToP81)
	r.fileAs("small", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("huge", 40, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "big", "small", "huge")
	if !item(p, "small").Test {
		t.Fatalf("setup: %+v", p.Items)
	}
	rec := r.publish(p, "small")
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: "no_picture"})
	r.answer(r.open(KindWrong, "", rec.ID)[0].ID, Answer{Resolution: ResolutionTestAnother})
	p, _ = r.svc.Get(p.ID)
	if !item(p, "big").Test {
		t.Fatalf("second test: %+v", p.Items)
	}
	failed := r.fixes.set(r.recOf(p, "big").ID, func(x *fixqueue.Record) {
		x.State, x.StartedAt, x.Error = fixqueue.StateFailed, r.clock(), "the tool could not read the file"
	})
	r.svc.FixFinished(failed)
	p, err := r.svc.SwapTest(p.ID, "huge", owner)
	if err != nil {
		t.Fatalf("the swap picked the wrong old test: %v", err)
	}
	if it := item(p, "huge"); !it.Test || it.State == ItemHeld {
		t.Fatalf("after the swap: %+v", it)
	}
	if it := item(p, "big"); it.Test {
		t.Fatalf("the failed second test is still the test: %+v", it)
	}
}

// "Don't offer" stands until the owner clears it: "played right" on another
// plan's test published before it settles that copy only — the kind stays
// does_not_work and nothing of it is released.
func TestPlayedRightOnAnOlderTestKeepsDontOffer(t *testing.T) {
	r, _, b, rec := twoPlans(t)
	x := r.publish(b, "x")
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: "no_picture"})
	r.answer(r.open(KindWrong, "", rec.ID)[0].ID, Answer{Resolution: ResolutionDontOffer})
	r.seenDirect(x)
	r.answer(r.question(x.ID).ID, Answer{Resolution: ResolutionPlayedRight})
	if st, err := r.svc.KindStatus("dev1", fix.RecipeP7ToP81); err != nil || st.State != KindDoesNotWork {
		t.Fatalf("an older test's answer overwrote don't offer: %+v %v", st, err)
	}
	if got := r.open(KindRelease, "", ""); len(got) != 0 {
		t.Fatalf("a refused kind was released: %+v", got)
	}
}

// "Don't offer" while a copy of the kind is being made: it may finish, but an
// interruption does not queue it again.
func TestDontOfferStopsARunningFixFromComingBack(t *testing.T) {
	r, _, b, rec := twoPlans(t)
	x := r.recOf(b, "x")
	r.fixes.set(x.ID, func(f *fixqueue.Record) { f.State, f.StartedAt = fixqueue.StateRunning, r.clock() })
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: "no_picture"})
	r.answer(r.open(KindWrong, "", rec.ID)[0].ID, Answer{Resolution: ResolutionDontOffer})
	if got := r.recOf(b, "x"); got.CancelRequested == "" {
		t.Fatalf("the running fix of a refused kind may come back: %+v", got)
	}
}

// After a problem on an untested plan, "test another" makes a test there;
// the owner may swap it like on a test-first plan.
func TestATestOnAnUntestedPlanCanBeSwapped(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("c", 30, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs(ModeUntested, owner, "a", "b", "c")
	a := r.publish(p, "a")
	if _, err := r.svc.ReportProblem(a.ID, "stutter", owner); err != nil {
		t.Fatal(err)
	}
	r.answer(r.open(KindWrong, "", a.ID)[0].ID, Answer{Resolution: ResolutionTestAnother})
	if p, _ = r.svc.Get(p.ID); !item(p, "b").Test {
		t.Fatalf("setup: %+v", p.Items)
	}
	p, err := r.svc.SwapTest(p.ID, "c", owner)
	if err != nil || !item(p, "c").Test || item(p, "b").Test {
		t.Fatalf("swap on an untested plan: %v %+v", err, p.Items)
	}
}

// A whole-plan plan (stored before plans by kind) stops its queued films of
// a kind reported wrong on its device.
func TestAProblemStopsAWholePlansFilmsOfTheKind(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs(ModeWholePlan, owner, "a", "b")
	if p.Mode != ModeWholePlan || item(p, "b").State != string(fixqueue.StateQueued) {
		t.Fatalf("setup: %+v", p)
	}
	a := r.publish(p, "a")
	if _, err := r.svc.ReportProblem(a.ID, "stutter", owner); err != nil {
		t.Fatal(err)
	}
	if got := r.recOf(p, "b"); got.State != fixqueue.StateCancelled {
		t.Fatalf("a whole plan's film of a kind reported wrong still runs: %+v", got)
	}
}
