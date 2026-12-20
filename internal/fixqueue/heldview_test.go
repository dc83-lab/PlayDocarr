package fixqueue

import (
	"slices"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/purge"
)

func heldCheck(t *testing.T, c purge.Candidate, rule string) purge.HeldCheck {
	t.Helper()
	if c.Held == nil {
		t.Fatalf("no rules on %+v", c)
	}
	for _, k := range c.Held.Checks {
		if k.Rule == rule {
			return k
		}
	}
	t.Fatalf("no rule %s in %+v", rule, c.Held.Checks)
	return purge.HeldCheck{}
}

// The list a person reads carries every rule of a held original and its open
// complaints under the ids a dismissal takes; once dismissed, that rule
// passes and its action is gone.
func TestPurgePlanExplainsAHeldOriginal(t *testing.T) {
	r, j, _ := purgeRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "v1", nil)
	rec, err := r.w.AddComplaint(rec.ID, Complaint{From: ComplaintFromReport, DeviceID: "d1", Symptom: "stutter"})
	if err != nil {
		t.Fatal(err)
	}

	c := heldItem(t, r.w, held)
	if k := heldCheck(t, c, purge.RuleComplaint); k.OK || len(c.Held.Complaints) != 1 || c.Held.Complaints[0].ID != rec.Complaints[0].ID {
		t.Fatalf("the complaint: %+v %+v", k, c.Held.Complaints)
	}
	if k := heldCheck(t, c, purge.RuleOwnSighting); k.OK {
		t.Errorf("a later rule is not told: %+v", k)
	}
	if !slices.Contains(c.Held.Actions, purge.ActDismissComplaint) || !slices.Contains(c.Held.Actions, purge.ActPlayCopy) {
		t.Errorf("actions %v", c.Held.Actions)
	}

	if _, err := r.w.DismissComplaint(rec.ID, c.Held.Complaints[0].ID, "owner", ""); err != nil {
		t.Fatal(err)
	}
	c = heldItem(t, r.w, held)
	if k := heldCheck(t, c, purge.RuleComplaint); !k.OK || len(c.Held.Complaints) != 0 || slices.Contains(c.Held.Actions, purge.ActDismissComplaint) {
		t.Errorf("after the dismissal: %+v %+v", k, c.Held)
	}
}

// An unanswered "something was wrong" about the kind, or a regression
// question, is told too while the switch keeps every held original: the list
// never says such an original would be eligible.
func TestPurgePlanTellsAnOpenQuestionOfAHeldOriginal(t *testing.T) {
	r, j, _ := purgeRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "v2", nil)
	r.w.cfg.KindsConfirmed = func(Record) (bool, string) { return true, "" }
	r.w.cfg.CopySeenDirect = func([]Record) (map[string]bool, error) { return map[string]bool{rec.ID: true}, nil }
	p := withProblems(r)
	if c := heldItem(t, r.w, held); c.Reason != purge.HeldPurgeOff || !heldCheck(t, c, purge.RuleComplaint).OK {
		t.Fatalf("nothing open: %+v", c)
	}
	p.set(rec.ID)
	c := heldItem(t, r.w, held)
	if k := heldCheck(t, c, purge.RuleComplaint); k.OK || !strings.Contains(k.Why, ProblemOpenReason) {
		t.Errorf("the open question: %+v", k)
	}
	if c.State != purge.Kept || c.Reason != ProblemOpenReason {
		t.Errorf("the reason: %+v", c)
	}
}
