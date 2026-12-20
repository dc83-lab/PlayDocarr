package analysis_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

func (r *rig) enqueueKind(kind string, names ...string) analysis.EnqueueResult {
	r.t.Helper()
	var ts []analysis.Target
	for _, n := range names {
		ts = append(ts, analysis.Target{SourceID: n, Title: "title " + n, ServerPath: "/srv/" + n, Kind: kind})
	}
	res, err := r.w.Enqueue(ts)
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

// An HDR10+ analysis reads the file with the HDR10+ reader (never the Dolby
// Vision analyser), records the file as it was read, says which kind of
// analysis it is and counts the messages.
func TestAnHDR10PlusAnalysisCountsTheMessages(t *testing.T) {
	r := newRig(t, "plus.mkv", "none.mkv")
	r.hdr10Plus["plus.mkv"] = 240
	if res := r.enqueueKind(diagnose.AnalysisHDR10Plus, "plus.mkv", "none.mkv"); res.Queued != 2 {
		t.Fatalf("%+v", res)
	}
	r.start()
	r.waitState("none.mkv", analysis.StateDone)
	plus, none := r.record("plus.mkv"), r.record("none.mkv")
	if len(r.an.Calls()) != 0 {
		t.Fatalf("the Dolby Vision analyser read an HDR10+ file: %v", r.an.Calls())
	}
	if plus.Kind != diagnose.AnalysisHDR10Plus || analysis.KindOf(plus) != diagnose.AnalysisHDR10Plus ||
		plus.HDR10Plus != 240 || plus.SEIMessages != 3 || plus.Summary != nil || plus.Loss != "" ||
		!strings.Contains(plus.Reason, "240 HDR10+") {
		t.Fatalf("%+v", plus)
	}
	fi, _ := os.Stat(filepath.Join(r.root, "plus.mkv"))
	if plus.Size != fi.Size() || !plus.ModTime.Equal(fi.ModTime()) || plus.LocalPath == "" {
		t.Fatalf("the file as it was read must be recorded: %+v", plus)
	}
	if none.HDR10Plus != 0 || none.State != analysis.StateDone || !strings.Contains(none.Reason, "nothing to remove") {
		t.Fatalf("%+v", none)
	}
	// Still fresh: not read again.
	if res := r.enqueueKind(diagnose.AnalysisHDR10Plus, "plus.mkv"); res.AlreadyAnalysed != 1 {
		t.Fatalf("%+v", res)
	}
}

// A profile 7 result never stands for an HDR10+ one (or the other way
// round): asking for the other kind reads the file again.
func TestAnAnalysisOfAnotherKindIsNotReused(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.enqueue("a.mkv")
	r.start()
	if rec := r.waitState("a.mkv", analysis.StateDone); analysis.KindOf(rec) != diagnose.AnalysisDVProfile7 {
		t.Fatalf("a record without a kind is a profile 7 analysis: %+v", rec)
	}
	if res := r.enqueueKind(diagnose.AnalysisDVProfile7, "a.mkv"); res.AlreadyAnalysed != 1 {
		t.Fatalf("the same kind spelled out: %+v", res)
	}
	if res := r.enqueueKind(diagnose.AnalysisHDR10Plus, "a.mkv"); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	eventually(t, "the HDR10+ analysis", func() bool {
		rec := r.record("a.mkv")
		return rec.State == analysis.StateDone && rec.Kind == diagnose.AnalysisHDR10Plus
	})
	if rec := r.record("a.mkv"); rec.Summary != nil || rec.Loss != "" {
		t.Fatalf("the profile 7 result was carried over: %+v", rec)
	}
}

// An unknown kind, or an HDR10+ analysis on a worker without the reader, is
// refused and nothing is read.
func TestAnAnalysisKindTheWorkerCannotDoIsRefused(t *testing.T) {
	r := newRig(t, "a.mkv")
	if res := r.enqueueKind("audio_loudness", "a.mkv"); res.Queued != 0 || len(res.Refused) != 1 ||
		res.Refused[0].Code != analysis.RefuseKind {
		t.Fatalf("%+v", res)
	}
	w := analysis.New(analysis.Config{Store: r.db, Analyse: r.an.analyse, Playing: r.play.playing,
		Roots: []string{r.root}, Scratch: filepath.Join(t.TempDir(), "scratch"), ToolsReady: true, Clock: r.clock})
	res, err := w.Enqueue([]analysis.Target{{SourceID: "a.mkv", ServerPath: "/srv/a.mkv", Kind: diagnose.AnalysisHDR10Plus}})
	if err != nil || res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != analysis.RefuseKind {
		t.Fatalf("%+v %v", res, err)
	}
	if _, ok, _ := r.db.Analysis("a.mkv"); ok {
		t.Fatal("a refused kind left a record")
	}
}
