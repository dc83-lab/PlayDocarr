package fixqueue

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
)

func TestHDR10PlusEnv(t *testing.T) {
	for v, want := range map[string]bool{"": true, "off": false, "on": true} {
		got, err := HDR10PlusEnv(func(k string) string {
			if k == EnvHDR10PlusFix {
				return v
			}
			return ""
		})
		if err != nil || got != want {
			t.Errorf("%q: %v %v", v, got, err)
		}
	}
	for _, v := range []string{"yes", "ON", "1", "true"} {
		if _, err := HDR10PlusEnv(func(string) string { return v }); err == nil || !strings.Contains(err.Error(), EnvHDR10PlusFix) {
			t.Errorf("%q accepted: %v", v, err)
		}
	}
}

func TestTheHDR10PlusRemedyIsLossless(t *testing.T) {
	if Lossy(RemedyHDR10PlusToHDR10) || recipeFor(RemedyHDR10PlusToHDR10) != fix.RecipeHDR10PlusToHDR10 ||
		recipeFor(RemedyP7MELToP81) != fix.RecipeP7ToP81 || recipeFor(RemedyP7FELToP81) != fix.RecipeP7ToP81 {
		t.Fatal("remedy mapping")
	}
}

// Every remedy this version runs has a name for people and says what its
// copy keeps; the HDR10+ one says the picture is unchanged.
func TestRemedyTitles(t *testing.T) {
	for _, r := range []string{RemedyHDR10PlusToHDR10, RemedyP7MELToP81, RemedyP7FELToP81} {
		if name, explain := RemedyTitle(r); name == r || explain == "" {
			t.Errorf("%s: %q %q", r, name, explain)
		}
	}
	if name, explain := RemedyTitle(RemedyHDR10PlusToHDR10); name != "HDR10+ to HDR10" || !strings.Contains(explain, "picture is unchanged") {
		t.Errorf("HDR10+: %q %q", name, explain)
	}
	if name, explain := RemedyTitle("later_remedy"); name != "later_remedy" || explain != "" {
		t.Errorf("unknown: %q %q", name, explain)
	}
}

// Switched off: the HDR10+ remedy is refused with a reason that names the
// switch, the status lists it, and the profile 7 remedies run as before.
func TestTheHDR10PlusRemedySwitchedOff(t *testing.T) {
	r := newRig(t)
	r.hdr10PlusTool = true
	r.start()
	st := r.w.Status()
	if !st.On || len(st.RemediesOff) != 1 || st.RemediesOff[0].Remedy != RemedyHDR10PlusToHDR10 ||
		st.RemediesOff[0].Code != RemedyOffSwitch || !strings.Contains(st.RemediesOff[0].Reason, EnvHDR10PlusFix+"=off") {
		t.Fatalf("status %+v", st)
	}
	h := r.film("H", 10)
	h.Remedy = RemedyHDR10PlusToHDR10
	res := r.enqueue(h, r.film("P", 10))
	if res.Queued != 1 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseRemedyOff ||
		res.Refused[0].Reason != st.RemediesOff[0].Reason {
		t.Fatalf("%+v", res)
	}
	r.until("the profile 7 copy published", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 1 && recs[0].State == StateDone
	})
}

// Switched on without hdr10plus_tool: refused, and the reason names the tool.
func TestTheHDR10PlusRemedyNeedsItsTool(t *testing.T) {
	r := newRig(t)
	r.hdr10PlusOn = true
	r.start()
	st := r.w.Status()
	if len(st.RemediesOff) != 1 || st.RemediesOff[0].Code != RemedyOffTool || !strings.Contains(st.RemediesOff[0].Reason, "hdr10plus_tool") {
		t.Fatalf("status %+v", st)
	}
	h := r.film("H", 10)
	h.Remedy = RemedyHDR10PlusToHDR10
	if res := r.enqueue(h); res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseRemedyOff ||
		!strings.Contains(res.Refused[0].Reason, "hdr10plus_tool") {
		t.Fatalf("%+v", res)
	}
}

// Switched on with its tool: queued, run with the HDR10+ recipe, and its
// copy published like any other. A record of it that reaches the store while
// the remedy is off is refused at its turn.
func TestTheHDR10PlusRemedyRunsWhenOn(t *testing.T) {
	r := newRig(t)
	r.hdr10PlusOn, r.hdr10PlusTool = true, true
	r.start()
	if st := r.w.Status(); len(st.RemediesOff) != 0 {
		t.Fatalf("status %+v", st)
	}
	h := r.film("H", 10)
	h.Remedy = RemedyHDR10PlusToHDR10
	if res := r.enqueue(h); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	r.until("copy published", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 1 && recs[0].State == StateDone
	})
	r.mu.Lock()
	j := r.jobs[0]
	r.mu.Unlock()
	if j.Recipe != fix.RecipeHDR10PlusToHDR10 {
		t.Fatalf("job %+v", j)
	}
}

func TestAQueuedHDR10PlusFixIsRefusedOnceItsSwitchIsOff(t *testing.T) {
	r := newRig(t)
	r.hdr10PlusTool = true // switch off
	r.start()
	h := r.film("H", 10)
	r.store.SaveFix(Record{ID: "planted", Batch: "b0", SourceID: h.SourceID, ServerPath: h.ServerPath,
		AnalysedSize: h.AnalysedSize, AnalysedModTime: h.AnalysedModTime,
		Remedy: RemedyHDR10PlusToHDR10, State: StateQueued, QueuedAt: r.clk.now.Add(-time.Hour)})
	r.w.nudge()
	r.until("planted refused", func() bool { return r.state("planted").State == StateRefused })
	if got := r.state("planted"); !strings.Contains(got.Reason, EnvHDR10PlusFix) || r.jobCount() != 0 {
		t.Fatalf("%+v, jobs %d", got, r.jobCount())
	}
}
