package fixqueue

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// fakeDecisions keeps the purge conflict decisions as the plans service
// does: one per purge job, and while one is there every automatic run waits.
type fakeDecisions struct {
	mu     sync.Mutex
	byJob  map[string]JournaledConflict
	opened int
	fail   error
}

func (d *fakeDecisions) journaled(cs []JournaledConflict) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail != nil {
		return d.fail
	}
	for _, c := range cs {
		if _, ok := d.byJob[c.JobID]; !ok {
			d.byJob[c.JobID] = c
			d.opened++
		}
	}
	return nil
}

func (d *fakeDecisions) hold() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.byJob) > 0 {
		return "a person answers the conflict first"
	}
	return ""
}

// A crash between the journal's conflict and its decision: the run that met
// the conflict told nobody (no OnAutoPurge), so no decision holds the next
// one. The next turn hands the journaled conflict to PurgeConflictsJournaled
// before anything else, whose decision then holds every automatic run; the
// conflicting name itself stays with a person in the plan. Not knowing
// whether the decision is there holds the runs too. A conflict a person's
// own run met is not handed over: that person read it in the run's result.
func TestAJournaledPurgeConflictWithoutItsDecisionStillHolds(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	a, _ := r.undoneOnDisk(j, "a", 5, false)
	b, _ := r.undoneOnDisk(j, "b", 5, false)
	r.clk.Advance(15 * day)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		if p.Path == a {
			p.State, p.Note = swap.StateConflict, "the name no longer holds the copy; nothing removed"
			return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
		}
		return removeOnDisk(p)
	}
	told := r.w.cfg.OnAutoPurge
	r.w.cfg.OnAutoPurge = nil // the process ends before the decision is written
	if runs := r.turn(); len(runs) != 1 || !runs[0].Conflict {
		t.Fatalf("the run that met the conflict: %+v", runs)
	}
	r.w.cfg.OnAutoPurge = told
	if !present(t, a) || !present(t, b) {
		t.Fatal("a conflict removed something")
	}

	d := &fakeDecisions{byJob: map[string]JournaledConflict{}}
	r.w.cfg.PurgeConflictsJournaled = d.journaled
	r.w.cfg.AutoPurgeHold = d.hold
	for i := 0; i < 2; i++ {
		if runs := r.turn(); len(runs) != 0 || !present(t, b) || len(sw.purges()) != 1 {
			t.Fatalf("turn %d ran past a conflict without its decision: %+v", i, runs)
		}
	}
	d.mu.Lock()
	opened, byJob := d.opened, d.byJob
	d.mu.Unlock()
	if opened != 1 || len(byJob) != 1 {
		t.Fatalf("decisions opened %d: %+v", opened, byJob)
	}
	for _, c := range byJob {
		if c.FixID != "a" || c.Name != a || c.By != ConsentBy(consentAt) || c.Kind != swap.PurgeUndoneCopy {
			t.Fatalf("the conflict handed over: %+v", c)
		}
	}
	items, err := r.w.PurgePlan()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range items {
		if c.Name == a && c.State != purge.NeedsPerson {
			t.Fatalf("the conflicting name in the next plan: %+v", c)
		}
	}

	d.mu.Lock()
	d.byJob, d.fail = map[string]JournaledConflict{}, errors.New("the decisions could not be read")
	d.mu.Unlock()
	if runs := r.turn(); len(runs) != 0 || !present(t, b) {
		t.Fatalf("a run while the decisions could not be read: %+v", runs)
	}

	if err := j.Save(swap.Record{JobID: "c-1-purge-p", Op: swap.OpPurge, Purges: "c-1", Kind: swap.PurgeUndoneCopy,
		Path: filepath.Join(r.root, "c", ".c-hidden"), State: swap.StateConflict}); err != nil {
		t.Fatal(err)
	}
	cs, err := r.w.JournaledConflicts()
	if err != nil || len(cs) != 1 || cs[0].FixID != "a" {
		t.Fatalf("journaled conflicts: %+v %v", cs, err)
	}
}

// RunAutoPurge asks about a conflict an earlier process left without its
// decision as soon as it starts, before any name is due.
func TestTheAutomaticPurgeAsksAboutAJournaledConflictAtStart(t *testing.T) {
	r, j, _ := purgeRig(t)
	if err := j.Save(swap.Record{JobID: "a-1-purge-x", Op: swap.OpPurge, Purges: swap.LaterReplaceJob("a-1"),
		Kind: swap.PurgeReleasedOriginal, Path: filepath.Join(r.root, "a", ".a.mkv.dpd-original-a-1-later"),
		By: ReleasedBy, State: swap.StateConflict}); err != nil {
		t.Fatal(err)
	}
	d := &fakeDecisions{byJob: map[string]JournaledConflict{}}
	r.w.cfg.PurgeConflictsJournaled = d.journaled
	r.w.conflictsHeld() // what RunAutoPurge does right after its replay
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.byJob["a-1-purge-x"]
	if !ok || d.opened != 1 || c.FixID != "a" || c.Kind != swap.PurgeReleasedOriginal || c.By != ReleasedBy {
		t.Fatalf("decisions: %+v", d.byJob)
	}
}
