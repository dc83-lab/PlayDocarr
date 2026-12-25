package plans

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// publish makes an item's queued fix a published copy: a test waits for its
// answer (its question opens), any other copy is simply done.
func (r *rig) publish(p Plan, src string) fixqueue.Record {
	r.t.Helper()
	it := item(p, src)
	rec := r.fixes.set(r.recOf(p, src).ID, func(x *fixqueue.Record) {
		x.State, x.StartedAt, x.Size = fixqueue.StateDone, r.clock(), x.AnalysedSize
		if it.Test {
			x.Canary, x.CanaryState = true, fixqueue.CanaryWaiting
		}
	})
	r.svc.FixFinished(rec)
	return rec
}

// question is the open test question about a fix.
func (r *rig) question(fixID string) Decision {
	r.t.Helper()
	ds := r.open(KindCanary, "", fixID)
	if len(ds) != 1 {
		r.t.Fatalf("test questions of %s: %+v", fixID, ds)
	}
	return ds[0]
}

// answer resolves a decision as the owner.
func (r *rig) answer(id string, a Answer) Decision {
	r.t.Helper()
	d, err := r.svc.ResolveWith(id, a, owner)
	if err != nil {
		r.t.Fatalf("answer %s %s: %v", id, a.Resolution, err)
	}
	return d
}

// seenDirect records the copy seen playing directly on the device's app.
func (r *rig) seenDirect(rec fixqueue.Record) {
	r.svc.TestSeen(rec, SeenCopyDirect, Sighting{PlayerID: "box-app", Player: "Box · App", Client: "App", At: r.clock()})
}

// twoKindPlan proposes a test-first plan with three films of the P7 kind
// (test "a", held "b" and "c") and one HDR10+ film (test "h"), and publishes
// the P7 test.
func twoKindPlan(t *testing.T) (*rig, Plan, fixqueue.Record) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("c", 30, fixqueue.RemedyP7MELToP81)
	r.fileAs("h", 10, fixqueue.RemedyHDR10PlusToHDR10)
	p := r.proposeAs("", agent, "a", "b", "c", "h")
	if !item(p, "a").Test || item(p, "b").State != ItemHeld {
		t.Fatalf("setup: %+v", p.Items)
	}
	return r, p, r.publish(p, "a")
}

// OpenWrong names the copies whose kind has an open "something was wrong" on
// their plan's device (their originals are then not deleted), not those of
// another kind, and none once it is answered.
func TestOpenWrongNamesOnlyThatKind(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	recs, _ := r.svc.cfg.Fixes.Records()
	if got, err := r.svc.OpenWrong(recs); err != nil || len(got) != 0 {
		t.Fatalf("before: %v %v", got, err)
	}
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: SymptomStutter})
	recs, _ = r.svc.cfg.Fixes.Records()
	got, err := r.svc.OpenWrong(recs)
	if err != nil || !got[rec.ID] {
		t.Fatalf("the reported copy: %v %v", got, err)
	}
	for _, x := range recs {
		if fixqueue.RecipeOf(x.Remedy) != fixqueue.RecipeOf(rec.Remedy) && got[x.ID] {
			t.Errorf("another kind is held: %s", x.ID)
		}
	}
	w := r.open(KindWrong, p.ID, rec.ID)[0]
	r.answer(w.ID, Answer{Resolution: ResolutionDismiss})
	if got, _ := r.svc.OpenWrong(recs); len(got) != 0 {
		t.Fatalf("after the answer: %v", got)
	}
}

// An open regression of a fix (its copy plays worse, or its test was answered
// wrong where no per-kind test asks) holds that fix's original too, until it
// is answered.
func TestOpenWrongCountsAnOpenRegressionOfTheFix(t *testing.T) {
	r := newRig(t)
	recs := []fixqueue.Record{{ID: "reg"}, {ID: "other"}}
	if err := r.svc.tryOpenDecision(KindRegression, "", "reg", "", decisionBody{Note: "plays worse"}); err != nil {
		t.Fatal(err)
	}
	got, err := r.svc.OpenWrong(recs)
	if err != nil || !got["reg"] || got["other"] {
		t.Fatalf("got %v %v", got, err)
	}
	r.svc.closeDecisions(KindRegression, "", "reg", ResolutionDismiss, Actor{}, "")
	if got, _ := r.svc.OpenWrong(recs); len(got) != 0 {
		t.Fatalf("after the answer: %v", got)
	}
}

// A copy no plan made (queued directly) is reported on the device it names,
// or on the device the server gives; one with neither is refused. Its kind
// then counts it among the device's copies, and its original waits (OpenWrong)
// — a copy naming no device only while the open report is about itself.
func TestProblemOnADirectCopyHoldsOnItsDevice(t *testing.T) {
	r := testRig(t)
	r.fixes.mu.Lock()
	r.fixes.recs = append(r.fixes.recs,
		fixqueue.Record{ID: "d1", Batch: "d1", SourceID: "s1", Title: "One", Remedy: fixqueue.RemedyP7MELToP81, State: fixqueue.StateDone, Size: 100, DeviceID: "dev1"},
		fixqueue.Record{ID: "d2", Batch: "d2", SourceID: "s2", Title: "Two", Remedy: fixqueue.RemedyP7MELToP81, State: fixqueue.StateDone, Size: 50})
	r.fixes.mu.Unlock()
	if _, err := r.svc.ReportProblem("d2", SymptomStutter, owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("a direct copy naming no device: %v", err)
	}
	w, err := r.svc.ReportProblem("d1", SymptomStutter, owner)
	if err != nil || w.Kind != KindWrong || w.DeviceID != "dev1" || w.PlanID != "" || w.Copies != 1 || w.CopyBytes != 100 {
		t.Fatalf("a direct copy naming its device: %+v %v", w, err)
	}
	recs, _ := r.svc.cfg.Fixes.Records()
	if got, err := r.svc.OpenWrong(recs); err != nil || !got["d1"] || got["d2"] {
		t.Fatalf("held originals: %v %v", got, err)
	}
	r.answer(w.ID, Answer{Resolution: ResolutionDismiss})
	w, err = r.svc.ReportProblemOn("d2", SymptomNoSound, "dev1", owner)
	if err != nil || w.DeviceID != "dev1" || w.FixID != "d2" {
		t.Fatalf("a direct copy on the device the server gave: %+v %v", w, err)
	}
	if got, _ := r.svc.OpenWrong(recs); !got["d2"] || !got["d1"] {
		t.Fatalf("held originals after the second report: %v", got)
	}
}

// "Played right" with the copy seen playing directly on the device: the
// test passes, the device remembers the kind as confirmed for the app it was
// seen on, and a release decision opens for the held films; its click
// approves them into a fresh batch with no first-copy check, lapsing seven
// days after the click, only until that batch starts.
func TestPlayedRightSeenDirectConfirmsAndOpensTheRelease(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	r.seenDirect(rec)
	d := r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionPlayedRight})
	if d.State != store.DecisionResolved || d.Resolution != ResolutionPlayedRight {
		t.Fatalf("the test question: %+v", d)
	}
	if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryPassed || got.CanaryBy != fixqueue.CanaryByOwner {
		t.Fatalf("the test's fix: %+v", got)
	}
	st := r.status("dev1", fix.RecipeP7ToP81)
	if st.State != KindConfirmed || st.Record.How != HowSeenDirect || st.Record.Client != "App" || st.Record.TestFixID != rec.ID {
		t.Fatalf("memory: %+v %+v", st, st.Record)
	}
	rel := r.open(KindRelease, p.ID, "")
	if len(rel) != 1 || rel[0].Recipe != string(fix.RecipeP7ToP81) || rel[0].Remainder == nil ||
		rel[0].Remainder.Films != 2 || rel[0].Remainder.Bytes != 50 || rel[0].Remainder.Nights != 1 ||
		!strings.Contains(rel[0].Note, "remaining 2 films") {
		t.Fatalf("release: %+v", rel)
	}
	p, _ = r.svc.Get(p.ID)
	if item(p, "b").State != ItemHeld {
		t.Fatalf("a pass released the films by itself: %+v", item(p, "b"))
	}
	// The click is a fresh approval: day 8 counts for nothing.
	r.advanceClock(8 * 24 * time.Hour)
	if d := r.answer(rel[0].ID, Answer{Resolution: ResolutionTonight}); d.Resolution != ResolutionTonight || d.State != store.DecisionResolved {
		t.Fatalf("release: %+v", d)
	}
	p, _ = r.svc.Get(p.ID)
	for _, src := range []string{"b", "c"} {
		it, fx := item(p, src), r.recOf(p, src)
		if it.State != string(fixqueue.StateQueued) || it.ApprovedBy != RoleOwner || !it.ApprovedAt.Equal(r.clock()) ||
			fx.Batch != p7Batch+"/rest" || !fx.NoCanary || !fx.LapseUntilStart || !fx.ExpiresAt.Equal(r.clock().Add(ExpireAfter)) ||
			fx.OutsideWindow {
			t.Fatalf("%s after the release: %+v %+v", src, it, fx)
		}
	}
	if it := item(p, "h"); it.State != string(fixqueue.StateQueued) || !it.Test {
		t.Fatalf("the other kind's test was touched: %+v", it)
	}
}

// A direct sighting counts for a test only from an app still bound to the
// device: after the device is bound to another app, the old app's saved
// sighting backs no "played right" (it is set aside, kept in the record),
// a new one from the old app is not kept, and the newly bound app's own
// sighting takes its place and is what the kind is remembered for.
func TestADirectSightingFromAnAppNoLongerBoundDoesNotCount(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	r.seenDirect(rec) // on "App", bound then
	if s := r.question(rec.ID).Seen; s.Direct == nil || s.Summary != SeenCopyDirect {
		t.Fatalf("seen: %+v", s)
	}
	r.svc.cfg.BoundClients = func(string) ([]string, error) { return []string{"New app"}, nil }

	q := r.question(rec.ID)
	d := r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	if d.State != store.DecisionOpen || d.UnconfirmedReason != UnconfirmedNotSeen {
		t.Fatalf("a sighting on an unbound app backed the answer: %+v", d)
	}
	if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("the test passed: %+v", got)
	}
	if ks, _ := r.db.FixKinds("dev1"); len(ks) != 0 {
		t.Fatalf("remembered: %+v", ks)
	}
	s := r.question(rec.ID).Seen
	if s.Direct != nil || s.Summary != SeenNothing || len(s.Unbound) != 1 || s.Unbound[0].Client != "App" {
		t.Fatalf("the unbound sighting was not set aside (kept): %+v", s)
	}

	// The old app seen again: not kept.
	if r.svc.TestSeen(rec, SeenCopyDirect, Sighting{PlayerID: "box-app", Client: "App", At: r.clock()}) {
		t.Fatal("a sighting on an unbound app counted")
	}
	if s := r.question(rec.ID).Seen; s.Direct != nil {
		t.Fatalf("kept: %+v", s)
	}
	// The newly bound app: kept, and it passes the test for that app.
	if !r.svc.TestSeen(rec, SeenCopyDirect, Sighting{PlayerID: "box-new", Client: "New app", At: r.clock()}) {
		t.Fatal("a sighting on the bound app did not count")
	}
	if s := r.question(rec.ID).Seen; s.Direct == nil || s.Direct.Client != "New app" || len(s.Unbound) != 1 {
		t.Fatalf("after the bound app's sighting: %+v", s)
	}
	d = r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	if d.State != store.DecisionResolved {
		t.Fatalf("the bound app's sighting did not back the answer: %+v", d)
	}
	st := r.status("dev1", fix.RecipeP7ToP81)
	if st.State != KindConfirmed || st.Record.Client != "New app" {
		t.Fatalf("memory: %+v %+v", st, st.Record)
	}
}

// A test question read after its device is bound to another app shows the
// old app's direct sighting set aside, with the summary settled again — in
// the list, the one decision and the open list (the Inbox) — before any
// answer; reading writes nothing.
func TestAnUnboundAppsSightingIsSetAsideOnRead(t *testing.T) {
	r, _, rec := twoKindPlan(t)
	r.seenDirect(rec) // on "App", bound then
	r.svc.cfg.BoundClients = func(string) ([]string, error) { return []string{"New app"}, nil }

	q := r.question(rec.ID) // the open list
	one, err := r.svc.Decision(q.ID)
	if err != nil {
		t.Fatal(err)
	}
	all, err := r.svc.Decisions(DecisionFilter{Kind: KindCanary, FixID: rec.ID})
	if err != nil || len(all) != 1 {
		t.Fatalf("list: %+v %v", all, err)
	}
	for _, d := range []Decision{q, one, all[0]} {
		s := d.Seen
		if s == nil || s.Direct != nil || s.Summary != SeenNothing || len(s.Unbound) != 1 || s.Unbound[0].Client != "App" {
			t.Fatalf("the unbound sighting was not set aside on read: %+v", s)
		}
	}
	row, err := r.db.Decision(q.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s := decisionOf(row).Seen; s.Direct == nil || len(s.Unbound) != 0 {
		t.Fatalf("reading wrote: %+v", s)
	}
	// Bound again: the sighting counts again on read.
	r.svc.cfg.BoundClients = func(string) ([]string, error) { return []string{"App"}, nil }
	if s := r.question(rec.ID).Seen; s.Direct == nil || s.Summary != SeenCopyDirect || len(s.Unbound) != 0 {
		t.Fatalf("bound again: %+v", s)
	}
}

// A test closed after its device is bound to another app does not record
// the old app's direct sighting as what the tightened rule saw: the shadow
// tally says nothing was seen, and the closed record keeps it set aside.
func TestTheShadowTallyLeavesOutAnUnboundAppsSighting(t *testing.T) {
	r, _, rec := twoKindPlan(t)
	r.svc.cfg.Audit = r.db
	r.seenDirect(rec) // on "App", bound then
	r.svc.cfg.BoundClients = func(string) ([]string, error) { return []string{"New app"}, nil }
	q := r.question(rec.ID)
	r.answer(q.ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: SymptomStutter})

	rows, err := r.db.AuditRows(50, 0)
	if err != nil {
		t.Fatal(err)
	}
	var tally []string
	for _, x := range rows {
		if x.Code == "canary_shadow" && x.Target == rec.ID {
			tally = append(tally, x.Fields)
		}
	}
	if len(tally) != 1 || tally[0] != "old_rule=would_not_pass; tightened=nothing; answer=something_wrong; by=owner" {
		t.Fatalf("tally: %q", tally)
	}
	d, err := r.svc.Decision(q.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s := d.Seen; d.State != store.DecisionResolved || s.Direct != nil || s.Summary != SeenNothing || len(s.Unbound) != 1 {
		t.Fatalf("the closed record: %+v %+v", d, s)
	}
}

// A sighting saved before it was stored with its app's client name (an older
// version) is kept counting: which app it came from is not known.
func TestADirectSightingWithNoClientStillCounts(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	r.svc.TestSeen(rec, SeenCopyDirect, Sighting{PlayerID: "box-app", At: r.clock()})
	r.svc.cfg.BoundClients = func(string) ([]string, error) { return []string{"New app"}, nil }
	if d := r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionPlayedRight}); d.State != store.DecisionResolved {
		t.Fatalf("an older sighting stopped counting: %+v", d)
	}
	if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryPassed {
		t.Fatalf("the test: %+v", got)
	}
}

// "Played right" without the copy seen playing directly is not remembered
// (owner amendment: not even when nothing was seen at all): the question
// stays open with the reason in plain words; "fix the remaining anyway,
// untested" then releases the held films and remembers the kind as not
// tested.
func TestPlayedRightNotSeenStaysOpenAndReleaseUntestedRemembersNotTested(t *testing.T) {
	cases := []struct {
		name, reason, words string
		see                 func(r *rig, rec fixqueue.Record)
	}{
		{"nothing seen", UnconfirmedNotSeen, "Not seen playing on your device yet", func(*rig, fixqueue.Record) {}},
		{"only the original", UnconfirmedOriginal, "played the original, not the new copy", func(r *rig, rec fixqueue.Record) {
			r.svc.TestSeen(rec, SeenOriginal, Sighting{PlayerID: "box-app", Client: "App", At: r.clock()})
		}},
		{"the copy converted", UnconfirmedConverted, "the server converted it", func(r *rig, rec fixqueue.Record) {
			r.svc.TestSeen(rec, SeenCopyConverted, Sighting{PlayerID: "box-app", Client: "App", At: r.clock()})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, p, rec := twoKindPlan(t)
			c.see(r, rec)
			q := r.question(rec.ID)
			d := r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
			if d.State != store.DecisionOpen || d.UnconfirmedReason != c.reason || !strings.Contains(d.UnconfirmedWords, c.words) ||
				d.Answered != ResolutionPlayedRight || !strings.Contains(d.AnswerWords, "Nothing was remembered") {
				t.Fatalf("not confirmed: %+v", d)
			}
			if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryWaiting {
				t.Fatalf("the test passed: %+v", got)
			}
			if ks, _ := r.db.FixKinds("dev1"); len(ks) != 0 {
				t.Fatalf("remembered: %+v", ks)
			}
			if len(r.open(KindRelease, p.ID, "")) != 0 {
				t.Fatal("a release opened")
			}
			// The route answers 409 with the reason.
			var u *UnconfirmedError
			if _, err := r.svc.ConfirmCanary(rec.ID, owner); !errors.As(err, &u) || u.Reason != c.reason || !errors.Is(err, ErrNotConfirmed) {
				t.Fatalf("confirm: %v", err)
			}

			d = r.answer(q.ID, Answer{Resolution: ResolutionReleaseUntested, When: ResolutionNowWhenIdle})
			if d.State != store.DecisionResolved || d.Resolution != ResolutionReleaseUntested {
				t.Fatalf("release untested: %+v", d)
			}
			if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryPassed || got.CanaryBy != fixqueue.CanaryByUntested {
				t.Fatalf("the test's batch still holds: %+v", got)
			}
			st := r.status("dev1", fix.RecipeP7ToP81)
			if st.State != KindNotTested || st.Record == nil || st.Record.How != HowUntested ||
				st.Record.Note != "rest fixed without a test, "+r.clock().Format("2006-01-02") {
				t.Fatalf("memory: %+v %+v", st, st.Record)
			}
			p, _ = r.svc.Get(p.ID)
			for _, src := range []string{"b", "c"} {
				if fx := r.recOf(p, src); fx.State != fixqueue.StateQueued || !fx.NoCanary || !fx.OutsideWindow {
					t.Fatalf("%s not released now: %+v", src, fx)
				}
			}
			// The next plan with this kind offers a test again.
			r.fileAs("d", 10, fixqueue.RemedyP7MELToP81)
			if q := r.proposeAs("", agent, "d"); !item(q, "d").Test {
				t.Fatalf("no test offered after an untested release: %+v", q.Items)
			}
		})
	}
}

// An older build's answers still answer: continue is played_right, stop is
// something_wrong with no symptom. Agents answer no test; something_wrong
// needs a symptom.
func TestLegacyAnswersAndOwnerOnly(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	q := r.question(rec.ID)
	for _, res := range []string{ResolutionPlayedRight, ResolutionReleaseUntested, ResolutionSomethingWrong, ResolutionContinue} {
		if _, err := r.svc.ResolveWith(q.ID, Answer{Resolution: res, Symptom: SymptomStutter}, agent); !errors.Is(err, ErrOwnerOnly) {
			t.Fatalf("an agent answered %s: %v", res, err)
		}
	}
	if _, err := r.svc.ResolveWith(q.ID, Answer{Resolution: ResolutionSomethingWrong}, owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("something_wrong without a symptom: %v", err)
	}
	if _, err := r.svc.ResolveWith(q.ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: "smells"}, owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("an unknown symptom: %v", err)
	}
	if d := r.answer(q.ID, Answer{Resolution: ResolutionContinue}); d.State != store.DecisionOpen ||
		d.UnconfirmedReason != UnconfirmedNotSeen {
		t.Fatalf("continue: %+v", d)
	}
	d := r.answer(q.ID, Answer{Resolution: ResolutionStop})
	if d.Resolution != ResolutionSomethingWrong {
		t.Fatalf("stop: %+v", d)
	}
	ws := r.open(KindWrong, p.ID, rec.ID)
	if len(ws) != 1 || ws[0].Symptom != "" || ws[0].SymptomWords != SymptomWords("") || len(ws[0].Advice) == 0 {
		t.Fatalf("wrong after stop: %+v", ws)
	}
}

// "Something was wrong" on a test ends only its kind's batch: the plan stays
// open, the kind's films keep waiting, the other kind's test goes on, no
// undo is offered by itself — a wrong decision does, with advice for the
// symptom. Its answers: hide this copy (open while films wait), test another
// film in a new batch, and on the new test's failure, don't offer.
func TestSomethingWrongEndsOnlyTheKindAndAsksWhatNow(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	q := r.question(rec.ID)
	d := r.answer(q.ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: SymptomWrongColours})
	if d.Resolution != ResolutionSomethingWrong {
		t.Fatalf("answer: %+v", d)
	}
	p, _ = r.svc.Get(p.ID)
	if !p.Open() || item(p, "b").State != ItemHeld || item(p, "h").State != string(fixqueue.StateQueued) ||
		r.recOf(p, "a").CanaryStatus() != fixqueue.CanaryFailed {
		t.Fatalf("after something wrong: %+v", p)
	}
	if len(r.open(KindRegression, p.ID, "")) != 0 {
		t.Fatal("a regression decision opened for a test of a kind")
	}
	ws := r.open(KindWrong, p.ID, rec.ID)
	if len(ws) != 1 {
		t.Fatalf("wrong decisions: %+v", ws)
	}
	w := ws[0]
	if w.Symptom != SymptomWrongColours || w.SymptomWords != "wrong colours" || w.Held != 2 || w.Copies != 1 ||
		w.CopyBytes != 10 || w.DeviceID != "dev1" || w.Recipe != string(fix.RecipeP7ToP81) ||
		!strings.Contains(w.Note, "wrong colours") || w.Advice[len(w.Advice)-2] != "Another recipe for this kind of fix: none in this version." {
		t.Fatalf("wrong: %+v", w)
	}

	// Hide this copy: undone, the decision stays open while films wait.
	w = r.answer(w.ID, Answer{Resolution: ResolutionHideCopy})
	if w.State != store.DecisionOpen || w.Answered != ResolutionHideCopy || !strings.Contains(w.AnswerWords, "Hid 1 copy; about 0.0 GB stay on disk, hidden, ") ||
		!strings.Contains(w.AnswerWords, "until a retention purge deletes them") || !strings.Contains(w.AnswerWords, "automatic purge") || r.recOf(p, "a").State != fixqueue.StateUndone {
		t.Fatalf("hide copy: %+v", w)
	}
	p, _ = r.svc.Get(p.ID)
	if !p.Open() || item(p, "b").State != ItemHeld {
		t.Fatalf("an undone failed test ended its kind: %+v", p.Items)
	}

	// Test another: the smallest held film becomes the test, in a new batch.
	if d := r.answer(w.ID, Answer{Resolution: ResolutionTestAnother}); d.State != store.DecisionResolved {
		t.Fatalf("test another: %+v", d)
	}
	p, _ = r.svc.Get(p.ID)
	b := item(p, "b")
	if !b.Test || b.State != string(fixqueue.StateQueued) || r.recOf(p, "b").Batch != p7Batch+"-2" || item(p, "c").State != ItemHeld {
		t.Fatalf("the new test: %+v %+v", b, r.recOf(p, "b"))
	}
	// Swapping the new test is still possible before it starts.
	if _, err := r.svc.SwapTest(p.ID, "c", owner); err != nil {
		t.Fatalf("swap after test another: %v", err)
	}
	p, _ = r.svc.Get(p.ID)
	rec2 := r.publish(p, "c")
	r.answer(r.question(rec2.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: SymptomNoPicture})
	w2 := r.open(KindWrong, p.ID, rec2.ID)
	if len(w2) != 1 || w2[0].Held != 1 {
		t.Fatalf("the second wrong: %+v", w2)
	}
	// Don't offer: remembered as not working, the held film refused.
	r.answer(w2[0].ID, Answer{Resolution: ResolutionDontOffer})
	if st := r.status("dev1", fix.RecipeP7ToP81); st.State != KindDoesNotWork || st.Record.How != HowDontOffer {
		t.Fatalf("memory: %+v", st)
	}
	p, _ = r.svc.Get(p.ID)
	if it := item(p, "b"); it.State != string(fixqueue.StateRefused) || !strings.Contains(it.Reason, "does not work on this device") {
		t.Fatalf("held film after don't offer: %+v", it)
	}
}

// Something was wrong on a later copy (the Library's button): the kind holds
// on that device in every open plan — a queued film is cancelled back to
// held — a confirmed memory leaves confirmed, other kinds go on. Dismiss
// then fixes none of the held films. Only the owner reports.
func TestAProblemWithALaterCopyHoldsTheKindAndDemotesTheMemory(t *testing.T) {
	r := testRig(t)
	if _, err := r.svc.SetKind(owner, KindChange{DeviceID: "dev1", Recipe: fix.RecipeP7ToP81, State: KindConfirmed, How: HowSeenDirect}); err != nil {
		t.Fatal(err)
	}
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("c", 30, fixqueue.RemedyP7MELToP81)
	r.fileAs("h", 10, fixqueue.RemedyHDR10PlusToHDR10)
	one := r.proposeAs(ModeTestFirst, owner, "a", "b")
	two := r.proposeAs(ModeTestFirst, owner, "c", "h")
	rec := r.publish(one, "a")
	if _, err := r.svc.ReportProblem(rec.ID, SymptomStutter, agent); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("an agent reported: %v", err)
	}
	if _, err := r.svc.ReportProblem(rec.ID, "", owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("no symptom: %v", err)
	}
	if _, err := r.svc.ReportProblem(r.recOf(one, "b").ID, SymptomStutter, owner); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("a queued fix reported: %v", err)
	}
	w, err := r.svc.ReportProblem(rec.ID, SymptomStutter, owner)
	if err != nil {
		t.Fatal(err)
	}
	if w.Kind != KindWrong || w.Held != 2 || w.Copies != 1 || w.Symptom != SymptomStutter || w.FixID != rec.ID {
		t.Fatalf("wrong: %+v", w)
	}
	one, _ = r.svc.Get(one.ID)
	two, _ = r.svc.Get(two.ID)
	if it := item(one, "b"); it.State != ItemHeld || it.FixID != "" {
		t.Fatalf("plan one's queued film: %+v", it)
	}
	if it := item(two, "c"); it.State != ItemHeld {
		t.Fatalf("plan two's queued film: %+v", it)
	}
	if it := item(two, "h"); it.State != string(fixqueue.StateQueued) {
		t.Fatalf("the other kind stopped: %+v", it)
	}
	if !one.Open() || !two.Open() || !one.ExpiresAt.IsZero() {
		t.Fatalf("plans: %+v %+v", one, two)
	}
	st := r.status("dev1", fix.RecipeP7ToP81)
	if st.State != KindNotTested || st.Record.How != HowProblem {
		t.Fatalf("memory: %+v %+v", st, st.Record)
	}
	// Dismiss: the held films are not fixed; the plans can end.
	r.answer(w.ID, Answer{Resolution: ResolutionDismiss})
	one, _ = r.svc.Get(one.ID)
	if it := item(one, "b"); it.State != string(fixqueue.StateCancelled) || !strings.Contains(it.Reason, "a problem was reported") {
		t.Fatalf("after dismiss: %+v", it)
	}
	if one.State != StateCancelled && one.State != StateDone {
		t.Fatalf("plan one: %s", one.State)
	}
	// Hide every copy of the kind: no film waits, so the decision closes.
	r2 := testRig(t)
	r2.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	q := r2.proposeAs(ModeUntested, owner, "a")
	recA := r2.publish(q, "a")
	w, err = r2.svc.ReportProblem(recA.ID, SymptomNoSound, owner)
	if err != nil {
		t.Fatal(err)
	}
	if d := r2.answer(w.ID, Answer{Resolution: ResolutionHideKind}); d.State != store.DecisionResolved ||
		!strings.Contains(d.AnswerWords, "Hid 1 copy") || r2.recOf(q, "a").State != fixqueue.StateUndone {
		t.Fatalf("hide kind: %+v", d)
	}
}

// "I didn't watch": the test keeps waiting, with one reminder on the day
// picked (three days on by default). Release "later" keeps the release open.
func TestDidntWatchAndLaterKeepWaiting(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	q := r.question(rec.ID)
	d := r.answer(q.ID, Answer{Resolution: ResolutionDidntWatch})
	if d.State != store.DecisionOpen || d.Answered != ResolutionDidntWatch || !d.Seen.RemindAt.Equal(r.clock().Add(RemindAfter)) {
		t.Fatalf("didn't watch: %+v %+v", d, d.Seen)
	}
	day := r.clock().Add(5 * 24 * time.Hour)
	if d = r.answer(q.ID, Answer{Resolution: ResolutionDidntWatch, RemindOn: day}); !d.Seen.RemindAt.Equal(day) ||
		!strings.Contains(d.AnswerWords, day.Format("2 January 2006")) {
		t.Fatalf("a picked day: %+v", d.Seen)
	}
	r.seenDirect(rec)
	r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	rel := r.open(KindRelease, p.ID, "")[0]
	if d := r.answer(rel.ID, Answer{Resolution: ResolutionLater}); d.State != store.DecisionOpen || d.Answered != ResolutionLater {
		t.Fatalf("later: %+v", d)
	}
	r.advanceClock(30 * 24 * time.Hour)
	if p, _ = r.svc.Get(p.ID); !p.Open() || item(p, "b").State != ItemHeld || len(r.open(KindRelease, p.ID, "")) != 1 {
		t.Fatalf("a release waiting a month: %+v", p)
	}
}

// A release approves a lossy held film only with its own yes; without it,
// the film waits under the plan's lossy decision. A cancelled plan closes its
// release.
func TestAReleaseNeedsALossyFilmsOwnYes(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	r.fileAs("f", 30, fixqueue.RemedyP7FELToP81)
	r.fileAs("g", 40, fixqueue.RemedyP7FELToP81)
	p := r.proposeAs("", agent, "a", "b", "f", "g")
	if !item(p, "a").Test { // a tie of remedies: the lossless one is typical
		t.Fatalf("setup: %+v", p.Items)
	}
	rec := r.publish(p, "a")
	r.seenDirect(rec)
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionPlayedRight})
	rel := r.open(KindRelease, p.ID, "")
	if len(rel) != 1 || rel[0].Remainder.Lossy != 2 {
		t.Fatalf("release: %+v", rel)
	}
	r.answer(rel[0].ID, Answer{Resolution: ResolutionNowWhenIdle, LossyYes: []string{"f"}})
	p, _ = r.svc.Get(p.ID)
	if f := item(p, "f"); f.State != string(fixqueue.StateQueued) || f.Approval == nil || !r.recOf(p, "f").OutsideWindow {
		t.Fatalf("the lossy film with its yes: %+v", f)
	}
	if g := item(p, "g"); g.State != ItemPending || len(r.open(KindLossy, p.ID, "")) != 1 {
		t.Fatalf("the lossy film without its yes: %+v", g)
	}
	if len(r.open(KindRelease, p.ID, "")) != 0 {
		t.Fatal("the release stayed open")
	}
}

// The advice table: every symptom has steps whose first names no format;
// "another recipe" says none exists in this version; the original still
// plays.
func TestAdviceBySymptom(t *testing.T) {
	formats := []string{"Dolby", "HDR", "profile", "HEVC", "DTS", "Atmos"}
	for _, s := range append(append([]string{}, Symptoms...), "") {
		a := Advice(s, fix.RecipeP7ToP81, diagnose.PlayerSettings{})
		if len(a) < 3 {
			t.Fatalf("%q: %v", s, a)
		}
		first := a[0]
		if i := strings.Index(first, ". "); i > 0 {
			first = first[:i]
		}
		for _, f := range formats {
			if strings.Contains(first, f) {
				t.Fatalf("%q's first sentence names a format: %s", s, a[0])
			}
		}
		if !strings.Contains(strings.Join(a, "\n"), "none in this version") || !strings.Contains(a[len(a)-1], "original") {
			t.Fatalf("%q: %v", s, a)
		}
		if SymptomWords(s) == "" {
			t.Fatalf("%q has no words", s)
		}
	}
	if ValidSymptom("") || !ValidSymptom(SymptomCantFindCopy) {
		t.Fatal("ValidSymptom")
	}
}

// A device chosen by its TV profile has no player bound. The copy seen playing
// directly on the profile's app backs the answer, and the answer binds that
// player, so the device's memory of the kind counts from then on.
func TestAnAnswerOnADeviceWithNoPlayerBindsTheOneSeen(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	clients := []string{}
	r.svc.cfg.BoundClients = func(string) ([]string, error) { return clients, nil }
	hears := true
	r.svc.cfg.Hears = func(string) (func(string) bool, error) {
		return func(id string) bool { return hears && id == "box-app" }, nil
	}
	var bound []string
	fail := errors.New("store")
	r.svc.cfg.BindSeen = func(dev, player string) error {
		if fail != nil {
			return fail
		}
		bound = append(bound, dev+"/"+player)
		clients = []string{"App"}
		return nil
	}
	r.seenDirect(rec)
	// While the player cannot be bound nothing passes.
	if _, err := r.svc.ResolveWith(r.question(rec.ID).ID, Answer{Resolution: ResolutionPlayedRight}, owner); !errors.Is(err, fail) || r.recOf(p, "a").CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("passed with no player bound: %v", err)
	}
	fail = nil
	// The player went to another device since: its sighting backs nothing here.
	hears = false
	if q := r.question(rec.ID); q.Seen.Direct != nil || len(q.Seen.Unbound) != 1 {
		t.Fatalf("still counted: %+v", q.Seen)
	}
	hears = true
	d := r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionPlayedRight})
	if d.State != store.DecisionResolved || r.recOf(p, "a").CanaryStatus() != fixqueue.CanaryPassed {
		t.Fatalf("not confirmed: %+v", d)
	}
	if len(bound) != 1 || bound[0] != "dev1/box-app" {
		t.Fatalf("bound %v", bound)
	}
	if st := r.status("dev1", fix.RecipeP7ToP81); st.State != KindConfirmed {
		t.Fatalf("memory: %+v", st)
	}
}

// Seen on another device only: the answer does not count, and says where.
func TestPlayedRightNamesTheOtherDevice(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	r.svc.TestSeen(rec, SeenElsewhere, Sighting{PlayerID: "x", Player: "Box B", Client: "App", At: r.clock()})
	q := r.question(rec.ID)
	if q.Seen == nil || q.Seen.Summary != SeenNothing || !q.Seen.PromptedAt.IsZero() {
		t.Fatalf("a play elsewhere counted: %+v", q.Seen)
	}
	r.svc.updateSeen(rec.ID, func(s *Seen) bool { s.Device = "Living room TV"; return true })
	d := r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	if d.State != store.DecisionOpen || d.UnconfirmedReason != UnconfirmedNotSeen ||
		d.UnconfirmedWords != "It played on Box B, not on Living room TV. Play it there, then answer." {
		t.Fatalf("%+v", d)
	}
	if r.recOf(p, "a").CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatal("the test passed")
	}
}

// Another player of the same app does not stand in for the one that counts, and
// a "played right" on it is refused.
func TestAnotherPlayerOfTheAppDoesNotPass(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	r.svc.cfg.BoundClients = func(string) ([]string, error) { return []string{"App"}, nil }
	r.seenDirect(rec)
	r.svc.cfg.Hears = func(string) (func(string) bool, error) { return func(id string) bool { return id == "other" }, nil }
	d := r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionPlayedRight})
	if d.State != store.DecisionOpen || d.UnconfirmedReason != UnconfirmedNotSeen || r.recOf(p, "a").CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("%+v", d)
	}
}

// Under a standing yes the films behind a passed test follow with no second
// question; without it, or while fixes may not start, a person is asked.
func TestAStandingYesReleasesTheRest(t *testing.T) {
	for _, c := range []struct {
		name  string
		yes   bool
		gate  error
		asked int
	}{{"yes", true, nil, 0}, {"no yes", false, nil, 1}, {"gate shut", true, errors.New("untested server"), 1}} {
		t.Run(c.name, func(t *testing.T) {
			r, p, rec := twoKindPlan(t)
			r.svc.cfg.BoundClients = func(string) ([]string, error) { return []string{"App"}, nil }
			r.svc.cfg.YesStands = func(dev string, largest int64) bool {
				return c.yes && dev == p.DeviceID && largest == item(p, "c").Size
			}
			r.svc.cfg.ApproveGate = func() error { return c.gate }
			r.seenDirect(rec)
			r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionPlayedRight})
			if n := len(r.open(KindRelease, p.ID, "")); n != c.asked {
				t.Fatalf("%d questions, want %d", n, c.asked)
			}
			p, err := r.svc.Get(p.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"b", "c"} {
				if held := item(p, id).State == ItemHeld; held != (c.asked == 1) {
					t.Errorf("%s is %s", id, item(p, id).State)
				}
			}
			if len(p.NowBatches) != 0 {
				t.Error("released outside the fix hours")
			}
		})
	}
}
