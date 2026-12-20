package plans

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// The five scenarios of the v1 user flow (docs/design/user-flow-v1.md,
// condition 12 as amended by the owner), each with fixed expected results,
// on fakes: a test-first plan of one kind, its test copy listed by the media
// server, what the server saw, the owner's answer, and what follows.

const day = 24 * time.Hour

// scenarioRig is a scan-gated test-first rig with one P7 plan of three films:
// "a" the test (smallest), "b" and "c" held. The test copy is published and
// listed on the device, so its question is open.
func scenarioRig(t *testing.T) (*rig, Plan, fixqueue.Record, Decision) {
	t.Helper()
	r := testRig(t)
	r.svc.cfg.ScanGated = true
	r.deviceName = "Living room TV"
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("c", 30, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "a", "b", "c")
	if !item(p, "a").Test || item(p, "b").State != ItemHeld || item(p, "c").State != ItemHeld {
		t.Fatalf("setup: %+v", p.Items)
	}
	rec := r.publish(p, "a")
	if ds := r.all(KindCanary, "", rec.ID); len(ds) != 0 {
		t.Fatalf("a question before the copy was listed: %+v", ds)
	}
	r.svc.CopyListed(rec, ListedCopy{Device: "Living room TV", Version: "Direct Play", At: r.clock()})
	q := r.question(rec.ID)
	if !strings.Contains(q.Note, "Film a is ready to test on Living room TV") || !strings.Contains(q.Note, "2 more films of this kind wait") {
		t.Fatalf("ready notice: %s", q.Note)
	}
	return r, p, rec, q
}

// sawOn records a sighting of the test on the device's app a minute from now.
func (r *rig) sawOn(rec fixqueue.Record, what string) {
	r.svc.TestSeen(rec, what, Sighting{PlayerID: "box-app", Player: "Box · App", Client: "App", At: r.clock().Add(time.Minute)})
}

// finish publishes every queued film of the plan that is not a test.
func (r *rig) finish(p Plan) Plan {
	r.t.Helper()
	p, _ = r.svc.Get(p.ID)
	for _, it := range p.Items {
		if it.State == string(fixqueue.StateQueued) && !it.Test {
			r.publish(p, it.SourceID)
		}
	}
	p, _ = r.svc.Get(p.ID)
	return p
}

// Scenario (i): the owner answers on day 8. Nothing lapsed while the test
// waited; the answer is saved as of day 8; the release is a fresh approval —
// its seven days count from the click, not from the plan.
func TestScenarioAnswerOnDay8(t *testing.T) {
	r, p, rec, q := scenarioRig(t)
	r.sawOn(rec, SeenCopyDirect)
	r.advanceClock(8 * day)
	answeredAt := r.clock()

	p, _ = r.svc.Get(p.ID)
	if !p.Open() || item(p, "b").State != ItemHeld || !p.ExpiresAt.IsZero() {
		t.Fatalf("day 8, before the answer: %+v", p)
	}
	d := r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	if d.State != store.DecisionResolved || d.Resolution != ResolutionPlayedRight {
		t.Fatalf("the answer: %+v", d)
	}
	st := r.status("dev1", fix.RecipeP7ToP81)
	if st.State != KindConfirmed || st.Record.How != HowSeenDirect || !st.Record.UpdatedAt.Equal(answeredAt) ||
		st.Record.TestTitle != "Film a" {
		t.Fatalf("result not saved as of day 8: %+v %+v", st, st.Record)
	}
	rel := r.open(KindRelease, p.ID, "")
	if len(rel) != 1 || rel[0].Remainder == nil || rel[0].Remainder.Films != 2 {
		t.Fatalf("release: %+v", rel)
	}
	r.advanceClock(2 * day) // the owner clicks two days later
	click := r.clock()
	r.answer(rel[0].ID, Answer{Resolution: ResolutionTonight})
	p, _ = r.svc.Get(p.ID)
	for _, src := range []string{"b", "c"} {
		it, fx := item(p, src), r.recOf(p, src)
		if it.State != string(fixqueue.StateQueued) || !it.ApprovedAt.Equal(click) || it.ApprovedBy != RoleOwner ||
			!fx.ExpiresAt.Equal(click.Add(ExpireAfter)) || !fx.NoCanary {
			t.Fatalf("%s is no fresh approval: %+v %+v", src, it, fx)
		}
	}
	// Six days after the click nothing lapsed; the films then run and finish.
	r.advanceClock(6 * day)
	if p = r.finish(p); p.State != StateDone {
		t.Fatalf("the plan after its films ran: %+v", p)
	}
}

// Scenario (ii): a bad copy is reported after the plan finished. The kind
// holds on the device — a film of it in another open plan goes back to held,
// a new plan proposes a test — and the memory leaves confirmed.
func TestScenarioABadCopyAfterThePlanFinished(t *testing.T) {
	r, p, rec, q := scenarioRig(t)
	r.sawOn(rec, SeenCopyDirect)
	r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	r.answer(r.open(KindRelease, p.ID, "")[0].ID, Answer{Resolution: ResolutionNowWhenIdle})
	if p = r.finish(p); p.State != StateDone {
		t.Fatalf("setup, the plan did not finish: %+v", p)
	}
	// Another plan of the confirmed kind queues at once, no test.
	r.fileAs("d", 40, fixqueue.RemedyP7MELToP81)
	other := r.proposeAs("", agent, "d")
	if it := item(other, "d"); it.Test || !it.NoCanary || it.State != string(fixqueue.StateQueued) {
		t.Fatalf("setup, the confirmed kind was tested: %+v", it)
	}

	w, err := r.svc.ReportProblem(r.recOf(p, "c").ID, SymptomWrongColours, owner)
	if err != nil {
		t.Fatal(err)
	}
	if w.Kind != KindWrong || w.State != store.DecisionOpen || w.Symptom != SymptomWrongColours || w.Held != 1 || w.Copies != 3 {
		t.Fatalf("wrong: %+v", w)
	}
	if st := r.status("dev1", fix.RecipeP7ToP81); st.State != KindNotTested || st.Record.How != HowProblem {
		t.Fatalf("memory still confirmed: %+v %+v", st, st.Record)
	}
	other, _ = r.svc.Get(other.ID)
	if it := item(other, "d"); it.State != ItemHeld || it.FixID != "" || !other.Open() {
		t.Fatalf("the other plan's film did not hold: %+v", other)
	}
	if p, _ = r.svc.Get(p.ID); p.State != StateDone || r.recOf(p, "c").State != fixqueue.StateDone {
		t.Fatalf("the finished plan or its copy changed by itself: %+v", p)
	}
	r.fileAs("e", 50, fixqueue.RemedyP7MELToP81)
	if n := r.proposeAs("", agent, "e"); !item(n, "e").Test {
		t.Fatalf("a new plan after the report proposed no test: %+v", n.Items)
	}
}

// Scenarios (iii), (iv) and (v): the owner says "played right" but the
// server did not see the copy play directly on the device — only the original
// played, the copy played converted, or nothing was seen at all. Each time:
// not confirmed, with the reason; "fix the remaining anyway, untested" runs
// the queue and remembers not_tested; a new plan with another film of the
// kind proposes a test. (v) also proposes a test without the release.
func TestScenarioPlayedRightNotSeenDirect(t *testing.T) {
	cases := []struct {
		name, seen, reason, words string
	}{
		{"iii only the original played", SeenOriginal, UnconfirmedOriginal, "Your TV played the original, not the new copy"},
		{"iv the copy played converted", SeenCopyConverted, UnconfirmedConverted, "The copy played, but the server converted it"},
		{"v no session seen", "", UnconfirmedNotSeen, "We could not see whether it played directly"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, p, rec, q := scenarioRig(t)
			if c.seen != "" {
				r.sawOn(rec, c.seen)
			}
			d := r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
			if d.State != store.DecisionOpen || d.UnconfirmedReason != c.reason || !strings.Contains(d.UnconfirmedWords, c.words) {
				t.Fatalf("not confirmed: %+v", d)
			}
			if ks, _ := r.db.FixKinds("dev1"); len(ks) != 0 {
				t.Fatalf("remembered: %+v", ks)
			}
			if st := r.status("dev1", fix.RecipeP7ToP81); st.State == KindConfirmed {
				t.Fatalf("confirmed: %+v", st)
			}
			if len(r.open(KindRelease, p.ID, "")) != 0 {
				t.Fatal("a release opened")
			}
			// A new plan for another film of the kind proposes a test.
			r.fileAs("d", 40, fixqueue.RemedyP7MELToP81)
			if n := r.proposeAs("", agent, "d"); !item(n, "d").Test {
				t.Fatalf("no test proposed: %+v", n.Items)
			}

			d = r.answer(q.ID, Answer{Resolution: ResolutionReleaseUntested})
			if d.State != store.DecisionResolved {
				t.Fatalf("release untested: %+v", d)
			}
			st := r.status("dev1", fix.RecipeP7ToP81)
			if st.State != KindNotTested || st.Record == nil || st.Record.How != HowUntested {
				t.Fatalf("memory: %+v %+v", st, st.Record)
			}
			p, _ = r.svc.Get(p.ID)
			for _, src := range []string{"b", "c"} {
				if fx := r.recOf(p, src); fx.State != fixqueue.StateQueued || !fx.NoCanary {
					t.Fatalf("%s not queued: %+v", src, fx)
				}
			}
			if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryPassed || got.CanaryBy != fixqueue.CanaryByUntested {
				t.Fatalf("the test still holds its batch: %+v", got)
			}
			if p = r.finish(p); p.State != StateDone {
				t.Fatalf("the queue did not run to the end: %+v", p)
			}
			r.fileAs("e", 50, fixqueue.RemedyP7MELToP81)
			if n := r.proposeAs("", agent, "e"); !item(n, "e").Test {
				t.Fatalf("no test proposed after the untested release: %+v", n.Items)
			}
		})
	}
}

// A kind the device confirmed skips the test in a new plan: every film of it
// queues at once in a batch with no first-copy check.
func TestScenarioAConfirmedKindSkipsTheTest(t *testing.T) {
	r, _, rec, q := scenarioRig(t)
	r.sawOn(rec, SeenCopyDirect)
	r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	r.fileAs("d", 40, fixqueue.RemedyP7MELToP81)
	r.fileAs("e", 50, fixqueue.RemedyP7MELToP81)
	n := r.proposeAs("", agent, "d", "e")
	for _, src := range []string{"d", "e"} {
		it, fx := item(n, src), r.recOf(n, src)
		if it.Test || !it.NoCanary || it.State != string(fixqueue.StateQueued) || !fx.NoCanary {
			t.Fatalf("%s: %+v %+v", src, it, fx)
		}
	}
	if n.Waiting != nil && n.Waiting.Reason == WaitTest {
		t.Fatalf("the new plan waits for a test: %+v", n.Waiting)
	}
	if ds := r.open(KindCanary, n.ID, ""); len(ds) != 0 {
		t.Fatalf("a test question for a confirmed kind: %+v", ds)
	}
}

// "Fix everything without a test" records nothing, from proposal to the last
// published copy, and asks no test question.
func TestScenarioAnUntestedPlanRecordsNothing(t *testing.T) {
	r := testRig(t)
	r.svc.cfg.ScanGated = true
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("h", 10, fixqueue.RemedyHDR10PlusToHDR10)
	p := r.proposeAs(ModeUntested, owner, "a", "b", "h")
	for _, it := range p.Items {
		rec := r.recOf(p, it.SourceID)
		r.publish(p, it.SourceID)
		r.svc.CopyListed(r.fixes.set(rec.ID, func(*fixqueue.Record) {}), ListedCopy{Device: "TV", At: r.clock()})
	}
	if p, _ = r.svc.Get(p.ID); p.State != StateDone {
		t.Fatalf("plan: %+v", p)
	}
	if ks, _ := r.db.FixKinds("dev1"); len(ks) != 0 {
		t.Fatalf("an untested plan remembered: %+v", ks)
	}
	if ds := r.all(KindCanary, "", ""); len(ds) != 0 {
		t.Fatalf("an untested plan asked: %+v", ds)
	}
	for _, rc := range []fix.Recipe{fix.RecipeP7ToP81, fix.RecipeHDR10PlusToHDR10} {
		if st := r.status("dev1", rc); st.State != KindNotTested || st.Record != nil {
			t.Fatalf("%s: %+v", rc, st)
		}
	}
}

// An agent answers nothing of the flow: not the test question (any answer,
// legacy ones too), not the release, not the wrong card, not a problem
// report, not the swap, not the reminder day. Nothing it tried changed state.
func TestScenarioAnAgentCannotAnswer(t *testing.T) {
	r, p, rec, q := scenarioRig(t)
	r.sawOn(rec, SeenCopyDirect)
	for _, res := range []string{ResolutionPlayedRight, ResolutionSomethingWrong, ResolutionDidntWatch,
		ResolutionReleaseUntested, ResolutionContinue, ResolutionStop} {
		if _, err := r.svc.ResolveWith(q.ID, Answer{Resolution: res, Symptom: SymptomStutter}, agent); !errors.Is(err, ErrOwnerOnly) {
			t.Fatalf("an agent answered the test %s: %v", res, err)
		}
	}
	if _, err := r.svc.RemindTestOn(rec.ID, r.clock().Add(day), agent); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("an agent picked the reminder: %v", err)
	}
	if _, err := r.svc.SwapTest(p.ID, "b", agent); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("an agent swapped the test: %v", err)
	}
	if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("an agent's try moved the test: %+v", got)
	}
	if ks, _ := r.db.FixKinds("dev1"); len(ks) != 0 {
		t.Fatalf("an agent's try was remembered: %+v", ks)
	}

	r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	rel := r.open(KindRelease, p.ID, "")[0]
	for _, res := range []string{ResolutionTonight, ResolutionNowWhenIdle, ResolutionLater} {
		if _, err := r.svc.ResolveWith(rel.ID, Answer{Resolution: res}, agent); !errors.Is(err, ErrOwnerOnly) {
			t.Fatalf("an agent released %s: %v", res, err)
		}
	}
	if p, _ = r.svc.Get(p.ID); item(p, "b").State != ItemHeld {
		t.Fatalf("an agent's try released a film: %+v", item(p, "b"))
	}

	if _, err := r.svc.ReportProblem(rec.ID, SymptomStutter, agent); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("an agent reported a problem: %v", err)
	}
	if st := r.status("dev1", fix.RecipeP7ToP81); st.State != KindConfirmed {
		t.Fatalf("an agent's report demoted the memory: %+v", st)
	}
	w, err := r.svc.ReportProblem(rec.ID, SymptomStutter, owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, res := range []string{ResolutionTestAnother, ResolutionDontOffer, ResolutionHideCopy, ResolutionHideKind, ResolutionDismiss} {
		if _, err := r.svc.ResolveWith(w.ID, Answer{Resolution: res}, agent); !errors.Is(err, ErrOwnerOnly) {
			t.Fatalf("an agent answered the wrong card %s: %v", res, err)
		}
	}
	if got := r.recOf(p, "a"); got.State != fixqueue.StateDone {
		t.Fatalf("an agent's try hid the copy: %+v", got)
	}
}
