package plans

import (
	"errors"
	"testing"
)

// While the gate refuses (the media server runs an untested version), no
// approval route approves anything — the plan route, the lossy route and a
// decision answered approve — and each gives the gate's own error.
func TestTheApproveGateRefusesEveryApprovalBeforeAnythingChanges(t *testing.T) {
	r := newRig(t)
	r.ws.LosslessConsent.Granted = false // the owner approves the lossless part
	r.ws.AgentMayApproveLossy = true
	r.file("a", 10, false)
	r.file("f", 30, true)
	p := r.propose("a", "f")
	refusal := errors.New("Jellyfin 12.5.0 has not been tested with this release")
	r.svc.cfg.ApproveGate = func() error { return refusal }

	if _, err := r.svc.Approve(p.ID, p.PlanHash, false, owner, ""); !errors.Is(err, refusal) {
		t.Fatalf("approve: %v", err)
	}
	if _, err := r.svc.ApproveLossy(p.ID, p.PlanHash, agent, ""); !errors.Is(err, refusal) {
		t.Fatalf("approve lossy: %v", err)
	}
	ds := r.open(KindPlan, p.ID, "")
	if len(ds) != 1 {
		t.Fatalf("plan decision: %+v", ds)
	}
	if _, err := r.svc.Resolve(ds[0].ID, ResolutionApprove, "", owner, ""); !errors.Is(err, refusal) {
		t.Fatalf("decision approve: %v", err)
	}
	got, _ := r.svc.Get(p.ID)
	if item(got, "a").State != ItemPending || item(got, "f").State != ItemPending {
		t.Fatalf("approved under the gate: %+v", got.Items)
	}
	if recs, _ := r.fixes.Records(); len(recs) != 0 {
		t.Fatalf("queued under the gate: %+v", recs)
	}
	if len(r.open(KindPlan, p.ID, "")) != 1 || len(r.open(KindLossy, p.ID, "")) != 1 {
		t.Fatal("a refused approval closed its decision")
	}

	r.svc.cfg.ApproveGate = func() error { return nil }
	if got, err := r.svc.Approve(p.ID, got.PlanHash, false, owner, ""); err != nil || item(got, "a").State != "queued" {
		t.Fatalf("approve once the gate allows: %v %+v", err, got.Items)
	}
}
