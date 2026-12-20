package fixqueue

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// What the *arr's stream data is compared with: the file that a replace, or
// its undo, put under the managed name.

var testMedia = fix.MediaPair{
	Original: fix.MediaFacts{Size: 10, VideoCodec: "hevc", Range: "HDR10Plus", HDR10PlusRead: true},
	Copy:     fix.MediaFacts{Size: 17, VideoCodec: "hevc", Range: "HDR10", HDR10PlusRead: true},
}

// mediaRun is verifiedRun whose result holds the streams of both files.
func mediaRun(ctx context.Context, j fix.Job) (fix.Result, error) {
	res, err := verifiedRun(ctx, j)
	m := testMedia
	res.Media = &m
	return res, err
}

func (r *rig) oneDone() Record {
	r.t.Helper()
	r.until("done", func() bool { recs, _ := r.store.Fixes(); return len(recs) == 1 && recs[0].State == StateDone })
	r.w.WaitRescans()
	return r.state(r.mustOneID())
}

func TestAReplaceAsksAboutTheCopyAndItsUndoAboutTheOriginal(t *testing.T) {
	openGate(t)
	r, _, _ := replaceRig(t, placement.ReplaceKeep)
	r.run = mediaRun
	r.rescanFn = func(a RescanAsk) *ArrRescan {
		out := answer("mismatch", "not_reread", a.Path)(a)
		out.StreamData, out.Differences = "differs", []ArrDifference{{What: "size", Arr: "10 bytes", File: "17 bytes"}}
		return out
	}
	r.start()
	r.enqueue(r.film("A", 10))
	rec := r.oneDone()
	asked, told := r.rescans()
	if len(asked) != 1 || asked[0].Event != RescanAfterFix || asked[0].File == nil || !reflect.DeepEqual(*asked[0].File, testMedia.Copy) {
		t.Fatalf("after the replace: %+v", asked)
	}
	// Old stream data is a warning on the fix and told; the fix stays done.
	if rec.State != StateDone || !rec.ArrRescan.Warning() || rec.ArrRescan.StreamData != "differs" || len(rec.ArrRescan.Differences) != 1 || len(told) != 1 {
		t.Fatalf("recorded %+v, told %d", rec.ArrRescan, len(told))
	}
	r.setRescan(answer("ok", "", ""))
	r.clk.Advance(time.Minute)
	if _, _, err := r.w.Undo(rec.ID); err != nil {
		t.Fatal(err)
	}
	asked, _ = r.rescans()
	if len(asked) != 1 || asked[0].Event != RescanAfterUndo || asked[0].File == nil || !reflect.DeepEqual(*asked[0].File, testMedia.Original) {
		t.Fatalf("after the undo: %+v", asked)
	}
}

// A copy beside its original leaves the managed file as it was: nothing to
// compare, after the fix and after its undo. The same copy that later takes
// the original's place is compared.
func TestOnlyAReplacedFileIsCompared(t *testing.T) {
	r, id, turn, _ := laterRig(t)
	rec := r.state(id)
	if f := placedFile(rec, RescanAfterFix); f != nil {
		t.Fatalf("side by side: %+v", f)
	}
	if f := placedFile(rec, RescanAfterUndo); f != nil {
		t.Fatalf("its undo: %+v", f)
	}
	m := testMedia
	rec.Result.Media = &m
	if err := r.store.SaveFix(rec); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(r.scratch, "torrent-A.mkv"))
	r.setRescan(answer("ok", "", ""))
	r.setSeeding(func(seeding.File) seeding.Answer { return seeding.Answer{} })
	turn()
	if got := turn(); len(got) != 1 {
		t.Fatalf("not replaced: %v", got)
	}
	asked, _ := r.rescans()
	if len(asked) != 1 || asked[0].Event != RescanAfterReplace || asked[0].File == nil || !reflect.DeepEqual(*asked[0].File, testMedia.Copy) {
		t.Fatalf("after the later replace: %+v", asked)
	}
}

func TestAFixWithoutStoredStreamsIsComparedByItsSize(t *testing.T) {
	rec := Record{AnalysedSize: 10, CopyBytes: 17, Result: &fix.Result{Replaced: true}}
	for event, size := range map[string]int64{RescanAfterFix: 17, RescanAfterReplace: 17, RescanAfterUndo: 10} {
		if f := placedFile(rec, event); f == nil || !reflect.DeepEqual(*f, fix.MediaFacts{Size: size}) {
			t.Errorf("%s: %+v", event, f)
		}
	}
}

// The undo came while the replace's rescan ran: what it compared the *arr
// with is no longer there, so its answer is neither stored nor told, also
// when it comes back before the undo's own.
func TestAReplaceRescanAnsweredAfterTheUndoIsDropped(t *testing.T) {
	openGate(t)
	r, _, _ := replaceRig(t, placement.ReplaceKeep)
	r.run = mediaRun
	r.start()
	r.enqueue(r.film("A", 10))
	rec := r.oneDone()
	r.setRescan(nil)
	if _, _, err := r.w.Undo(rec.ID); err != nil {
		t.Fatal(err)
	}
	ask := RescanAsk{FixID: rec.ID, Event: RescanAfterFix, Path: rec.LocalPath, File: &testMedia.Copy, AskedAt: r.clk.Now()}
	r.w.recordRescan(ask, *answer("mismatch", "not_reread", ask.Path)(ask))
	if _, told := r.rescans(); len(told) != 0 || r.state(rec.ID).ArrRescan != nil {
		t.Fatalf("stored %+v, told %d", r.state(rec.ID).ArrRescan, len(told))
	}
}

// A replace that a restart carries into its fix keeps the streams stored
// with the candidate.
func TestReplayKeepsTheStreamsOfBothFiles(t *testing.T) {
	openGate(t)
	r, j, sw := replaceRig(t, placement.ReplaceKeep)
	r.rescanFn = answer("ok", "", "")
	target := r.film("A", 10)
	orig := target.ServerPath
	partial, _ := fix.PartialPath(orig, "a-1")
	held, quarantine := swap.Names(orig, "a-1")
	m := testMedia
	r.store.SaveFix(Record{ID: "a", Batch: "b", SourceID: target.SourceID, ServerPath: orig, LocalPath: orig, Remedy: RemedyHDR10PlusToHDR10,
		State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now, Partial: partial,
		AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime,
		Candidate: &fix.Candidate{Sibling: orig, Partial: partial, Media: &m}})
	j.Save(swap.Record{JobID: "a-1", Op: swap.OpReplace, Path: orig, Converted: partial, Retention: held, Quarantine: quarantine,
		State: swap.StateExchanged})
	sw.resume = func(p swap.Record) (swap.Record, error) { p.State = swap.StateDone; return p, nil }
	r.start()
	rec := r.oneDone()
	asked, _ := r.rescans()
	if rec.Result.Media == nil || len(asked) != 1 || asked[0].File == nil || !reflect.DeepEqual(*asked[0].File, testMedia.Copy) {
		t.Fatalf("result %+v, asked %+v", rec.Result, asked)
	}
}
