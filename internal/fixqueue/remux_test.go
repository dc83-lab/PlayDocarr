package fixqueue

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/placement"
)

// PLAYDOCARR_REMUX_FIX is on unless it says off; anything else stops the start.
func TestRemuxEnv(t *testing.T) {
	for v, want := range map[string]bool{"": true, "off": false, "on": true} {
		got, err := RemuxEnv(func(k string) string {
			if k == EnvRemuxFix {
				return v
			}
			return ""
		})
		if err != nil || got != want {
			t.Errorf("%q: %v %v", v, got, err)
		}
	}
	for _, v := range []string{"yes", "ON", "1", "true"} {
		if _, err := RemuxEnv(func(string) string { return v }); err == nil || !strings.Contains(err.Error(), EnvRemuxFix) {
			t.Errorf("%q accepted: %v", v, err)
		}
	}
}

// The remux is lossless, runs the remux recipe, has a name for people and is
// kept beside the original only.
func TestTheRemuxRemedy(t *testing.T) {
	if Lossy(RemedyRemuxToMKV) || recipeFor(RemedyRemuxToMKV) != fix.RecipeRemuxToMKV || !known(RemedyRemuxToMKV) ||
		!KeepBothOnly(RemedyRemuxToMKV) || KeepBothOnly(RemedyP7MELToP81) || KeepBothOnly(RemedyHDR10PlusToHDR10) {
		t.Fatal("remedy mapping")
	}
	if name, explain := RemedyTitle(RemedyRemuxToMKV); name != "Another file type (remux to MKV)" ||
		!strings.Contains(explain, "bit for bit") || !strings.Contains(explain, "the original stays") {
		t.Fatalf("%q %q", name, explain)
	}
}

// Off (PLAYDOCARR_REMUX_FIX=off): the status lists it with the reason, a request is
// refused with it, a record that reached the store is refused at its turn,
// and the other remedies run as before.
func TestTheRemuxRemedySwitchedOff(t *testing.T) {
	r := newRig(t)
	r.remuxOff = true
	r.start()
	st := r.w.Status()
	var off *RemedyOff
	for i := range st.RemediesOff {
		if st.RemediesOff[i].Remedy == RemedyRemuxToMKV {
			off = &st.RemediesOff[i]
		}
	}
	if off == nil || off.Code != RemedyOffSwitch || !strings.Contains(off.Reason, EnvRemuxFix+"=off") {
		t.Fatalf("status %+v", st)
	}
	m := r.film("M", 10)
	m.Remedy = RemedyRemuxToMKV
	res := r.enqueue(m, r.film("P", 10))
	if res.Queued != 1 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseRemedyOff || res.Refused[0].Reason != off.Reason {
		t.Fatalf("%+v", res)
	}
	r.until("the profile 7 copy published", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 1 && recs[0].State == StateDone
	})
	planted := r.film("Q", 10)
	r.store.SaveFix(Record{ID: "planted", Batch: "b0", SourceID: planted.SourceID, ServerPath: planted.ServerPath,
		AnalysedSize: planted.AnalysedSize, AnalysedModTime: planted.AnalysedModTime,
		Remedy: RemedyRemuxToMKV, State: StateQueued, QueuedAt: r.clk.now.Add(-time.Hour)})
	r.w.nudge()
	r.until("planted refused", func() bool { return r.state("planted").State == StateRefused })
	if got := r.state("planted"); !strings.Contains(got.Reason, EnvRemuxFix) || r.jobCount() != 1 {
		t.Fatalf("%+v, jobs %d", got, r.jobCount())
	}
}

// On a side-by-side library the remux runs its own recipe and is published
// beside the original.
func TestTheRemuxRemedyRunsWhenOn(t *testing.T) {
	r := newRig(t)
	r.start()
	m := r.film("M", 10)
	m.Remedy = RemedyRemuxToMKV
	if res := r.enqueue(m); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	r.until("copy published", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 1 && recs[0].State == StateDone
	})
	if j := r.jobsSeen()[0]; j.Recipe != fix.RecipeRemuxToMKV || j.Replace {
		t.Fatalf("job %+v", j)
	}
}

// Behind an open replace gate, on a library whose originals choice replaces
// (now or once seeding ends), a remux is still published beside the
// original: never by the exchange, never marked to replace later, and its
// original is never offered for deletion.
func TestTheRemuxIsNeverAReplace(t *testing.T) {
	for _, p := range []placement.Preset{placement.ReplaceKeep, placement.WaitOneLink} {
		t.Run(string(p), func(t *testing.T) {
			openGate(t)
			r, _, sw := replaceRig(t, p)
			r.start()
			m := r.film("M", 10)
			m.Remedy = RemedyRemuxToMKV
			if res := r.enqueue(m); res.Queued != 1 {
				t.Fatalf("%+v", res)
			}
			r.until("published", func() bool { recs, _ := r.store.Fixes(); return len(recs) == 1 && recs[0].State == StateDone })
			rec := r.state(r.mustOneID())
			if j := r.jobsSeen()[0]; j.Replace || j.Recipe != fix.RecipeRemuxToMKV {
				t.Fatalf("job %+v", j)
			}
			if len(sw.replaces()) != 0 || rec.LaterReplace != nil || rec.Result == nil || rec.Result.Replaced ||
				!strings.HasSuffix(rec.Result.Sibling, "copy.mkv") {
				t.Fatalf("record %+v result %+v", rec, rec.Result)
			}
			if readFile(t, m.ServerPath) != string(make([]byte, 10)) {
				t.Fatal("the original changed")
			}
			kept, err := r.w.KeptOriginals()
			if err != nil || len(kept) != 0 {
				t.Fatalf("kept originals %+v %v", kept, err)
			}
		})
	}
}

// While the gate is shut a library that replaces acts on nothing, the remux
// included: the originals choice is the owner's, and only a side-by-side
// library writes a copy in this release.
func TestTheRemuxFollowsTheShutGate(t *testing.T) {
	shutGate(t)
	r, _, _ := replaceRig(t, placement.ReplaceKeep)
	r.start()
	m := r.film("M", 10)
	m.Remedy = RemedyRemuxToMKV
	if res := r.enqueue(m); res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != RefusePreset {
		t.Fatalf("%+v", res)
	}
}
