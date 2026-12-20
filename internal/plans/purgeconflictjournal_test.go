package plans

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

func (r *rig) purgeConflicts(fixID string) []Decision {
	r.t.Helper()
	ds, err := r.svc.Decisions(DecisionFilter{Kind: KindPurgeConflict, FixID: fixID})
	if err != nil {
		r.t.Fatal(err)
	}
	return ds
}

// A conflict the journal holds without its decision (the service stopped
// between the two writes) gets one, once, however often it is handed over;
// the decision holds every automatic run, and once dismissed it is not opened
// again.
func TestAJournaledPurgeConflictGetsItsDecisionOnce(t *testing.T) {
	r := newRig(t)
	c := fixqueue.JournaledConflict{JobID: "f1-1-purge-x", FixID: "f1", Kind: swap.PurgeUndoneCopy,
		Name: "/lib/a/.a.dpd-undone-f1-1", By: fixqueue.ConsentBy(time.Date(2025, 12, 20, 9, 0, 0, 0, time.UTC)),
		At: r.clock().Add(-time.Hour)}
	if why := r.svc.AutoPurgeHold(); why != "" {
		t.Fatalf("held before: %q", why)
	}
	for i := 0; i < 2; i++ {
		if err := r.svc.PurgeConflictsJournaled([]fixqueue.JournaledConflict{c}); err != nil {
			t.Fatal(err)
		}
	}
	ds := r.purgeConflicts("f1")
	if len(ds) != 1 || ds[0].State != store.DecisionOpen || !strings.Contains(ds[0].Note, c.Name) ||
		!strings.Contains(ds[0].Note, "found in its journal") || !strings.Contains(ds[0].Note, "automatic, consent given 2025-12-20") {
		t.Fatalf("decisions: %+v", ds)
	}
	if why := r.svc.AutoPurgeHold(); !strings.Contains(why, ds[0].ID) {
		t.Fatalf("hold: %q", why)
	}
	if _, err := r.svc.Resolve(ds[0].ID, ResolutionDismiss, "", owner, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.PurgeConflictsJournaled([]fixqueue.JournaledConflict{c}); err != nil {
		t.Fatal(err)
	}
	if ds := r.purgeConflicts("f1"); len(ds) != 1 || ds[0].State != store.DecisionResolved {
		t.Fatalf("after the dismissal: %+v", ds)
	}
	if why := r.svc.AutoPurgeHold(); why != "" {
		t.Fatalf("held after the dismissal: %q", why)
	}
}

// A conflict whose run told the service as it stopped already has its
// decision: handing it over from the journal opens no second one.
func TestAToldPurgeConflictIsNotAskedTwice(t *testing.T) {
	r := newRig(t)
	run := fixqueue.PurgeRun{Conflict: true, Root: "/lib", StopCode: fixqueue.PurgeStopConflict,
		Acted: []fixqueue.PurgeAction{{JobID: "f2-1-later-purge-y", Outcome: fixqueue.PurgeConflict,
			Item: purge.Candidate{FixID: "f2", Kind: swap.PurgeReleasedOriginal, Name: "/lib/b/.b.mkv.dpd-original-f2-1-later"}}}}
	r.svc.AutoPurgeStopped(run)
	ds := r.purgeConflicts("f2")
	if len(ds) != 1 {
		t.Fatalf("decisions: %+v", ds)
	}
	if _, err := r.svc.Resolve(ds[0].ID, ResolutionDismiss, "", owner, ""); err != nil {
		t.Fatal(err)
	}
	c := fixqueue.JournaledConflict{JobID: "f2-1-later-purge-y", FixID: "f2", Kind: swap.PurgeReleasedOriginal,
		// Matched by its job, not by time: a journal clock a second ahead.
		Name: "/lib/b/.b.mkv.dpd-original-f2-1-later", By: fixqueue.ReleasedBy, At: r.clock().Add(time.Second)}
	if err := r.svc.PurgeConflictsJournaled([]fixqueue.JournaledConflict{c}); err != nil {
		t.Fatal(err)
	}
	if ds := r.purgeConflicts("f2"); len(ds) != 1 {
		t.Fatalf("asked twice: %+v", ds)
	}
}

// A decision an older build opened names no purge job: it answers the
// conflicts of its fix journaled before it was opened, not a later one.
func TestAnOlderPurgeConflictDecisionAnswersOnlyEarlierConflicts(t *testing.T) {
	r := newRig(t)
	if _, _, err := r.db.OpenDecision(store.DecisionRow{Kind: KindPurgeConflict, FixID: "f3", CreatedAt: r.clock(),
		Body: json.RawMessage(`{"note":"an older build's question"}`)}); err != nil {
		t.Fatal(err)
	}
	early := fixqueue.JournaledConflict{JobID: "f3-1-purge-a", FixID: "f3", Kind: swap.PurgeUndoneCopy,
		Name: "/lib/c/.c.dpd-undone-f3-1", By: fixqueue.ConsentBy(r.clock()), At: r.clock().Add(-time.Minute)}
	if err := r.svc.PurgeConflictsJournaled([]fixqueue.JournaledConflict{early}); err != nil {
		t.Fatal(err)
	}
	ds := r.purgeConflicts("f3")
	if len(ds) != 1 {
		t.Fatalf("the older decision was asked again: %+v", ds)
	}
	if _, err := r.svc.Resolve(ds[0].ID, ResolutionDismiss, "", owner, ""); err != nil {
		t.Fatal(err)
	}
	late := early
	late.JobID, late.Name, late.At = "f3-2-purge-b", "/lib/c/.c.dpd-undone-f3-2", r.clock().Add(time.Minute)
	if err := r.svc.PurgeConflictsJournaled([]fixqueue.JournaledConflict{early, late}); err != nil {
		t.Fatal(err)
	}
	if ds := r.open(KindPurgeConflict, "", "f3"); len(ds) != 1 || !strings.Contains(ds[0].Note, late.Name) {
		t.Fatalf("the later conflict: %+v", ds)
	}
}

// Decisions that cannot be read are an error: the worker holds every
// automatic run on it.
func TestPurgeConflictsJournaledFailsWhenTheDecisionsCannotBeRead(t *testing.T) {
	r := newRig(t)
	r.db.Close()
	c := fixqueue.JournaledConflict{JobID: "f4-1-purge-z", FixID: "f4", By: fixqueue.ReleasedBy}
	if err := r.svc.PurgeConflictsJournaled([]fixqueue.JournaledConflict{c}); err == nil {
		t.Fatal("no error with the decisions unreadable")
	}
	if err := r.svc.PurgeConflictsJournaled(nil); err != nil {
		t.Fatalf("nothing journaled: %v", err)
	}
}

// A conflict because the film's visible file is no longer the verified copy
// sends the person to the film's folder, not to the intact hidden original.
func TestPurgeConflictNoteNamesAMissingVisibleCopy(t *testing.T) {
	c := fixqueue.JournaledConflict{Name: "/lib/Film (2020)/.Film (2020).mkv.dpd-original-j1", Kind: swap.PurgeHeldOriginal,
		By: "consent", Note: swap.VisibleNotCopy + " (/lib/Film (2020)/Film (2020).mkv is gone)"}
	got := purgeConflictNote(c, "")
	if !strings.Contains(got, "visible file is not the verified copy") || !strings.Contains(got, "was kept") ||
		strings.Contains(got, "no longer holds the") {
		t.Fatalf("note: %s", got)
	}
	c.Note = "the hidden name holds another file"
	if got := purgeConflictNote(c, ""); !strings.Contains(got, "no longer holds the") {
		t.Fatalf("the other conflict's note changed: %s", got)
	}
}

// A copy that failed its full SHA-256 re-proof (or could not be read whole,
// or has no recorded hash) is a problem with the copy: the note sends the
// person to the copy and says the held original may be the good file.
func TestPurgeConflictNoteNamesACopyThatFailedItsReproof(t *testing.T) {
	for _, note := range []string{swap.CopyHashMismatch, swap.CopyHashNotJournaled,
		swap.CopyUnreadable + " (/lib/Film (2020)/Film (2020).mkv: input/output error); the original is kept"} {
		c := fixqueue.JournaledConflict{Name: "/lib/Film (2020)/.Film (2020).mkv.dpd-original-j1", Kind: swap.PurgeHeldOriginal,
			By: "consent", Note: note + " (/lib/Film (2020)/Film (2020).mkv); nothing removed"}
		got := purgeConflictNote(c, "")
		if !strings.Contains(got, "look at the copy") || !strings.Contains(got, "was kept") ||
			strings.Contains(got, "no longer holds the") {
			t.Errorf("%s: note: %s", note, got)
		}
	}
}
