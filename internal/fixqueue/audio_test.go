package fixqueue

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/placement"
)

// PLAYDOCARR_AUDIO_FIX is on unless it says off (owner 2026-12-12); anything else stops the start.
func TestAudioEnv(t *testing.T) {
	for v, want := range map[string]bool{"": true, "off": false, "on": true} {
		got, err := AudioEnv(func(k string) string {
			if k == EnvAudioFix {
				return v
			}
			return ""
		})
		if err != nil || got != want {
			t.Errorf("%q: %v %v", v, got, err)
		}
	}
	for _, v := range []string{"yes", "ON", "1", "true"} {
		if _, err := AudioEnv(func(string) string { return v }); err == nil || !strings.Contains(err.Error(), EnvAudioFix) {
			t.Errorf("%q accepted: %v", v, err)
		}
	}
}

// The added track is additive (not lossy), needs no approval of its file,
// runs the added-track recipe, has a name for people and is kept beside the
// original only. No other remedy is additive; only the lossy ones need an
// approval of the file.
func TestTheAddedTrackRemedy(t *testing.T) {
	if Lossy(RemedyAddEAC3Track) || !Additive(RemedyAddEAC3Track) || NeedsApproval(RemedyAddEAC3Track) ||
		recipeFor(RemedyAddEAC3Track) != fix.RecipeAddEAC3 || !known(RemedyAddEAC3Track) || !KeepBothOnly(RemedyAddEAC3Track) {
		t.Fatal("remedy mapping")
	}
	for _, r := range []string{RemedyP7MELToP81, RemedyHDR10PlusToHDR10, RemedyRemuxToMKV} {
		if Additive(r) || NeedsApproval(r) {
			t.Errorf("%s", r)
		}
	}
	if !NeedsApproval(RemedyP7FELToP81) || Additive(RemedyP7FELToP81) {
		t.Error("the lossy remedy")
	}
	if name, explain := RemedyTitle(RemedyAddEAC3Track); name != "A compatible audio track (E-AC-3)" ||
		!strings.Contains(explain, "bit for bit") || !strings.Contains(explain, "made the default") || !strings.Contains(explain, "the original stays") {
		t.Fatalf("%q %q", name, explain)
	}
	if !strings.Contains(approvalRefusal(RemedyP7FELToP81), "loses picture data") {
		t.Fatal("refusal words")
	}
}

// audioRig is a rig whose library is approved for added tracks.
func audioRig(t *testing.T) *rig {
	r := newRig(t)
	r.ps.AddAudioTracks = true
	return r
}

// audioFilm is a target for the added track; nobody approved its file.
func (r *rig) audioFilm(name string) Target {
	a := r.film(name, 10)
	a.Remedy = RemedyAddEAC3Track
	return a
}

func remedyOffOf(st Status, remedy string) *RemedyOff {
	for i := range st.RemediesOff {
		if st.RemediesOff[i].Remedy == remedy {
			return &st.RemediesOff[i]
		}
	}
	return nil
}

// Switched off (PLAYDOCARR_AUDIO_FIX=off), or on without the eac3 encoder: the status
// lists it with the reason, a request is refused with it, and a record that
// reached the store is refused at its turn.
func TestTheAddedTrackOffOrWithoutItsEncoder(t *testing.T) {
	for name, c := range map[string]struct {
		off, noEncoder bool
		code, says     string
	}{
		"switched off":    {true, false, RemedyOffSwitch, EnvAudioFix + "=off"},
		"encoder missing": {false, true, RemedyOffTool, "eac3 encoder"},
	} {
		t.Run(name, func(t *testing.T) {
			r := audioRig(t)
			r.audioOff, r.audioNoEncoder = c.off, c.noEncoder
			r.start()
			off := remedyOffOf(r.w.Status(), RemedyAddEAC3Track)
			if off == nil || off.Code != c.code || !strings.Contains(off.Reason, c.says) {
				t.Fatalf("status %+v", r.w.Status())
			}
			res := r.enqueue(r.audioFilm("A"), r.film("P", 10))
			if res.Queued != 1 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseRemedyOff || res.Refused[0].Reason != off.Reason {
				t.Fatalf("%+v", res)
			}
			r.until("the profile 7 copy published", func() bool {
				recs, _ := r.store.Fixes()
				return len(recs) == 1 && recs[0].State == StateDone
			})
			planted := r.audioFilm("Q")
			r.store.SaveFix(Record{ID: "planted", Batch: "b0", SourceID: planted.SourceID, ServerPath: planted.ServerPath,
				AnalysedSize: planted.AnalysedSize, AnalysedModTime: planted.AnalysedModTime,
				Remedy: RemedyAddEAC3Track, State: StateQueued, QueuedAt: r.clk.now.Add(-time.Hour)})
			r.w.nudge()
			r.until("planted refused", func() bool { return r.state("planted").State == StateRefused })
			if got := r.state("planted"); got.Reason != off.Reason || r.jobCount() != 1 {
				t.Fatalf("%+v, jobs %d", got, r.jobCount())
			}
		})
	}
}

// On, in an approved side-by-side library: queued, run with the added-track
// recipe, published beside the original.
func TestTheAddedTrackRunsWhenOnAndItsLibraryIsApproved(t *testing.T) {
	r := audioRig(t)
	r.start()
	if off := remedyOffOf(r.w.Status(), RemedyAddEAC3Track); off != nil {
		t.Fatalf("status %+v", r.w.Status())
	}
	if res := r.enqueue(r.audioFilm("A")); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	r.until("copy published", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 1 && recs[0].State == StateDone
	})
	if j := r.jobsSeen()[0]; j.Recipe != fix.RecipeAddEAC3 || j.Replace {
		t.Fatalf("job %+v", j)
	}
}

// In an approved library no file needs an approval of its own: a record in
// the queue when this version started runs at its turn, with the approval an
// older build asked for or without one. A lossy fix beside it still needs its
// own.
func TestAQueuedAddedTrackRunsWithOrWithoutAnApprovalOfItsFile(t *testing.T) {
	for name, approval := range map[string]*Approval{"without": nil, "with": {At: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), Loss: "an E-AC-3 track"}} {
		t.Run(name, func(t *testing.T) {
			r := audioRig(t)
			queued, lossy := r.audioFilm("Q"), r.film("L", 10)
			r.store.SaveFix(Record{ID: "queued", Batch: "b0", SourceID: queued.SourceID, ServerPath: queued.ServerPath,
				AnalysedSize: queued.AnalysedSize, AnalysedModTime: queued.AnalysedModTime, Approval: approval,
				Remedy: RemedyAddEAC3Track, State: StateQueued, QueuedAt: r.clk.now.Add(-time.Hour)})
			r.store.SaveFix(Record{ID: "lossy", Batch: "b1", SourceID: lossy.SourceID, ServerPath: lossy.ServerPath,
				AnalysedSize: lossy.AnalysedSize, AnalysedModTime: lossy.AnalysedModTime,
				Remedy: RemedyP7FELToP81, State: StateQueued, QueuedAt: r.clk.now.Add(-time.Hour)})
			r.start()
			r.until("both settled", func() bool {
				return r.state("queued").State == StateDone && r.state("lossy").State == StateRefused
			})
			if got := r.state("lossy"); !strings.Contains(got.Reason, "loses picture data") || r.jobCount() != 1 {
				t.Fatalf("%+v, jobs %d", got, r.jobCount())
			}
		})
	}
}

// A library not approved for added tracks: refused library_not_approved at
// enqueue, and refused again when the worker takes a job whose library's
// approval was withdrawn after it was queued. The other remedies run there.
func TestTheAddedTrackNeedsTheLibrarysApproval(t *testing.T) {
	r := newRig(t) // add_audio_tracks off
	r.start()
	res := r.enqueue(r.audioFilm("A"), r.film("P", 10))
	if res.Queued != 1 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseLibraryNotApproved ||
		!strings.Contains(res.Refused[0].Reason, "not approved for added audio tracks") {
		t.Fatalf("%+v", res)
	}
	r.until("the profile 7 copy published", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 1 && recs[0].State == StateDone
	})
	planted := r.audioFilm("Q")
	r.store.SaveFix(Record{ID: "planted", Batch: "b0", SourceID: planted.SourceID, ServerPath: planted.ServerPath,
		AnalysedSize: planted.AnalysedSize, AnalysedModTime: planted.AnalysedModTime,
		Remedy: RemedyAddEAC3Track, State: StateQueued, QueuedAt: r.clk.now.Add(-time.Hour)})
	r.w.nudge()
	r.until("planted refused", func() bool { return r.state("planted").State == StateRefused })
	if got := r.state("planted"); !strings.Contains(got.Reason, "not approved for added audio tracks") || r.jobCount() != 1 {
		t.Fatalf("%+v, jobs %d", got, r.jobCount())
	}
}

// Behind an open replace gate, on an approved library whose originals choice
// replaces, the added track is still published beside the original: never by
// the exchange, never marked to replace later, and its original is never
// offered for deletion.
func TestTheAddedTrackIsNeverAReplace(t *testing.T) {
	for _, p := range []placement.Preset{placement.ReplaceKeep, placement.WaitOneLink} {
		t.Run(string(p), func(t *testing.T) {
			openGate(t)
			r, _, sw := replaceRig(t, p)
			r.ps.AddAudioTracks = true
			r.start()
			a := r.audioFilm("A")
			if res := r.enqueue(a); res.Queued != 1 {
				t.Fatalf("%+v", res)
			}
			r.until("published", func() bool { recs, _ := r.store.Fixes(); return len(recs) == 1 && recs[0].State == StateDone })
			rec := r.state(r.mustOneID())
			if j := r.jobsSeen()[0]; j.Replace || j.Recipe != fix.RecipeAddEAC3 {
				t.Fatalf("job %+v", j)
			}
			if len(sw.replaces()) != 0 || rec.LaterReplace != nil || rec.Result == nil || rec.Result.Replaced ||
				!strings.HasSuffix(rec.Result.Sibling, "copy.mkv") {
				t.Fatalf("record %+v result %+v", rec, rec.Result)
			}
			if readFile(t, a.ServerPath) != string(make([]byte, 10)) {
				t.Fatal("the original changed")
			}
			kept, err := r.w.KeptOriginals()
			if err != nil || len(kept) != 0 {
				t.Fatalf("kept originals %+v %v", kept, err)
			}
		})
	}
}
