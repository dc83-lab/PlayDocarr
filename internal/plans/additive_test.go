package plans

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// A release counts the held films apart: the lossy ones, which need their own
// yes, and those whose fix adds an audio track, which do not.
func TestARemainderCountsAddedTracksApart(t *testing.T) {
	r := testRig(t)
	recipe := string(fix.RecipeAddEAC3)
	p := Plan{Items: []Item{
		{SourceID: "a", Recipe: recipe, State: ItemHeld, ActionClass: ClassAdditive, Size: 10},
		{SourceID: "b", Recipe: recipe, State: ItemHeld, ActionClass: ClassAdditive, Size: 20},
		{SourceID: "c", Recipe: recipe, State: ItemHeld, ActionClass: ClassLossless, Size: 30},
		{SourceID: "d", Recipe: recipe, State: ItemPending, ActionClass: ClassAdditive, Size: 40},
	}}
	if rem := r.svc.remainder(p, recipe); rem.Films != 3 || rem.Additive != 2 || rem.Lossy != 0 || rem.Bytes != 60 {
		t.Fatalf("remainder: %+v", rem)
	}
	if p.Items[0].NeedsApproval() || p.Items[2].NeedsApproval() || !(Item{ActionClass: ClassLossy}).NeedsApproval() {
		t.Fatal("NeedsApproval")
	}
}

const addsWords = "an E-AC-3 5.1 track at 640 kb/s made from the DTS track"

// audio adds a file the report offers the added audio track for.
func (r *rig) audio(id string, size int64) {
	r.file(id, size, false)
	c := r.cands[id]
	c.Target.Remedy, c.Adds = fixqueue.RemedyAddEAC3Track, addsWords
	r.cands[id] = c
}

// An added track in an approved library goes as a lossless fix goes: approved
// by the standing rules and queued with no approval of its own, beside a
// lossy film that still waits for its yes. Without the consent it waits under
// the plan's one decision, which the plain approval (or the lossless-only
// one) answers.
func TestAnAddedTrackIsApprovedLikeALosslessFix(t *testing.T) {
	r := newRig(t)
	r.audio("a", 10)
	r.file("l", 10, true)
	p := r.propose("a", "l")
	if a := item(p, "a"); a.State != string(fixqueue.StateQueued) || a.ApprovedBy != RoleServer || a.Approval != nil || a.Adds != addsWords {
		t.Fatalf("added track %+v", a)
	}
	if l := item(p, "l"); l.State != ItemPending {
		t.Fatalf("the lossy film %+v", l)
	}
	if ds := r.open(KindLossy, p.ID, ""); len(ds) != 1 || strings.Contains(ds[0].Note, "audio") || len(r.open(KindPlan, p.ID, "")) != 0 {
		t.Fatalf("decisions %+v", ds)
	}

	for _, losslessOnly := range []bool{false, true} {
		r := newRig(t)
		r.ws.LosslessConsent.Granted = false
		r.audio("a", 10)
		p := r.propose("a")
		ds := r.open(KindPlan, p.ID, "")
		if item(p, "a").State != ItemPending || len(ds) != 1 || ds[0].Note != "Approve 1 fix that adds a compatible audio track of this plan?" ||
			len(r.open(KindLossy, p.ID, "")) != 0 {
			t.Fatalf("without consent: %+v %+v", p.Items, ds)
		}
		p, err := r.svc.Approve(p.ID, p.PlanHash, losslessOnly, owner, "")
		if err != nil || item(p, "a").State != string(fixqueue.StateQueued) || item(p, "a").Approval != nil {
			t.Fatalf("approved (lossless only %v): %+v %v", losslessOnly, p.Items, err)
		}
	}
}

// A release of a kind lets its added tracks go with the one click.
func TestAReleaseNeedsNoYesForAnAddedTrack(t *testing.T) {
	r := newRig(t)
	r.audio("a", 10)
	r.audio("b", 20)
	p, _, err := r.svc.Propose(context.Background(), ProposeRequest{Mode: ModeTestFirst, By: owner,
		BuildRequest: BuildRequest{Device: "dev1", SourceIDs: []string{"a", "b"}}})
	if err != nil || !item(p, "a").Test || item(p, "b").State != ItemHeld {
		t.Fatalf("%+v %v", p.Items, err)
	}
	r.fixes.set(item(p, "a").FixID, func(rec *fixqueue.Record) {
		rec.State, rec.Canary, rec.CanaryState = fixqueue.StateDone, true, fixqueue.CanaryWaiting
	})
	p, err = r.svc.ReleaseUntested(p.ID, string(fix.RecipeAddEAC3), Answer{}, owner)
	if err != nil || item(p, "b").State != string(fixqueue.StateQueued) || len(r.open(KindLossy, p.ID, "")) != 0 {
		t.Fatalf("%+v %v", p.Items, err)
	}
}

// legacy stores what an older build left: the plan's added tracks wait, under
// an open lossy decision that asks for a yes per file.
func (r *rig) legacy(p Plan, ids ...string) {
	r.t.Helper()
	for i := range p.Items {
		for _, id := range ids {
			if p.Items[i].SourceID == id {
				p.Items[i].State, p.Items[i].FixID, p.Items[i].ApprovedBy = ItemPending, "", ""
			}
		}
	}
	p.State = StateProposed
	row, err := toRow(p)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.db.UpdatePlan(p.ID, func(store.PlanRow) (store.PlanRow, error) { return row, nil }); err != nil {
		r.t.Fatal(err)
	}
	r.fixes.mu.Lock()
	r.fixes.recs = nil
	r.fixes.mu.Unlock()
	r.svc.closeDecisions(KindLossy, p.ID, "", ResolutionClosed, server, "test")
	body, _ := json.Marshal(decisionBody{Note: "Approve 1 fix that adds a newly encoded compatible audio track of this plan?", AddsTrack: true})
	if _, _, err := r.db.OpenDecision(store.DecisionRow{Kind: KindLossy, PlanID: p.ID, CreatedAt: r.clock(), Body: body}); err != nil {
		r.t.Fatal(err)
	}
}

// After the upgrade an added track that waited for the yes of its file runs
// by itself, its library being approved, whether or not anybody opens the
// plan, and the old question is closed.
func TestAnOldPerFileQuestionGoesAwayInAnApprovedLibrary(t *testing.T) {
	r := newRig(t)
	r.audio("a", 10)
	p := r.propose("a")
	r.legacy(p, "a")
	r.svc.AdmitAddedTracks()
	recs, _ := r.fixes.Records()
	if len(recs) != 1 || recs[0].SourceID != "a" || recs[0].Approval != nil {
		t.Fatalf("queued %+v", recs)
	}
	if ds := r.open("", p.ID, ""); len(ds) != 0 {
		t.Fatalf("open decisions %+v", ds)
	}
}

// With a lossy film in the same old question, the added track runs and the
// lossy film is asked about afresh, alone.
func TestAnOldQuestionIsAskedAfreshForItsLossyFilms(t *testing.T) {
	r := newRig(t)
	r.audio("a", 10)
	r.file("l", 10, true)
	p := r.propose("a", "l")
	r.legacy(p, "a", "l")
	p, err := r.svc.Get(p.ID)
	if err != nil || item(p, "a").State != string(fixqueue.StateQueued) || item(p, "l").State != ItemPending {
		t.Fatalf("%+v %v", p.Items, err)
	}
	if ds := r.open(KindLossy, p.ID, ""); len(ds) != 1 || strings.Contains(ds[0].Note, "audio") || !strings.Contains(ds[0].Note, "1 lossy fix") {
		t.Fatalf("decisions %+v", ds)
	}
}

// Where the standing rules do not let the server approve it, the old question
// becomes the plan's own approval, never a yes per file.
func TestAnOldPerFileQuestionBecomesThePlansOwn(t *testing.T) {
	r := newRig(t)
	r.audio("a", 10)
	p := r.propose("a")
	r.legacy(p, "a")
	r.ws.LosslessConsent.Granted = false
	p, err := r.svc.Get(p.ID)
	if err != nil || item(p, "a").State != ItemPending || len(r.open(KindPlan, p.ID, "")) != 1 || len(r.open(KindLossy, p.ID, "")) != 0 {
		t.Fatalf("%+v %v", p.Items, err)
	}
	// It stays the person's to answer: the consent given later approves nothing by itself.
	r.ws.LosslessConsent.Granted = true
	if p, _ = r.svc.Get(p.ID); item(p, "a").State != ItemPending {
		t.Fatalf("%+v", p.Items)
	}
}

// An added track that waited when its library is not approved keeps waiting
// with the words that say where to approve it, under no decision; an approval
// of the plan does not touch it; it runs once the library is approved.
func TestAnAddedTrackRunsOnceItsLibraryIsApproved(t *testing.T) {
	r := newRig(t)
	r.audio("a", 10)
	p := r.propose("a")
	r.legacy(p, "a")
	r.fixes.audioNo = true
	r.svc.AdmitAddedTracks()
	p, err := r.svc.Get(p.ID)
	if err != nil || item(p, "a").State != ItemPending || p.Waiting == nil || p.Waiting.Reason != WaitLibrary ||
		!strings.Contains(p.Waiting.Detail, "Settings → Libraries") || len(r.open("", p.ID, "")) != 0 {
		t.Fatalf("not approved: %+v %+v %v", p.Items, p.Waiting, err)
	}
	if p, err = r.svc.Approve(p.ID, p.PlanHash, false, owner, ""); err != nil || item(p, "a").State != ItemPending {
		t.Fatalf("the plan approved: %+v %v", p.Items, err)
	}
	r.fixes.audioNo = false
	r.svc.AdmitAddedTracks()
	p, err = r.svc.Get(p.ID)
	if a := item(p, "a"); err != nil || a.State != string(fixqueue.StateQueued) || a.Reason != "" || p.Waiting != nil {
		t.Fatalf("library approved: %+v %+v %v", p.Items, p.Waiting, err)
	}
}

// A release in a library not approved for added tracks leaves the added
// track waiting for that approval, not queued into a refusal; once the
// library is approved it runs, the release being its approval.
func TestAReleasedAddedTrackWaitsForItsLibrary(t *testing.T) {
	r := newRig(t)
	r.audio("a", 10)
	r.audio("b", 20)
	p, _, err := r.svc.Propose(context.Background(), ProposeRequest{Mode: ModeTestFirst, By: owner,
		BuildRequest: BuildRequest{Device: "dev1", SourceIDs: []string{"a", "b"}}})
	if err != nil || !item(p, "a").Test || item(p, "b").State != ItemHeld {
		t.Fatalf("%+v %v", p.Items, err)
	}
	r.fixes.set(item(p, "a").FixID, func(rec *fixqueue.Record) {
		rec.State, rec.Canary, rec.CanaryState = fixqueue.StateDone, true, fixqueue.CanaryWaiting
	})
	r.fixes.audioNo = true
	p, err = r.svc.ReleaseUntested(p.ID, string(fix.RecipeAddEAC3), Answer{}, owner)
	if b := item(p, "b"); err != nil || b.State != ItemPending || !strings.Contains(b.Reason, "Settings → Libraries") {
		t.Fatalf("released into a refusal: %+v %v", p.Items, err)
	}
	r.fixes.audioNo = false
	r.svc.AdmitAddedTracks()
	if p, err = r.svc.Get(p.ID); err != nil || item(p, "b").State != string(fixqueue.StateQueued) {
		t.Fatalf("library approved: %+v %v", p.Items, err)
	}
}
