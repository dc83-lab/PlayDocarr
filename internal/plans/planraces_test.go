package plans

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// restart is the service started again on the same store and fix queue: as
// the server does at start, it finishes an untested release a stop
// interrupted.
func (r *rig) restart() {
	r.svc = New(r.svc.cfg)
	r.svc.FinishUntestedReleases()
}

// oneKindPlan proposes a test-first plan with three films of the P7 kind
// (test "a", held "b" and "c") and publishes the test.
func oneKindPlan(t *testing.T) (*rig, Plan, fixqueue.Record) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("c", 30, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "a", "b", "c")
	if !item(p, "a").Test || item(p, "b").State != ItemHeld {
		t.Fatalf("setup: %+v", p.Items)
	}
	return r, p, r.publish(p, "a")
}

// crashBeforeTheAnswer gives "fix the rest untested" to the test's question
// and stops the service after the films were released and before the test's
// answer was stored.
func (r *rig) crashBeforeTheAnswer(q Decision) {
	r.t.Helper()
	r.fixes.confirmErr = errors.New("the server stopped")
	if _, err := r.svc.ResolveWith(q.ID, Answer{Resolution: ResolutionReleaseUntested}, owner); err == nil {
		r.t.Fatal("an answer that was not stored said it was")
	}
	r.fixes.confirmErr = nil
}

// releasedFilms counts the plan's fix records in a release batch.
func (r *rig) releasedFilms(p Plan) int {
	recs, _ := r.svc.cfg.Fixes.Records()
	n := 0
	for _, x := range recs {
		if x.PlanID == p.ID && strings.Contains(x.Batch, releaseSuffix) {
			n++
		}
	}
	return n
}

// settledUntested: the test was answered untested, its question closed with
// that answer, and the device remembers the kind as not tested.
func (r *rig) settledUntested(p Plan, src string, q Decision, why string) {
	r.t.Helper()
	if got := r.recOf(p, src); got.CanaryBy != fixqueue.CanaryByUntested {
		r.t.Fatalf("%s: the test's answer: %+v", why, got)
	}
	d, err := r.svc.Decision(q.ID)
	if err != nil || d.State != store.DecisionResolved || d.Resolution != ResolutionReleaseUntested {
		r.t.Fatalf("%s: the question: %+v %v", why, d, err)
	}
	if st := r.status("dev1", fix.RecipeP7ToP81); st.State != KindNotTested {
		r.t.Fatalf("%s: memory: %+v", why, st)
	}
}

// "Fix the rest untested" whose release fails (the server stopping between
// its writes) stores no answer: after a restart the test still asks, its
// films still wait, and the same answer releases them.
func TestAnInterruptedUntestedReleaseKeepsTheQuestion(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	q := r.question(rec.ID)
	r.fixes.enqueueErr = func(batch string) error {
		if strings.Contains(batch, releaseSuffix) {
			return errors.New("the server stopped")
		}
		return nil
	}
	if _, err := r.svc.ResolveWith(q.ID, Answer{Resolution: ResolutionReleaseUntested}, owner); err == nil {
		t.Fatal("a release that could not queue its films said it did")
	}
	r.fixes.enqueueErr = nil
	r.restart()

	if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("the test was answered although its films were not released: %+v", got)
	}
	if got := r.question(rec.ID); got.ID != q.ID {
		t.Fatalf("the question after a restart: %+v", got)
	}
	p, _ = r.svc.Get(p.ID)
	for _, src := range []string{"b", "c"} {
		if it := item(p, src); it.State != ItemHeld {
			t.Fatalf("%s after the failed release: %+v", src, it)
		}
	}
	if d := r.answer(q.ID, Answer{Resolution: ResolutionReleaseUntested}); d.State != store.DecisionResolved {
		t.Fatalf("the same answer again: %+v", d)
	}
	p, _ = r.svc.Get(p.ID)
	for _, src := range []string{"b", "c"} {
		if fx := r.recOf(p, src); fx.State != fixqueue.StateQueued || !fx.NoCanary {
			t.Fatalf("%s not released: %+v", src, fx)
		}
	}
	r.settledUntested(p, "a", q, "after the second answer")
}

// A crash after the films were released but before the test's answer was
// stored leaves the films on their way and the test still asking — never held
// films with no question left. The service finishes the answer itself at its
// next start: restarted at once, or after the released films finished (the
// plan done), the test is closed as untested, its films are not released a
// second time, and nobody has to give the answer again.
func TestTheServiceFinishesAnUntestedReleaseACrashInterrupted(t *testing.T) {
	for _, finishedFirst := range []bool{false, true} {
		why := fmt.Sprintf("finishedFirst=%v", finishedFirst)
		r, p, rec := oneKindPlan(t)
		q := r.question(rec.ID)
		r.crashBeforeTheAnswer(q)

		p, _ = r.svc.Get(p.ID)
		for _, src := range []string{"b", "c"} {
			fx := r.recOf(p, src)
			if fx.State != fixqueue.StateQueued || !fx.NoCanary || !strings.Contains(fx.Batch, untestedSuffix) {
				t.Fatalf("%s: %s held after the release: %+v", why, src, fx)
			}
		}
		if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryWaiting {
			t.Fatalf("%s: the test before the restart: %+v", why, got)
		}
		if finishedFirst {
			if p = r.finish(p); p.State != StateDone {
				t.Fatalf("the plan once its released films finished: %s %+v", p.State, p.Items)
			}
		}
		before := r.releasedFilms(p)
		r.restart()

		r.settledUntested(p, "a", q, why)
		if n := r.releasedFilms(p); n != before || n != 2 {
			t.Fatalf("%s: films released: %d, was %d", why, n, before)
		}
		// Done once: a second start changes nothing.
		r.restart()
		r.settledUntested(p, "a", q, why+", second start")
	}
}

// Asked again before a restart, the same "fix the rest untested" answer
// stores only the answer: the films are not released a second time, the test
// is answered untested and the device remembers the kind as not tested. Asked
// as the test question's answer and as the plan's kind release alike; the
// plan's kind release also once the released films finished and the plan is
// done.
func TestRetryingTheUntestedReleaseAfterACrashStoresTheAnswer(t *testing.T) {
	for _, c := range []struct{ viaPlan, finishedFirst bool }{{false, false}, {true, false}, {true, true}} {
		why := fmt.Sprintf("viaPlan=%v finishedFirst=%v", c.viaPlan, c.finishedFirst)
		r, p, rec := oneKindPlan(t)
		q := r.question(rec.ID)
		r.crashBeforeTheAnswer(q)
		if c.finishedFirst {
			if p = r.finish(p); p.State != StateDone {
				t.Fatalf("%s: the plan: %s", why, p.State)
			}
		}
		before := r.releasedFilms(p)
		if before != 2 {
			t.Fatalf("%s: films released by the first answer: %d", why, before)
		}

		if c.viaPlan {
			if _, err := r.svc.ReleaseUntested(p.ID, string(fix.RecipeP7ToP81), Answer{}, owner); err != nil {
				t.Fatalf("%s: the plan's release asked again: %v", why, err)
			}
		} else if d := r.answer(q.ID, Answer{Resolution: ResolutionReleaseUntested}); d.State != store.DecisionResolved {
			t.Fatalf("%s: the same answer again: %+v", why, d)
		}
		if n := r.releasedFilms(p); n != before {
			t.Fatalf("%s: the films were released again: %d records, was %d", why, n, before)
		}
		r.settledUntested(p, "a", q, why)
		// Answered now, a third time is refused as before.
		if _, err := r.svc.ReleaseUntested(p.ID, string(fix.RecipeP7ToP81), Answer{}, owner); err == nil {
			t.Fatalf("%s: a third release was accepted", why)
		}
	}
}

// An ordinary release — one that followed a passed test, here another plan's
// — never answers a test of the plan that still waits: not at start, and not
// by an "untested" answer that has nothing of its own to release.
func TestAnOrdinaryReleaseNeverClosesATest(t *testing.T) {
	r, p, rec := oneKindPlan(t)
	q := r.question(rec.ID)
	r.svc.mu.Lock()
	err := r.svc.releaseKind(p.ID, string(fix.RecipeP7ToP81), ResolutionTonight, nil, owner, "", "")
	r.svc.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	p, _ = r.svc.Get(p.ID)
	if fx := r.recOf(p, "b"); fx.State != fixqueue.StateQueued || strings.Contains(fx.Batch, untestedSuffix) {
		t.Fatalf("the ordinary release: %+v", fx)
	}
	for _, finished := range []bool{false, true} {
		if finished {
			r.finish(p)
		}
		r.restart()
		if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryWaiting || got.CanaryBy != "" {
			t.Fatalf("an ordinary release answered the test (finished=%v): %+v", finished, got)
		}
		if got := r.question(rec.ID); got.ID != q.ID {
			t.Fatalf("the question (finished=%v): %+v", finished, got)
		}
	}
	_, err = r.svc.ResolveWith(q.ID, Answer{Resolution: ResolutionReleaseUntested}, owner)
	if !errors.Is(err, ErrBadRequest) {
		t.Fatalf("an untested answer with nothing it released: %v", err)
	}
}

// Only a batch an untested answer released counts, and only while no film of
// the kind waits.
func TestOnlyAnUntestedReleaseCountsAsReleasedUntested(t *testing.T) {
	p := Plan{ID: "p1", Items: []Item{
		{SourceID: "a", Recipe: "k", Test: true, Batch: KindBatch("p1", "k"), FixID: "t1"},
		{SourceID: "b", Recipe: "k", State: ItemApproved, Batch: KindBatch("p1", "k")},
		{SourceID: "c", Recipe: "o", State: ItemApproved, Batch: untestedBatch("p1", "o", "t1")},
	}}
	if untestedReleased(p, "k", "t1") {
		t.Fatal("a kind none of whose films a release let go counts as released")
	}
	p.Items[1].Batch = KindBatch("p1", "k") + releaseSuffix
	if untestedReleased(p, "k", "t1") {
		t.Fatal("a passed test's release counts as an untested one")
	}
	p.Items[1].Batch = untestedBatch("p1", "k", "t1") + "-2"
	if !untestedReleased(p, "k", "t1") || !p.releasedBatch(p.Items[1].Batch) {
		t.Fatal("a kind a second untested release let go does not count as released")
	}
	p.Items[1].Batch = untestedBatch("p1", "k", "t1")
	if !untestedReleased(p, "k", "t1") || !kindReleasedUntested(p, "k") {
		t.Fatal("a kind an untested release let go does not count as released")
	}
	// Another test's untested release never answers this one (a later test
	// the owner asked for after a problem held the kind again).
	if untestedReleased(p, "k", "t2") || untestedReleased(p, "k", "") {
		t.Fatal("one test's untested release answers another")
	}
	p.Items = append(p.Items, Item{SourceID: "d", Recipe: "k", State: ItemHeld})
	if untestedReleased(p, "k", "t1") {
		t.Fatal("a kind with a film still waiting counts as released")
	}
}

// The listing watcher works from a snapshot: a test answered "fix the rest
// untested" between its read and CopyListed gets no question.
func TestAListingAfterTheTestWasAnsweredOpensNoQuestion(t *testing.T) {
	r := testRig(t)
	r.svc.cfg.ScanGated = true
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "a", "b")
	snapshot := r.publish(p, "a")
	if len(r.all(KindCanary, "", snapshot.ID)) != 0 {
		t.Fatal("a question opened before the copy was listed")
	}
	if _, err := r.svc.ReleaseUntested(p.ID, string(fix.RecipeP7ToP81), Answer{}, owner); err != nil {
		t.Fatal(err)
	}
	r.svc.CopyListed(snapshot, ListedCopy{Device: "Living room TV", At: r.clock()})
	if ds := r.all(KindCanary, "", snapshot.ID); len(ds) != 0 {
		t.Fatalf("a question for a test answered already: %+v", ds)
	}
	// A test still waiting is asked as before.
	r2 := testRig(t)
	r2.svc.cfg.ScanGated = true
	r2.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r2.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	p2 := r2.proposeAs("", agent, "a", "b")
	rec := r2.publish(p2, "a")
	r2.svc.CopyListed(rec, ListedCopy{Device: "Living room TV", At: r2.clock()})
	r2.question(rec.ID)
}

// keep keeps a device in the store; its id is the store's.
func (r *rig) keep(name string) store.Device {
	r.t.Helper()
	d, err := r.db.CreateDevice(store.Device{Name: name, ProfileID: "generic"}, r.clock())
	if err != nil {
		r.t.Fatal(err)
	}
	return d
}

// directCopy adds a published copy no plan made; device "" is a copy stored
// before copies named their device.
func (r *rig) directCopy(id, device string) {
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	r.fixes.recs = append(r.fixes.recs, fixqueue.Record{ID: id, Batch: id, SourceID: "src-" + id, Title: "Film " + id,
		Remedy: fixqueue.RemedyP7MELToP81, State: fixqueue.StateDone, Size: 1e9, DeviceID: device})
}

func (r *rig) stateOf(id string) fixqueue.State {
	r.t.Helper()
	if rec, ok := r.svc.fixRecord(id); ok {
		return rec.State
	}
	r.t.Fatalf("no fix %s", id)
	return ""
}

// With one device kept, a direct copy stored before copies named their
// device counts on it, as the report puts it: "hide every copy" hides it with
// the reported one.
func TestHidingEveryCopyHidesALegacyDirectCopyOnTheOnlyDevice(t *testing.T) {
	r := testRig(t)
	tv := r.keep("Living room TV")
	r.directCopy("d1", tv.ID)
	r.directCopy("d2", "")
	w, err := r.svc.ReportProblemOn("d1", SymptomStutter, tv.ID, owner)
	if err != nil || w.Copies != 2 {
		t.Fatalf("the report: %+v %v", w, err)
	}
	d := r.answer(w.ID, Answer{Resolution: ResolutionHideKind})
	if !strings.HasPrefix(d.AnswerWords, "Hid 2 copies") || strings.Contains(d.AnswerWords, "not made by a plan") {
		t.Errorf("the recorded answer: %q", d.AnswerWords)
	}
	for _, id := range []string{"d1", "d2"} {
		if st := r.stateOf(id); st != fixqueue.StateUndone {
			t.Errorf("%s was not hidden: %s", id, st)
		}
	}
}

// With several devices kept, a legacy direct copy counts on no device: "hide
// every copy" that would hide none refuses and says why, and one that hides
// others says which it left.
func TestHidingEveryCopyRefusesWhenNoDeviceCanBeTold(t *testing.T) {
	r := testRig(t)
	tv := r.keep("Living room TV")
	r.keep("Bedroom TV")
	r.directCopy("d1", tv.ID)
	r.directCopy("d2", "")
	w, err := r.svc.ReportProblemOn("d1", SymptomStutter, tv.ID, owner)
	if err != nil || w.Copies != 1 {
		t.Fatalf("the report: %+v %v", w, err)
	}
	// The reported copy is undone first: only the legacy one is left.
	if _, _, err := r.svc.Undo("d1", owner); err != nil {
		t.Fatal(err)
	}
	_, err = r.svc.ResolveWith(w.ID, Answer{Resolution: ResolutionHideKind}, owner)
	if !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), "1 copy of this kind was not made by a plan") ||
		!strings.Contains(err.Error(), "Nothing was hidden") {
		t.Fatalf("hiding every copy with none this device's: %v", err)
	}
	if got, err := r.svc.Decision(w.ID); err != nil || got.State != store.DecisionOpen || got.Answered != "" {
		t.Fatalf("the card after the refusal: %+v %v", got, err)
	}
	if st := r.stateOf("d2"); st != fixqueue.StateDone {
		t.Fatalf("the legacy copy: %s", st)
	}

	// A copy that can be told is hidden; the answer names the one left.
	r.directCopy("d3", tv.ID)
	d := r.answer(w.ID, Answer{Resolution: ResolutionHideKind})
	if !strings.HasPrefix(d.AnswerWords, "Hid 1 copy") ||
		!strings.Contains(d.AnswerWords, "1 copy of this kind was not made by a plan and names no device the server can tell") ||
		!strings.Contains(d.AnswerWords, "Undo this fix") {
		t.Errorf("the recorded answer: %q", d.AnswerWords)
	}
	if r.stateOf("d3") != fixqueue.StateUndone || r.stateOf("d2") != fixqueue.StateDone {
		t.Errorf("after hiding: d3 %s, d2 %s", r.stateOf("d3"), r.stateOf("d2"))
	}
}
