package server

import (
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/plans"
)

const addsSample = "an E-AC-3 5.1 track at 640 kb/s made from the DTS track, set as the default; the original track stays"

// audioPressPlans: p3 holds a lossless film and one whose fix adds an audio
// track; p4 a lossy film and one that adds a track.
func audioPressPlans() fakePlans {
	ps := pressPlan()
	ps["p3"] = plans.Plan{ID: "p3", State: plans.StateProposed, PlanHash: "hash-3", Items: []plans.Item{
		{SourceID: "s5", Title: "Film Five", ActionClass: plans.ClassLossless, State: plans.ItemPending, Size: 4e9},
		{SourceID: "s6", Title: "Film Six", ActionClass: plans.ClassAdditive, State: plans.ItemPending, Size: 3e9, Adds: addsSample},
	}}
	ps["p4"] = plans.Plan{ID: "p4", State: plans.StateProposed, PlanHash: "hash-4", Items: []plans.Item{
		{SourceID: "s7", Title: "Film Seven", ActionClass: plans.ClassLossy, State: plans.ItemPending, Size: 2e9, Loss: "the Dolby Vision layer"},
		{SourceID: "s8", Title: "Film Eight", ActionClass: plans.ClassAdditive, State: plans.ItemPending, Size: 1e9, Adds: addsSample},
	}}
	return ps
}

func labelsOf(bs []sentButton) string {
	labels := make([]string, len(bs))
	for i, b := range bs {
		labels[i] = b.Label
	}
	return strings.Join(labels, "|")
}

// A film whose fix adds an audio track needs no yes of its own: the plan's
// notice offers the whole plan, as for lossless fixes, and no button or list
// asks about the added track. A lossy film beside one still has its list,
// which names it alone.
func TestTelegramOffersNoButtonForAnAddedTrack(t *testing.T) {
	r, pp := pressRig(t, audioPressPlans())

	_, plan := r.notice(pp, "d-plan3", plans.KindPlan, "p3")
	if got := labelsOf(plan); got != "Approve the plan|Reject the plan" {
		t.Fatalf("the plan's buttons %q", got)
	}
	_, plan = r.notice(pp, "d-plan4", plans.KindPlan, "p4")
	if got := labelsOf(plan); got != "Approve the fixes that lose nothing|Reject the plan" {
		t.Fatalf("the buttons of a plan with a lossy film %q", got)
	}

	m, bs := r.notice(pp, "d-loss4", plans.KindLossy, "p4")
	if got := r.press(m, button(t, bs, "Show the loss").Data, buttonChat, buttonChat); got != replyLossBelow {
		t.Fatalf("answered %q", got)
	}
	eventuallyTrue(t, "the list", func() bool { return len(r.messages()) == 4 })
	list := r.messages()[3]
	text := list["text"].(string)
	if !strings.Contains(text, "What the lossy fixes lose (1, 2.0 GB in all)") || !strings.Contains(text, "Film Seven — the Dolby Vision layer — 2.0 GB") ||
		strings.Contains(text, "Film Eight") || strings.Contains(text, "audio") {
		t.Fatalf("list %q", text)
	}
	if l := r.keyboardOfMessage(list); labelsOf(l) != "Approve the loss for 1 film|Reject" {
		t.Fatalf("list buttons %v", l)
	}
}
