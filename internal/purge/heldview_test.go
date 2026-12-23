package purge

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/swap"
)

// viewOf is the one held original of s, explained. The explanation must not
// change the judgement.
func viewOf(t *testing.T, s *scene) (Candidate, *HeldView) {
	t.Helper()
	s.in.Explain = false
	plain := one(t, plan(t, s.in))
	if plain.Held != nil {
		t.Fatalf("a plan nobody reads carries the rules: %+v", plain.Held)
	}
	s.in.Explain = true
	c := one(t, plan(t, s.in))
	v := c.Held
	c.Held = nil
	if c != plain {
		t.Fatalf("the explanation changed the judgement:\n%+v\n%+v", plain, c)
	}
	return c, v
}

// failing is the rules of v that do not pass, each with a reason; a passing
// one has none, and every rule is there once.
func failing(t *testing.T, v *HeldView) []string {
	t.Helper()
	if v == nil {
		t.Fatal("no view")
	}
	want := []string{RulePermanent, RuleIdentity, RuleComplaint, RuleConflict, RuleTime, RuleKinds, RuleLinks, RuleOwnSighting, RuleSwitch}
	var rules, bad []string
	for _, k := range v.Checks {
		rules = append(rules, k.Rule)
		if k.OK == (k.Why != "") {
			t.Errorf("rule %s: ok %v with reason %q", k.Rule, k.OK, k.Why)
		}
		if !k.OK {
			bad = append(bad, k.Rule)
		}
	}
	if !slices.Equal(rules, want) {
		t.Errorf("rules %v, want %v", rules, want)
	}
	return bad
}

func whyOf(v *HeldView, rule string) string {
	for _, k := range v.Checks {
		if k.Rule == rule {
			return k.Why
		}
	}
	return ""
}

// Every rule is answered although the first one already holds the original,
// and State and Reason stay the first one's.
func TestHeldViewReportsEveryRule(t *testing.T) {
	purgeOff(t)
	s, _ := replaceScene(t) // kinds not confirmed, copy not seen
	at := t0.Add(2 * day)
	s.in.Now = t0.Add(time.Hour)
	s.in.Fixes[0].KindsWhy = "the fix kind is not tested on the device"
	s.in.Fixes[0].Complaints = []Complaint{{ID: "c1", DeviceID: "d1", Device: "Living room", At: at}}
	s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Visible: VisibleCopy, Links: 2} }
	s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f5-1", Op: swap.OpKeepBoth, Source: source,
		Path: "/lib/Film (2020)/Film (2020) - again.mkv", State: swap.StateRefused, UpdatedAt: t0.Add(time.Minute)})

	c, v := viewOf(t, s)
	if c.State != NeedsPerson || !strings.HasPrefix(c.Reason, ReportedWrong) {
		t.Errorf("the first failing rule: %+v", c)
	}
	want := []string{RuleComplaint, RuleConflict, RuleTime, RuleKinds, RuleLinks, RuleOwnSighting, RuleSwitch}
	if got := failing(t, v); !slices.Equal(got, want) {
		t.Errorf("failing %v, want %v", got, want)
	}
	for rule, has := range map[string]string{RuleComplaint: "Living room", RuleConflict: "ended refused", RuleTime: "kept 14 days after the exchange",
		RuleKinds: "not tested", RuleLinks: "still linked", RuleOwnSighting: NotSeenSinceReplace, RuleSwitch: "off in this version"} {
		if why := whyOf(v, rule); !strings.Contains(why, has) {
			t.Errorf("%s: %q does not say %q", rule, why, has)
		}
	}
	if len(v.Complaints) != 1 || v.Complaints[0].ID != "c1" {
		t.Errorf("complaints %+v", v.Complaints)
	}
	if want := []string{ActWait, ActTestKind, ActPlayCopy, ActDismissComplaint, ActLookAtFile}; !slices.Equal(v.Actions, want) {
		t.Errorf("actions %v, want %v", v.Actions, want)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, has := range []string{`{"rule":"permanent","ok":true}`, `"complaints":[{"id":"c1","device_id":"d1","device":"Living room","at":"`, `"actions":["wait",`} {
		if !strings.Contains(string(b), has) {
			t.Errorf("JSON lacks %s: %s", has, b)
		}
	}
}

// The actions follow the one thing that is missing.
func TestHeldViewActionsFollowTheMissingEvidence(t *testing.T) {
	reads := func(r HeldRead) func(*scene) {
		return func(s *scene) { s.in.ReadHeld = func(swap.Record) HeldRead { return r } }
	}
	for name, tc := range map[string]struct {
		edit func(*scene)
		fail []string
		acts []string
	}{
		"nothing":             {func(*scene) {}, nil, nil},
		"time":                {func(s *scene) { s.in.Now = t0.Add(day) }, []string{RuleTime}, []string{ActWait}},
		"retention not known": {func(s *scene) { s.in.RetentionDays = nil }, []string{RuleTime}, []string{ActWait}},
		"kinds":               {func(s *scene) { s.in.Fixes[0].KindsConfirmed = false }, []string{RuleKinds}, []string{ActTestKind}},
		"an open test":        {func(s *scene) { s.in.Fixes[0].TestOpen = true }, []string{RuleKinds}, []string{ActTestKind}},
		"own sighting":        {func(s *scene) { s.in.Fixes[0].SeenDirectPlay = false }, []string{RuleOwnSighting}, []string{ActPlayCopy}},
		"complaint":           {func(s *scene) { s.in.Fixes[0].Complaints = []Complaint{{ID: "c1"}} }, []string{RuleComplaint}, []string{ActDismissComplaint}},
		"linked":              {reads(HeldRead{Visible: VisibleCopy, Links: 2}), []string{RuleLinks}, []string{ActWait}},
		"unreadable":          {reads(HeldRead{Links: 1}), []string{RuleIdentity}, []string{ActWait}},
		"another file, seen":  {reads(HeldRead{Visible: VisibleNotCopy, Links: 1}), []string{RuleIdentity}, []string{ActLookAtFile}},
		"unfinished job": {func(s *scene) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f5-1", Op: swap.OpKeepBoth, Path: "/lib/Film (2020)/x.mkv",
				Source: source, State: swap.StatePlanned, UpdatedAt: t0.Add(day)})
		}, []string{RuleConflict}, []string{ActWait}},
		// Nothing a person proves later releases these: only a look at the files.
		"renumbered, never seen": {func(s *scene) {
			s.in.Fixes[0].SeenDirectPlay = false
			reads(HeldRead{Visible: VisibleRenumbered, Links: 1})(s)
		}, []string{RuleIdentity, RuleOwnSighting}, []string{ActLookAtFile}},
		"held name moved": {reads(HeldRead{Visible: VisibleCopy, Links: 1, HeldMoved: "moved"}), []string{RuleIdentity}, []string{ActLookAtFile}},
		"no exchange time": {func(s *scene) { s.in.Journal[0].ExchangedAt = time.Time{} },
			[]string{RuleConflict, RuleTime}, []string{ActLookAtFile}},
		"no fix record": {func(s *scene) { s.in.Fixes = nil },
			[]string{RulePermanent, RuleComplaint, RuleKinds, RuleOwnSighting}, []string{ActLookAtFile}},
	} {
		t.Run(name, func(t *testing.T) {
			purgeOn(t)
			s, _ := passingScene(t)
			tc.edit(s)
			c, v := viewOf(t, s)
			if got := failing(t, v); !slices.Equal(got, tc.fail) {
				t.Errorf("failing %v, want %v", got, tc.fail)
			}
			if !slices.Equal(v.Actions, tc.acts) || v.Actions == nil {
				t.Errorf("actions %#v, want %v", v.Actions, tc.acts)
			}
			// An original is eligible exactly when every rule passes.
			if (c.State == Eligible) != (len(tc.fail) == 0) {
				t.Errorf("state %s with failing %v", c.State, tc.fail)
			}
		})
	}
}

// An original kept for good offers nothing a person could do to release it,
// whatever else is missing, on the plan that finds it superseded and on every
// later one, the exact copy back or not.
func TestHeldViewOfAPermanentHoldOffersNoAction(t *testing.T) {
	s, _ := replaceScene(t)
	s.in.Fixes[0].Complaints = []Complaint{{ID: "c1", DeviceID: "d1"}}
	s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Visible: VisibleNotCopy, Links: 2} }
	c, v := viewOf(t, s)
	if !c.MarkSupersededUnseen || c.State != Kept {
		t.Fatalf("superseded unseen: %+v", c)
	}
	if bad := failing(t, v); !slices.Contains(bad, RulePermanent) || !slices.Contains(bad, RuleIdentity) || len(v.Actions) != 0 {
		t.Errorf("first seen: failing %v, actions %v", bad, v.Actions)
	}

	s.in.Fixes[0].SupersededUnseenAt = t0.Add(day)
	s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Visible: VisibleCopy, Links: 1} }
	c, v = viewOf(t, s)
	if c.Reason != SupersededUnseen || whyOf(v, RulePermanent) != SupersededUnseen {
		t.Errorf("the copy back: %+v", c)
	}
	if bad := failing(t, v); slices.Contains(bad, RuleIdentity) || !slices.Contains(bad, RuleComplaint) || len(v.Actions) != 0 {
		t.Errorf("the copy back: failing %v, actions %v", bad, v.Actions)
	}
	if b, _ := json.Marshal(v); !strings.Contains(string(b), `"actions":[]`) {
		t.Errorf("no action must be an empty list: %s", b)
	}
}

// An original already kept for good is not read from the disk by a plan
// nobody reads.
func TestAPermanentHoldIsReadOnlyForAList(t *testing.T) {
	s, _ := passingScene(t)
	s.in.Fixes[0].SupersededUnseenAt = t0.Add(day)
	reads := 0
	s.in.ReadHeld = func(swap.Record) HeldRead { reads++; return HeldRead{Visible: VisibleCopy, Links: 1} }
	plan(t, s.in)
	if reads != 0 {
		t.Errorf("read %d times", reads)
	}
	s.in.Explain = true
	plan(t, s.in)
	if reads != 1 {
		t.Errorf("read %d times for the list", reads)
	}
}

// No rule releases these names, and one already gone holds nothing: none
// carries the rules.
func TestHeldViewOnlyWhereTheRulesAreAsked(t *testing.T) {
	s, rep := passingScene(t)
	s.in.Explain = true
	s.disk[rep.Retention] = false
	if c := one(t, plan(t, s.in)); c.State != Gone || c.Held != nil {
		t.Errorf("gone: %+v", c)
	}
	s, _ = passingScene(t)
	s.in.Explain = true
	s.in.Journal[0].Retention = "/lib/Film (2020)/.other"
	if c := one(t, plan(t, s.in)); c.State == Eligible || c.Held != nil {
		t.Errorf("another held name: %+v", c)
	}
}

func TestHeldViewFailAddsItsReason(t *testing.T) {
	v := &HeldView{Checks: []HeldCheck{{Rule: RuleComplaint, OK: true}}}
	v.Fail(RuleComplaint, "one")
	v.Fail(RuleComplaint, "two")
	if k := v.Checks[0]; k.OK || k.Why != "one; two" || len(v.Checks) != 1 {
		t.Errorf("got %+v", v.Checks)
	}
}
