package server

// The first gate scenario of the held-original purge
// (docs/decisions/2026-12-18-held-original-purge-evidence.md, item 6) end to
// end: the watcher, the store, the plans service and the fix worker, wired as
// cmd/playdocarr/main.go wires them. internal/fixqueue/heldgate_test.go has the other
// scenarios and the purge rules themselves.

import (
	"reflect"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// heldRules is what the purge list says of rec's held original, by rule.
func (h *heldRig) heldRules(t *testing.T, rec fixqueue.Record) (purge.Candidate, map[string]bool) {
	t.Helper()
	items, err := h.fixes.PurgePlan()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range items {
		if c.Name == rec.Result.HeldOriginal && c.Held != nil {
			ok := map[string]bool{}
			for _, k := range c.Held.Checks {
				ok[k.Rule] = k.OK
			}
			return c, ok
		}
	}
	t.Fatalf("the held original of %s is not listed with its rules: %+v", rec.ID, items)
	return purge.Candidate{}, nil
}

// An untested plan's copy took its film's name, and its kind is confirmed on
// the device. A playback that began before the exchange and a listing that
// still shows the original's size record nothing, so the purge list keeps the
// original for want of the copy's own sighting; one qualifying playback
// records it. No kind, decision, answer or prompt changes by any of it.
func TestGateAnUntestedCopyIsRecordedOnlyByAQualifyingSighting(t *testing.T) {
	h := newHeldRigWith(t, func(h *heldRig, fc *fixqueue.Config) {
		fc.KindsConfirmed = func(rec fixqueue.Record) (bool, string) { return h.api.cfg.Plans.KindsConfirmed(rec) }
		fc.CopySeenDirect = func(recs []fixqueue.Record) (map[string]bool, error) { return h.api.cfg.Plans.CopiesSeenDirect(recs) }
		fc.ProblemOpen = func(recs []fixqueue.Record) (map[string]bool, error) { return h.api.cfg.Plans.OpenWrong(recs) }
	}, func(h *heldRig, c *plans.Config) {
		// The app plays on the rig's bound player, which no scan discovered.
		c.BoundClients = func(string) ([]string, error) { return []string{"TV App"}, nil }
	})
	rec, ex := h.film(t, nil)
	if p, err := h.api.cfg.Plans.Get(rec.PlanID); err != nil || p.Mode != plans.ModeUntested || rec.Canary {
		t.Fatalf("not a copy of an untested plan: %+v, %v", p, err)
	}
	// Where the platform can read a file's identity the purge list compares it:
	// the journal then holds the two files' real ones.
	pub, ok, err := h.db.Job(rec.JobID())
	if err != nil || !ok {
		t.Fatalf("the journal: %v, %v", ok, err)
	}
	if copyID, err := fsops.Identify(pub.Path); err == nil {
		origID, err := fsops.Identify(pub.Retention)
		if err != nil {
			t.Fatal(err)
		}
		pub.NewFile, pub.Original = copyID, origID
		if err := h.db.Save(pub); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.db.UpsertFixKind(store.FixKind{DeviceID: h.devID, Client: "TV App", Recipe: string(fix.RecipeP7ToP81),
		Revision: fix.RecipeRevision(fix.RecipeP7ToP81), State: plans.KindConfirmed, How: plans.HowSeenDirect, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	before := h.told(t)

	// A minute of direct play from from, pos into the file, then the app
	// stops; a pass a minute before saw it not playing.
	plays := func(from time.Time, pos time.Duration) {
		h.passAt(from.Add(-time.Minute))
		h.pass(play(rec, from, pos))
		h.pass(play(rec, from.Add(time.Minute), pos+time.Minute))
		h.pass()
	}
	unseen := func(when string) {
		t.Helper()
		if got := h.fix(t, rec.ID); !reflect.DeepEqual(got, rec) {
			t.Fatalf("%s: the fix changed:\n%+v\nwas\n%+v", when, got, rec)
		}
		c, rules := h.heldRules(t, rec)
		if c.State != purge.Kept || c.Reason == purge.HeldPurgeOff || rules[purge.RuleOwnSighting] || !rules[purge.RuleKinds] || rules[purge.RuleSwitch] {
			t.Fatalf("%s: %s %q, rules %v", when, c.State, c.Reason, rules)
		}
	}
	unseen("nothing played")
	h.report(t, rec, ex.Add(10*time.Minute), heldOrigSize)
	plays(ex.Add(time.Hour), time.Minute)
	unseen("a listing with the original's size")
	h.report(t, rec, ex.Add(2*time.Hour), heldCopySize)
	plays(ex.Add(3*time.Hour), 4*time.Hour)
	unseen("a session from before the exchange")

	plays(ex.Add(5*time.Hour), time.Minute)
	got := h.fix(t, rec.ID)
	if got.SeenDirect == nil || got.SeenDirect.DeviceID != h.devID || !got.SeenDirect.SessionFrom.After(ex) ||
		!got.SeenDirect.ListedAt.Equal(ex.Add(2*time.Hour)) {
		t.Fatalf("the sighting: %+v", got.SeenDirect)
	}
	if c, rules := h.heldRules(t, rec); c.State != purge.Kept || !rules[purge.RuleOwnSighting] || !rules[purge.RuleKinds] || rules[purge.RuleSwitch] {
		t.Errorf("after the sighting: %s %q, rules %v", c.State, c.Reason, rules)
	}
	got.SeenDirect = nil
	if !reflect.DeepEqual(got, rec) {
		t.Errorf("the fix changed beyond its sighting:\n%+v\nwas\n%+v", got, rec)
	}
	if after := h.told(t); after != before {
		t.Errorf("decisions, kinds, audit or prompts changed:\n%s\nwas\n%s", after, before)
	}
}
