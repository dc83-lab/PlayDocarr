package plans

import (
	"context"
	"errors"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

func (r *rig) consentCard(by Actor, commit func() error, tests []string, ids ...string) (Plan, error) {
	p, _, err := r.svc.Propose(context.Background(), ProposeRequest{
		BuildRequest: BuildRequest{Device: "dev1", ReportID: "rep1", SourceIDs: ids}, Mode: ModeTestFirst, TestWhen: WhenNow,
		By: by, Tests: tests, Commit: commit})
	return p, err
}

// The plan of an accepted consent card queues the named films and holds the
// rest of their kinds; a refused or unrecorded one leaves nothing queued.
func TestConsentCardPlanIsAllOrNothing(t *testing.T) {
	queued := func(r *rig) (n int) {
		recs, _ := r.fixes.Records()
		for _, x := range recs {
			if x.State != fixqueue.StateCancelled {
				n++
			}
		}
		return n
	}
	add := func(r *rig) {
		r.file("a", 10, false)
		r.file("b", 20, false)
		r.file("lossy", 5, true)
		r.fileAs("h", 7, fixqueue.RemedyHDR10PlusToHDR10)
	}
	r := newRig(t)
	add(r)
	r.ws.LosslessConsent.Granted = false // the card gives it
	told := 0
	p, err := r.consentCard(owner, func() error {
		told++
		if queued(r) != 1 {
			t.Errorf("recorded with %d queued", queued(r))
		}
		return nil
	}, []string{"b"}, "a", "b", "h")
	if err != nil || told != 1 || len(p.Items) != 2 || !item(p, "b").Test || item(p, "a").State != ItemHeld || queued(r) != 1 {
		t.Fatalf("%v, told %d, queued %d: %+v", err, told, queued(r), p.Items)
	}

	for name, tc := range map[string]struct {
		by     Actor
		tests  []string
		ids    []string
		commit error
		code   string
		change bool
	}{
		"not recorded":    {owner, []string{"a"}, []string{"a", "b"}, errors.New("disk full"), "", false},
		"loss":            {owner, []string{"lossy"}, []string{"lossy"}, nil, RefuseTestNeedsApproval, false},
		"not offered":     {owner, []string{"gone"}, []string{"a", "gone"}, nil, RefuseTestNotEligible, false},
		"changed on disk": {owner, []string{"a"}, []string{"a"}, nil, RefuseTestNotEligible, true},
		"an agent":        {agent, []string{"a"}, []string{"a"}, nil, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			add(r)
			if tc.change {
				r.fixes.sources["/media/a.mkv"] = source{11, mod0}
			}
			_, err := r.consentCard(tc.by, func() error { return tc.commit }, tc.tests, tc.ids...)
			var te *TestRefusedError
			if err == nil || errors.As(err, &te) != (tc.code != "") || te != nil && te.Code != tc.code {
				t.Errorf("got %v, want %s", err, tc.code)
			}
			if queued(r) != 0 {
				t.Errorf("%d stay queued", queued(r))
			}
			if tc.commit != nil {
				if _, err := r.consentCard(owner, func() error { return nil }, []string{"a"}, "a", "b"); err != nil {
					t.Errorf("again: %v", err)
				}
			}
		})
	}
}
