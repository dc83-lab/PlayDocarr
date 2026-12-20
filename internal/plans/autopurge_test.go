package plans

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// An automatic purge that stopped at a conflict opens one purge_conflict
// decision, which holds every automatic run until a person dismisses it;
// a run without a conflict asks nothing, and an agent cannot dismiss it.
func TestAnAutomaticPurgeConflictAsksAPersonAndHoldsTheRest(t *testing.T) {
	r := newRig(t)
	if why := r.svc.AutoPurgeHold(); why != "" {
		t.Fatalf("held with nothing open: %q", why)
	}
	since := time.Date(2025, 12, 20, 9, 0, 0, 0, time.UTC)
	r.svc.AutoPurgeStopped(fixqueue.PurgeRun{Removed: 1, Consent: &since})
	if ds := r.open(KindPurgeConflict, "", ""); len(ds) != 0 {
		t.Fatalf("a run without a conflict asked: %+v", ds)
	}

	run := fixqueue.PurgeRun{Conflict: true, Consent: &since, Root: "/lib", StopCode: fixqueue.PurgeStopConflict,
		Acted: []fixqueue.PurgeAction{{Item: purge.Candidate{FixID: "f1", Name: "/lib/a/.a.dpd-undone-f1-1"},
			Outcome: fixqueue.PurgeConflict}}}
	r.svc.AutoPurgeStopped(run)
	r.svc.AutoPurgeStopped(run) // told twice: still one decision
	ds := r.open(KindPurgeConflict, "", "f1")
	if len(ds) != 1 || !strings.Contains(ds[0].Note, "automatic, consent given 2025-12-20") ||
		!strings.Contains(ds[0].Note, "/lib/a/.a.dpd-undone-f1-1") {
		t.Fatalf("the decision: %+v", ds)
	}
	if why := r.svc.AutoPurgeHold(); !strings.Contains(why, ds[0].ID) {
		t.Fatalf("hold: %q", why)
	}
	if _, err := r.svc.Resolve(ds[0].ID, ResolutionDismiss, "", agent, ""); err == nil {
		t.Fatal("an agent dismissed a purge conflict")
	}
	if _, err := r.svc.Resolve(ds[0].ID, ResolutionRetry, "", owner, ""); !errors.Is(err, ErrBadResolution) {
		t.Fatalf("retry on a purge conflict: %v", err)
	}
	d, err := r.svc.Resolve(ds[0].ID, ResolutionDismiss, "", owner, "")
	if err != nil || d.State != store.DecisionResolved || d.Resolution != ResolutionDismiss {
		t.Fatalf("dismiss: %+v %v", d, err)
	}
	if why := r.svc.AutoPurgeHold(); why != "" {
		t.Fatalf("still held after the dismissal: %q", why)
	}
}

// A conflict of the automatic purge of an original a person asked to delete
// (a library without the consent) names it as an original and says who asked,
// never "automatic" alone or "the copy".
func TestAnAutomaticPurgeConflictOnAReleasedOriginalNamesTheOriginal(t *testing.T) {
	r := newRig(t)
	run := fixqueue.PurgeRun{Conflict: true, Root: "/lib", StopCode: fixqueue.PurgeStopConflict,
		Acted: []fixqueue.PurgeAction{{Item: purge.Candidate{FixID: "f2", Kind: swap.PurgeReleasedOriginal,
			Name: "/lib/b/.b.mkv.dpd-original-f2-1-later"}, Outcome: fixqueue.PurgeConflict}}}
	r.svc.AutoPurgeStopped(run)
	ds := r.open(KindPurgeConflict, "", "f2")
	if len(ds) != 1 || !strings.Contains(ds[0].Note, "an original a person asked to delete") ||
		!strings.Contains(ds[0].Note, "no longer holds the original this service recorded") ||
		strings.Contains(ds[0].Note, "(automatic)") || strings.Contains(ds[0].Note, "the copy") {
		t.Fatalf("the decision: %+v", ds)
	}
}
