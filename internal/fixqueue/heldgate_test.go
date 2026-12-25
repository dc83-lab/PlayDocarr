package fixqueue

// The gate scenarios of the held-original purge
// (docs/decisions/2026-12-18-held-original-purge-evidence.md, item 6): what
// must hold before the automatic purge of held originals, or replace itself,
// may be switched on. Both switches are on, as in a release, so a scenario is
// judged by what a purge run removes: nothing before every rule passes.

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
)

// gateEvidence answers the worker's questions about a held original as
// cmd/playdocarr/main.go wires them to the plans service: a kind is confirmed for a
// fix by its device's own record, and a copy was seen only by the sighting on
// its fix record. (plans imports this package, so the service itself cannot be
// used; internal/server/heldgate_test.go runs the first scenario through it.)
type gateEvidence struct {
	mu        sync.Mutex
	confirmed map[string]bool // by device id
	wrong     map[string]bool // fixes with an unanswered "something was wrong" decision
}

func (g *gateEvidence) confirm(device string, on bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.confirmed[device] = on
}

func (g *gateEvidence) ask(fix string, open bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.wrong[fix] = open
}

// gateRig is a purge rig wired to a gateEvidence, with the purge consent given
// for its library, so that the automatic run acts on whatever is eligible.
func gateRig(t *testing.T) (*rig, *memJournal, *fakeSwapper, *gateEvidence) {
	t.Helper()
	r, j, sw := purgeRig(t)
	g := &gateEvidence{confirmed: map[string]bool{}, wrong: map[string]bool{}}
	r.w.cfg.KindsConfirmed = func(rec Record) (bool, string) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.confirmed[rec.DeviceID] {
			return true, ""
		}
		return false, "the fix's kind is not tested on the device"
	}
	r.w.cfg.CopySeenDirect = func(recs []Record) (map[string]bool, error) {
		out := map[string]bool{}
		for _, rec := range recs {
			if rec.SeenDirect != nil {
				out[rec.ID] = true
			}
		}
		return out, nil
	}
	r.w.cfg.ProblemOpen = func(recs []Record) (map[string]bool, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		out := map[string]bool{}
		for _, rec := range recs {
			if g.wrong[rec.ID] {
				out[rec.ID] = true
			}
		}
		return out, nil
	}
	r.consent(true)
	return r, j, sw, g
}

// After a no the original stays for a person's cleanup run too, also when the no
// comes during the run, and it is listed as due.
func TestGateANoKeepsOriginalsFromAPersonsRun(t *testing.T) {
	r, j, sw, g := gateRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "g1", func(x *Record) { x.PlanID, x.DeviceID = "untested-plan", "dev1" })
	g.confirm("dev1", true)
	if ok, err := r.w.RecordCopySeen(rec.ID, sightingAfter(j.get(rec.JobID()).ExchangedAt)); !ok || err != nil {
		t.Fatalf("its sighting: %v, %v", ok, err)
	}
	var paused atomic.Bool
	var asked atomic.Int64
	from := int64(1 << 40) // the call from which the answer is no
	r.w.cfg.OriginalsPaused = func(placement.Settings) bool { return paused.Load() || asked.Add(1) > from }
	seen, err := r.w.PurgePlan()
	if err != nil {
		t.Fatal(err)
	}
	if c := heldItem(t, r.w, held); c.State != purge.Eligible {
		t.Fatalf("before: %s %q", c.State, c.Reason)
	}
	asked.Store(0)
	sw.purgeCand = readThenRecheck(t, func() {}) // the real one asks again right before the unlink
	for from = 0; from < 3; from++ {             // the no arrives a little later each time
		asked.Store(0)
		if _, err := r.w.Purge(context.Background(), purge.PlanHash(seen)); !present(t, held) {
			t.Fatalf("a no at read %d: %v, purges %v", from, err, sw.purges())
		}
	}
	from = 1 << 40
	paused.Store(true)
	if c := heldItem(t, r.w, held); c.State != purge.Waiting || !c.Due || c.Reason != originalsPausedWhy {
		t.Fatalf("after: %+v", c)
	}
	paused.Store(false)
	if _, err := r.w.Purge(context.Background(), purge.PlanHash(seen)); err != nil || present(t, held) {
		t.Fatalf("after a new yes: %v, the original is there: %v", err, present(t, held))
	}
}

// nothingPurged runs the purge both ways, by a person from the list and by the
// library's consent, and fails if either acted on a name.
func (r *rig) nothingPurged(sw *fakeSwapper, held string) {
	r.t.Helper()
	before := len(sw.purges())
	if run, err := purgeShown(r.w); err != nil || run.Removed != 0 || len(run.Acted) != 0 {
		r.t.Errorf("a person's run: %+v, %v", run, err)
	}
	if runs := r.turn(); len(runs) != 0 {
		r.t.Errorf("an automatic run: %+v", runs)
	}
	if got := sw.purges()[before:]; len(got) != 0 || !present(r.t, held) {
		r.t.Errorf("purged %v, the original is there: %v", got, present(r.t, held))
	}
}

// purgedOnly runs a person's purge and fails unless it removed held and
// nothing else.
func (r *rig) purgedOnly(sw *fakeSwapper, held string) {
	r.t.Helper()
	before := len(sw.purges())
	run, err := purgeShown(r.w)
	if err != nil || run.Removed != 1 || len(run.Acted) != 1 {
		r.t.Errorf("a person's run: %+v, %v", run, err)
	}
	if got := sw.purges()[before:]; len(got) != 1 || got[0] != held {
		r.t.Errorf("purged %+v, want only %s", got, held)
	}
}

// failing is every rule of c that does not pass, but the switch.
func failing(t *testing.T, c purge.Candidate) string {
	t.Helper()
	if k := heldCheck(t, c, purge.RuleSwitch); !k.OK {
		t.Errorf("the automatic purge of held originals is off: %+v", c)
	}
	var out []string
	for _, k := range c.Held.Checks {
		if !k.OK && k.Rule != purge.RuleSwitch {
			out = append(out, k.Rule)
		}
	}
	return strings.Join(out, " ")
}

// A release run without a test: the kind is confirmed on the device by another
// film, the retention long over and the copy in place. Its original is still
// not one only the switch keeps until this very copy was seen playing there.
func TestGateUntestedRunPurgesNothingBeforeASighting(t *testing.T) {
	r, j, sw, g := gateRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "g1", func(x *Record) { x.PlanID, x.DeviceID = "untested-plan", "dev1" })
	other, otherHeld := r.replacedOnDisk(j, "g2", func(x *Record) { x.PlanID, x.DeviceID = "untested-plan", "dev1" })
	g.confirm("dev1", true)
	ex := j.get(rec.JobID()).ExchangedAt

	unseen := func(when string) {
		t.Helper()
		c := heldItem(t, r.w, held)
		if c.State != purge.Waiting || !strings.HasPrefix(c.Reason, purge.NotSeenSinceReplace) || failing(t, c) != purge.RuleOwnSighting {
			t.Fatalf("%s: %s %q, failing %q", when, c.State, c.Reason, failing(t, c))
		}
		r.nothingPurged(sw, held)
	}
	unseen("no sighting")
	if ok, err := r.w.RecordCopySeen(other.ID, sightingAfter(j.get(other.JobID()).ExchangedAt)); !ok || err != nil {
		t.Fatalf("the other copy's sighting: %v, %v", ok, err)
	}
	r.purgedOnly(sw, otherHeld) // the other film's original goes, not this one
	unseen("another copy of the same run seen")
	early := sightingAfter(ex)
	early.SessionFrom = ex
	if ok, err := r.w.RecordCopySeen(rec.ID, early); ok || err != nil {
		t.Fatalf("a session from before the exchange: %v, %v", ok, err)
	}
	unseen("a session from before the exchange")

	if ok, err := r.w.RecordCopySeen(rec.ID, sightingAfter(ex)); !ok || err != nil {
		t.Fatalf("its own sighting: %v, %v", ok, err)
	}
	c := heldItem(t, r.w, held)
	if c.State != purge.Eligible || failing(t, c) != "" {
		t.Errorf("after its own sighting: %s %q, failing %q", c.State, c.Reason, failing(t, c))
	}
	r.purgedOnly(sw, held) // now, and only now
}

// A complaint about the copy on one device is closed by nothing that happens
// to the kind: not confirmed on another device, not confirmed again on the
// same one, not its decision answered, not a later sighting. Only a person's
// dismissal of that complaint releases its hold.
func TestGateComplaintOnOneDeviceSurvivesAConfirmationOnAnother(t *testing.T) {
	r, j, sw, g := gateRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "g3", func(x *Record) { x.DeviceID = "dev1" })
	wrong := r.complain(rec.ID, Complaint{DeviceID: "dev1", Symptom: "stutter", From: ComplaintFromReport})
	g.ask(rec.ID, true)

	holds := func(when, rules string) {
		t.Helper()
		c := heldItem(t, r.w, held)
		if c.State != purge.NeedsPerson || !strings.HasPrefix(c.Reason, purge.ReportedWrong) || !strings.Contains(c.Reason, "dev1") ||
			failing(t, c) != rules || len(c.Held.Complaints) != 1 || c.Held.Complaints[0].ID != wrong.ID {
			t.Fatalf("%s: %s %q, failing %q, complaints %+v", when, c.State, c.Reason, failing(t, c), c.Held.Complaints)
		}
		r.nothingPurged(sw, held)
	}
	holds("reported", "complaint kinds own_sighting")
	g.confirm("dev2", true)
	holds("the kind confirmed on dev2", "complaint kinds own_sighting")
	g.ask(rec.ID, false)
	holds("the decision answered", "complaint kinds own_sighting")
	g.confirm("dev1", true)
	holds("the kind confirmed again on dev1 by another film", "complaint own_sighting")
	if ok, err := r.w.RecordCopySeen(rec.ID, sightingAfter(j.get(rec.JobID()).ExchangedAt)); !ok || err != nil {
		t.Fatalf("a sighting: %v, %v", ok, err)
	}
	holds("the copy seen playing directly", "complaint")

	if _, err := r.w.DismissComplaint(rec.ID, wrong.ID, "owner", ""); err != nil {
		t.Fatal(err)
	}
	if c := heldItem(t, r.w, held); c.State != purge.Eligible || failing(t, c) != "" {
		t.Errorf("dismissed: %s %q, failing %q", c.State, c.Reason, failing(t, c))
	}
}

// The film is upgraded before its copy was ever seen playing, then the exact
// copy is put back: the original is kept for good, whatever evidence comes
// later. A copy seen before the upgrade is held only while the other file is
// there.
func TestGateUpgradeThenRestoreKeepsTheOriginal(t *testing.T) {
	r, j, sw, g := gateRig(t)
	reads := withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "g4", func(x *Record) { x.DeviceID = "dev1" })
	seen, seenHeld := r.replacedOnDisk(j, "g5", func(x *Record) { x.DeviceID = "dev1" })
	g.confirm("dev1", true)
	if ok, err := r.w.RecordCopySeen(seen.ID, sightingAfter(j.get(seen.JobID()).ExchangedAt)); !ok || err != nil {
		t.Fatalf("the sighting before the upgrade: %v, %v", ok, err)
	}

	upgraded := r.clk.Now()
	reads.set(purge.HeldRead{Visible: purge.VisibleNotCopy, Why: "the film's library name holds another file", Links: 1})
	if c := heldItem(t, r.w, held); c.State != purge.Kept || !strings.HasPrefix(c.Reason, purge.SupersededUnseen) {
		t.Fatalf("upgraded unseen: %s %q", c.State, c.Reason)
	}
	if c := heldItem(t, r.w, seenHeld); c.State != purge.NeedsPerson || !strings.Contains(c.Reason, "another file") {
		t.Errorf("upgraded after a sighting: %s %q", c.State, c.Reason)
	}

	r.clk.Advance(day)
	reads.set(purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	if ok, err := r.w.RecordCopySeen(rec.ID, sightingAfter(r.clk.Now())); ok || err != nil {
		t.Errorf("a sighting after the restore was recorded: %v, %v", ok, err)
	}
	r.clk.Advance(400 * day)
	c := heldItem(t, r.w, held)
	if c.State != purge.Kept || c.Reason != purge.SupersededUnseen || heldCheck(t, c, purge.RulePermanent).OK || len(c.Held.Actions) != 0 {
		t.Errorf("restored: %s %q, %+v", c.State, c.Reason, c.Held)
	}
	if got := r.state(rec.ID); !got.SupersededUnseenAt.Equal(upgraded) || got.SeenDirect != nil {
		t.Errorf("the fix after the restore: superseded %v (want %v), seen %+v", got.SupersededUnseenAt, upgraded, got.SeenDirect)
	}
	if c := heldItem(t, r.w, seenHeld); c.State != purge.Eligible {
		t.Errorf("restored after a sighting: %s %q", c.State, c.Reason)
	}
	r.purgedOnly(sw, seenHeld) // the unseen one's original stays
}

// An owner who changes the answer from replace to "report only" or "keep both"
// stops the deletion of the originals replaced before, those past their undo
// time too: that one save withdraws the consent. The same save back to replace
// lets the next look delete them again.
func TestGateLeavingReplaceStopsAPendingDeletion(t *testing.T) {
	for _, leave := range []string{placement.NotFixing, placement.KeepBoth} {
		t.Run(leave, func(t *testing.T) {
			r, j, sw, g := gateRig(t)
			withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
			rec, held := r.replacedOnDisk(j, "g1", func(x *Record) { x.PlanID, x.DeviceID = "untested-plan", "dev1" })
			g.confirm("dev1", true)
			if ok, err := r.w.RecordCopySeen(rec.ID, sightingAfter(j.get(rec.JobID()).ExchangedAt)); !ok || err != nil {
				t.Fatalf("its sighting: %v, %v", ok, err)
			}
			choose := func(choice string) {
				t.Helper()
				r.mu.Lock()
				defer r.mu.Unlock()
				ps, err := placement.WithOriginals(r.ps, choice, "", r.ps.RetentionDays, true, r.clk.Now())
				if err != nil {
					t.Fatal(err)
				}
				r.ps = ps
			}
			choose(placement.Replace)
			if c := heldItem(t, r.w, held); c.State != purge.Eligible {
				t.Fatalf("before: %s %q", c.State, c.Reason)
			}
			choose(leave)
			c := heldItem(t, r.w, held)
			t.Logf("after %s: listed as %s", leave, c.State)
			if runs := r.turn(); len(runs) != 0 || len(sw.purges()) != 0 || !present(t, held) {
				t.Fatalf("after %s: runs %+v, purges %v, the original is there: %v", leave, runs, sw.purges(), present(t, held))
			}
			choose(placement.Replace)
			if runs := r.turn(); len(runs) != 1 || present(t, held) {
				t.Fatalf("after replace again: runs %+v, the original is there: %v", runs, present(t, held))
			}
		})
	}
}
