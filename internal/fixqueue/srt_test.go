package fixqueue

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// PLAYDOCARR_SRT_FIX is off unless it says on; anything else stops the start.
func TestSRTEnv(t *testing.T) {
	for v, want := range map[string]bool{"": false, "off": false, "on": true} {
		got, err := SRTEnv(func(k string) string {
			if k == EnvSRTFix {
				return v
			}
			return ""
		})
		if err != nil || got != want {
			t.Errorf("%q: %v %v", v, got, err)
		}
	}
	for _, v := range []string{"yes", "ON", "1", "true"} {
		if _, err := SRTEnv(func(string) string { return v }); err == nil || !strings.Contains(err.Error(), EnvSRTFix) {
			t.Errorf("%q accepted: %v", v, err)
		}
	}
}

// The SRT sidecar is lossy (the styling goes), needs a person's approval,
// runs the sidecar recipe, has a name for people and is kept beside the
// original only.
func TestTheSRTSidecarRemedy(t *testing.T) {
	if !Lossy(RemedySRTSidecar) || Additive(RemedySRTSidecar) || !NeedsApproval(RemedySRTSidecar) ||
		recipeFor(RemedySRTSidecar) != fix.RecipeSRTSidecar || !known(RemedySRTSidecar) || !KeepBothOnly(RemedySRTSidecar) ||
		RecipeOf(RemedySRTSidecar) != fix.RecipeSRTSidecar {
		t.Fatal("remedy mapping")
	}
	if name, explain := RemedyTitle(RemedySRTSidecar); !strings.Contains(name, "SRT") || !strings.Contains(explain, "styling") ||
		!strings.Contains(explain, "the film is not touched") {
		t.Fatalf("%q %q", name, explain)
	}
	if why := approvalRefusal(RemedySRTSidecar); !strings.Contains(why, "loses the subtitles' styling") {
		t.Fatalf("refusal %q", why)
	}
}

// srtFilm is a target for the SRT sidecar, approved by a person.
func (r *rig) srtFilm(name string) Target {
	a := r.film(name, 10)
	a.Remedy = RemedySRTSidecar
	a.Approval = &Approval{At: r.clk.now, Loss: fix.SRTLoss, Client: "web"}
	return a
}

// srtRun publishes `<film>.eng.srt` through the job's publisher from its
// partial, told to the queue before it is written (BeforeClaim), as fix.Run
// does.
func srtRun(_ context.Context, j fix.Job) (fix.Result, error) {
	if j.Recipe != fix.RecipeSRTSidecar || j.Replace || j.BeforeClaim == nil {
		return fix.Result{}, errors.New("not an SRT sidecar job")
	}
	sibling := strings.TrimSuffix(j.Original, filepath.Ext(j.Original)) + ".eng.srt"
	partial, err := fix.PartialPath(sibling, j.ID)
	if err != nil {
		return fix.Result{}, err
	}
	if err := j.BeforeClaim(partial); err != nil {
		return fix.Result{}, err
	}
	if err := os.WriteFile(partial, []byte("1\n00:00:01,000 --> 00:00:02,000\nWords\n\n"), 0o644); err != nil {
		return fix.Result{}, err
	}
	res := fix.Result{Report: verify.Report{Checks: []verify.Check{{Name: verify.CheckSRTCues, OK: true}}}}
	leftover, err := j.Publish(j.ID, partial, sibling, fsops.Identity{})
	if err != nil {
		os.Remove(partial)
		return res, err
	}
	res.Sibling = sibling
	if leftover {
		res.LeftoverPartial = partial
	}
	return res, nil
}

// Switched off (the default): the status lists it with the reason, a request
// is refused with it, and a record that reached the store is refused at its
// turn.
func TestTheSRTSidecarSwitchedOff(t *testing.T) {
	r := newRig(t)
	r.srtOff = true
	r.start()
	off := remedyOffOf(r.w.Status(), RemedySRTSidecar)
	if off == nil || off.Code != RemedyOffSwitch || !strings.Contains(off.Reason, EnvSRTFix+"=on") {
		t.Fatalf("status %+v", r.w.Status())
	}
	res := r.enqueue(r.srtFilm("A"), r.film("P", 10))
	if res.Queued != 1 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseRemedyOff || res.Refused[0].Reason != off.Reason {
		t.Fatalf("%+v", res)
	}
	r.until("the profile 7 copy published", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 1 && recs[0].State == StateDone
	})
	planted := r.srtFilm("Q")
	r.store.SaveFix(Record{ID: "planted", Batch: "b0", SourceID: planted.SourceID, ServerPath: planted.ServerPath,
		AnalysedSize: planted.AnalysedSize, AnalysedModTime: planted.AnalysedModTime, Approval: planted.Approval,
		Remedy: RemedySRTSidecar, State: StateQueued, QueuedAt: r.clk.now.Add(-time.Hour)})
	r.w.nudge()
	r.until("planted refused", func() bool { return r.state("planted").State == StateRefused })
	if got := r.state("planted"); got.Reason != off.Reason || r.jobCount() != 1 {
		t.Fatalf("%+v, jobs %d", got, r.jobCount())
	}
}

// Without a person's approval of the file: refused at enqueue, and a record
// that reached the store is refused at its turn, in words that name the loss.
func TestTheSRTSidecarNeedsAPersonsApproval(t *testing.T) {
	r := newRig(t)
	r.start()
	a := r.srtFilm("A")
	a.Approval = nil
	res := r.enqueue(a)
	if res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseNotApproved ||
		!strings.Contains(res.Refused[0].Reason, "loses the subtitles' styling") {
		t.Fatalf("%+v", res)
	}
	planted := r.film("Q", 10)
	r.store.SaveFix(Record{ID: "planted", Batch: "b0", SourceID: planted.SourceID, ServerPath: planted.ServerPath,
		AnalysedSize: planted.AnalysedSize, AnalysedModTime: planted.AnalysedModTime,
		Remedy: RemedySRTSidecar, State: StateQueued, QueuedAt: r.clk.now.Add(-time.Hour)})
	r.w.nudge()
	r.until("planted refused", func() bool { return r.state("planted").State == StateRefused })
	if got := r.state("planted"); !strings.Contains(got.Reason, "loses the subtitles' styling") || r.jobCount() != 0 {
		t.Fatalf("%+v, jobs %d", got, r.jobCount())
	}
}

// On and approved: run with the sidecar recipe, its partial (the sidecar's,
// as for any copy) recorded before anything is written, published beside the
// film through the journal, then undone to its hidden name and, after the
// library's retention days, purged — exactly as a keep-both copy. The film
// is never touched.
func TestTheSRTSidecarIsPublishedUndoneAndPurgedLikeAKeepBothCopy(t *testing.T) {
	r := newRig(t)
	j := newMemJournal()
	r.journal = j
	r.swapper = &fakeSwapper{j: j, undo: hideOnDisk,
		publish: func(p swap.Record) (swap.Record, error) {
			if err := os.Rename(p.Converted, p.Path); err != nil {
				return p, err
			}
			p.State = swap.StateDone
			return p, nil
		},
		resume: func(p swap.Record) (swap.Record, error) { return p, nil }}
	var partialBefore, partialSeen string
	r.run = func(ctx context.Context, jb fix.Job) (fix.Result, error) {
		recs, _ := r.store.Fixes()
		partialBefore = recs[0].Partial
		inner := jb.BeforeClaim
		jb.BeforeClaim = func(p string) error {
			err := inner(p)
			recs, _ := r.store.Fixes()
			partialSeen = recs[0].Partial
			return err
		}
		return srtRun(ctx, jb)
	}
	r.start()
	film := r.srtFilm("A")
	if res := r.enqueue(film); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	r.until("published", func() bool { recs, _ := r.store.Fixes(); return len(recs) == 1 && recs[0].State == StateDone })
	done := r.state(r.mustOneID())
	sidecar := filepath.Join(filepath.Dir(film.ServerPath), "A.eng.srt")
	if jb := r.jobsSeen()[0]; jb.Recipe != fix.RecipeSRTSidecar || jb.Replace {
		t.Fatalf("job %+v", jb)
	}
	if want, _ := fix.PartialPath(sidecar, done.JobID()); partialBefore != "" || partialSeen != want {
		t.Fatalf("partial recorded %q then %q, want %q", partialBefore, partialSeen, want)
	}
	if done.Result == nil || done.Result.Sibling != sidecar || !present(t, sidecar) {
		t.Fatalf("result %+v", done.Result)
	}
	if got := j.get(done.JobID()); got.Op != swap.OpKeepBoth || got.Path != sidecar || got.State != swap.StateDone {
		t.Fatalf("journal %+v", got)
	}

	r.clk.Advance(time.Minute)
	rec, u, err := r.w.Undo(done.ID)
	if err != nil {
		t.Fatal(err)
	}
	hidden := swap.UndoneName(sidecar, done.JobID())
	if rec.State != StateUndone || u.Op != swap.OpUndoKeepBoth || present(t, sidecar) || !present(t, hidden) {
		t.Fatalf("undo: %+v %+v", rec, u)
	}
	items, err := r.w.PurgePlan()
	if err != nil || len(items) != 1 || items[0].Kind != swap.PurgeUndoneCopy || items[0].Name != hidden || items[0].State != purge.Waiting {
		t.Fatalf("plan %+v %v", items, err)
	}
	r.clk.Advance(14 * day)
	run, err := purgeShown(r.w)
	if err != nil || run.Removed != 1 || present(t, hidden) {
		t.Fatalf("purge %+v %v", run, err)
	}
	if readFile(t, film.ServerPath) != string(make([]byte, 10)) {
		t.Fatal("the film changed")
	}
}

// The track a target names is kept on its record and reaches the job; a
// target that names none leaves the choice to the recipe.
func TestTheSRTSidecarsTrackReachesTheJob(t *testing.T) {
	for _, track := range []*diagnose.SubtitleTrack{nil, {Index: 3, Language: "eng"}} {
		r := newRig(t)
		r.start()
		a := r.srtFilm("A")
		a.SubtitleTrack = track
		if res := r.enqueue(a); res.Queued != 1 {
			t.Fatalf("%+v", res)
		}
		r.until("published", func() bool { recs, _ := r.store.Fixes(); return len(recs) == 1 && recs[0].State == StateDone })
		if j, rec := r.jobsSeen()[0], r.state(r.mustOneID()); !diagnose.SameTrack(j.SubtitleTrack, track) || !diagnose.SameTrack(rec.SubtitleTrack, track) {
			t.Fatalf("asked %+v, job %+v, record %+v", track, j.SubtitleTrack, rec.SubtitleTrack)
		}
	}
}

// Behind an open replace gate, on a library whose originals choice replaces,
// the sidecar is still written beside the film: never by the exchange, never
// marked to replace later, and its film is never offered for deletion.
func TestTheSRTSidecarIsNeverAReplace(t *testing.T) {
	for _, p := range []placement.Preset{placement.ReplaceKeep, placement.WaitOneLink} {
		t.Run(string(p), func(t *testing.T) {
			openGate(t)
			r, _, sw := replaceRig(t, p)
			r.run = srtRun
			r.start()
			a := r.srtFilm("A")
			if res := r.enqueue(a); res.Queued != 1 {
				t.Fatalf("%+v", res)
			}
			r.until("published", func() bool { recs, _ := r.store.Fixes(); return len(recs) == 1 && recs[0].State == StateDone })
			rec := r.state(r.mustOneID())
			if j := r.jobsSeen()[0]; j.Replace || j.Recipe != fix.RecipeSRTSidecar {
				t.Fatalf("job %+v", j)
			}
			if len(sw.replaces()) != 0 || rec.LaterReplace != nil || rec.Result == nil || rec.Result.Replaced ||
				!strings.HasSuffix(rec.Result.Sibling, "A.eng.srt") {
				t.Fatalf("record %+v result %+v", rec, rec.Result)
			}
			if readFile(t, a.ServerPath) != string(make([]byte, 10)) {
				t.Fatal("the film changed")
			}
			if kept, err := r.w.KeptOriginals(); err != nil || len(kept) != 0 {
				t.Fatalf("kept originals %+v %v", kept, err)
			}
		})
	}
}
