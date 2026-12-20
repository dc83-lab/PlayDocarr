package plans

import (
	"context"
	"reflect"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

var (
	keepRoute = diagnose.Route{Class: diagnose.RouteKeep, Words: diagnose.WordsKeep}
	p7Route   = diagnose.Route{Class: diagnose.RouteNeedsAnalysis, Action: "dv_p7_to_p81", Finding: diagnose.FindingDVProfile7,
		Words: "profile 7 words"}
	adviceRoute = diagnose.Route{Class: diagnose.RouteAdvice, Finding: "audio_default_track", Words: "pick another track"}
)

func TestAlternativeTo(t *testing.T) {
	cases := []struct {
		name string
		c    diagnose.Choice
		want *diagnose.Route
	}{
		{"the fix is recommended: its alternative", diagnose.Choice{Recommended: p7Route, Alternative: &keepRoute}, &keepRoute},
		// Advice rests on another finding: another problem, never the alternative to this fix.
		{"advice is recommended: none", diagnose.Choice{Recommended: adviceRoute, Alternative: &keepRoute}, nil},
		{"a fix with no alternative", diagnose.Choice{Recommended: p7Route}, nil},
		{"plays directly", diagnose.Choice{Recommended: diagnose.Route{Class: diagnose.RouteNone}}, nil},
		{"no choice at all", diagnose.Choice{}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := alternativeTo(c.c)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("alternativeTo = %+v, want %+v", got, c.want)
			}
			if c.c.Recommended.Class == diagnose.RouteAdvice && alsoAfter(diagnose.Choice{Recommended: adviceRoute,
				Alternative: &keepRoute, Also: []string{diagnose.FindingDVProfile7}}) != nil {
				t.Fatal("a choice about another route lent its also to the fix")
			}
			if got != nil && (got == c.c.Alternative || got == &c.c.Recommended) {
				t.Fatal("the item shares the candidate's route instead of a copy")
			}
		})
	}
}

// The alternative and the findings left over describe an item; they are not
// what its fix does, so the item hash (and the plan hash an approval names)
// is the same with and without them.
func TestItemHashLeavesOutTheAlternative(t *testing.T) {
	it := Item{SourceID: "a", Remedy: "dv_p7_mel_to_p81", AnalysedSize: 10, AnalysedModTime: mod0}
	with := it
	with.Alternative, with.Also = &keepRoute, []string{"audio_codec"}
	if ItemHash(it) != ItemHash(with) {
		t.Fatal("the alternative changed the item hash")
	}
}

func TestProposedItemsCarryTheAlternative(t *testing.T) {
	r := newRig(t)
	r.ws.LosslessConsent.Granted = false
	r.file("a", 10, false)
	r.file("b", 20, false)
	r.file("c", 30, false)
	ca := r.cands["a"]
	ca.Choice = diagnose.Choice{Recommended: p7Route, Alternative: &keepRoute, Also: []string{"audio_codec"}}
	r.cands["a"] = ca
	// The server's choice with the fix taken (diagnose.ChooseFix): the advice
	// is another problem, under also, never the item's alternative.
	cb := r.cands["b"]
	cb.Choice = diagnose.Choice{Recommended: p7Route, Alternative: &keepRoute, Also: []string{adviceRoute.Finding}}
	r.cands["b"] = cb

	for _, dry := range []bool{true, false} {
		p, _, err := r.svc.Propose(context.Background(), ProposeRequest{
			BuildRequest: BuildRequest{Device: "dev1", SourceIDs: []string{"a", "b", "c"}}, By: owner, DryRun: dry})
		if err != nil {
			t.Fatal(err)
		}
		a, b, c := item(p, "a"), item(p, "b"), item(p, "c")
		if a.Alternative == nil || *a.Alternative != keepRoute || !reflect.DeepEqual(a.Also, []string{"audio_codec"}) {
			t.Fatalf("dry %v: a: %+v %v", dry, a.Alternative, a.Also)
		}
		if b.Alternative == nil || *b.Alternative != keepRoute || !reflect.DeepEqual(b.Also, []string{adviceRoute.Finding}) {
			t.Fatalf("dry %v: b: %+v %v", dry, b.Alternative, b.Also)
		}
		if c.Alternative != nil || c.Also != nil {
			t.Fatalf("dry %v: c has no choice yet carries %+v %v", dry, c.Alternative, c.Also)
		}
		plain := a
		plain.Alternative, plain.Also = nil, nil
		if a.ItemHash != ItemHash(plain) {
			t.Fatalf("dry %v: the item hash depends on the alternative", dry)
		}
		if !dry {
			got, err := r.svc.Get(p.ID)
			if err != nil {
				t.Fatal(err)
			}
			if x := item(got, "a"); x.Alternative == nil || *x.Alternative != keepRoute {
				t.Fatalf("stored plan lost the alternative: %+v", x)
			}
		}
	}
}

// Run by plan id: approving the same plan id with the same hash twice queues
// each item's fix once; the second answer is the plan unchanged.
func TestApprovingTheSamePlanTwiceQueuesEachFixOnce(t *testing.T) {
	r := newRig(t)
	r.ws.LosslessConsent.Granted = false // the owner approves
	r.file("a", 10, false)
	r.file("b", 20, false)
	p := r.propose("a", "b")
	first, err := r.svc.Approve(p.ID, p.PlanHash, false, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.svc.Approve(p.ID, p.PlanHash, false, owner, "")
	if err != nil {
		t.Fatalf("the second approval with the same hash: %v", err)
	}
	recs, _ := r.fixes.Records()
	per := map[string]int{}
	for _, rec := range recs {
		per[rec.SourceID]++
	}
	if len(recs) != 2 || per["a"] != 1 || per["b"] != 1 {
		t.Fatalf("fixes queued: %+v", recs)
	}
	if second.PlanHash != first.PlanHash || second.State != first.State {
		t.Fatalf("the second approval changed the plan: %+v → %+v", first, second)
	}
	for _, src := range []string{"a", "b"} {
		if f, s := item(first, src), item(second, src); f.FixID == "" || f.FixID != s.FixID || f.State != s.State ||
			!f.ApprovedAt.Equal(s.ApprovedAt) {
			t.Fatalf("%s: first %+v second %+v", src, f, s)
		}
	}
}
