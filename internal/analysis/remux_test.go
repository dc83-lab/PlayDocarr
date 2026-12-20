package analysis_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// A remux analysis probes the file with the remux reader only (never the
// Dolby Vision analyser or the HDR10+ reader) and records the file as it was
// read. "Can be remuxed" is done with an empty refusal; a refusal is done too,
// with the reason; a probe that failed is failed.
func TestARemuxAnalysisRecordsTheFileAndTheRefusal(t *testing.T) {
	r := newRig(t, "ok.ts", "data.ts", "broken.ts")
	r.remuxRefusal["data.ts"] = "stream 2 is of type data; the copy would drop it"
	r.remuxErr["broken.ts"] = errors.New("ffprobe: invalid data found when processing input")
	if res := r.enqueueKind(diagnose.AnalysisRemux, "ok.ts", "data.ts", "broken.ts"); res.Queued != 3 {
		t.Fatalf("%+v", res)
	}
	r.start()
	ok := r.waitState("ok.ts", analysis.StateDone)
	data := r.waitState("data.ts", analysis.StateDone)
	broken := r.waitState("broken.ts", analysis.StateFailed)
	r.hdrMu.Lock()
	hdrCalls := append([]string(nil), r.hdrCalls...)
	r.hdrMu.Unlock()
	if len(r.an.Calls()) != 0 || len(hdrCalls) != 0 {
		t.Fatalf("another reader read a remux file: %v %v", r.an.Calls(), hdrCalls)
	}

	fi, _ := os.Stat(filepath.Join(r.root, "ok.ts"))
	if ok.Kind != diagnose.AnalysisRemux || analysis.KindOf(ok) != diagnose.AnalysisRemux || ok.RemuxRefusal != "" ||
		ok.Size != fi.Size() || !ok.ModTime.Equal(fi.ModTime()) || ok.LocalPath == "" ||
		ok.Summary != nil || ok.Loss != "" || ok.HDR10Plus != 0 || !strings.Contains(ok.Reason, "by copy") {
		t.Fatalf("%+v", ok)
	}
	if data.RemuxRefusal != "stream 2 is of type data; the copy would drop it" ||
		!strings.Contains(data.Reason, "the copy would drop it") || data.Size == 0 || data.Error != "" {
		t.Fatalf("a refusal is an answered question: %+v", data)
	}
	if broken.RemuxRefusal != "" || !strings.Contains(broken.Error, "invalid data") {
		t.Fatalf("%+v", broken)
	}
	// Both answers are still fresh: not read again.
	if res := r.enqueueKind(diagnose.AnalysisRemux, "ok.ts", "data.ts"); res.AlreadyAnalysed != 2 {
		t.Fatalf("%+v", res)
	}
}

// Without a remux reader (no ffprobe) a remux analysis is refused at enqueue
// with the reason, and nothing is recorded or read.
func TestARemuxAnalysisWithoutAReaderIsRefused(t *testing.T) {
	r := newRig(t, "a.ts")
	w := analysis.New(analysis.Config{Store: r.db, Analyse: r.an.analyse, AnalyseHDR10Plus: r.readHDR10Plus,
		Playing: r.play.playing, Roots: []string{r.root}, Scratch: filepath.Join(t.TempDir(), "scratch"),
		ToolsReady: true, Clock: r.clock})
	res, err := w.Enqueue([]analysis.Target{{SourceID: "a.ts", ServerPath: "/srv/a.ts", Kind: diagnose.AnalysisRemux}})
	if err != nil || res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != analysis.RefuseKind ||
		!strings.Contains(res.Refused[0].Reason, "ffprobe") {
		t.Fatalf("%+v %v", res, err)
	}
	if _, ok, _ := r.db.Analysis("a.ts"); ok {
		t.Fatal("a refused kind left a record")
	}
}

// A remux analysis queued while the switch was on and still waiting when the
// server restarts with it off (no reader wired) is never read: it fails with
// the reason, and the probe is not called.
func TestARemuxAnalysisQueuedBeforeTheSwitchWentOffIsNotRead(t *testing.T) {
	r := newRig(t, "a.ts")
	if res := r.enqueueKind(diagnose.AnalysisRemux, "a.ts"); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	pm, err := libpath.ParsePathMap("/srv=" + r.root)
	if err != nil {
		t.Fatal(err)
	}
	r.w = analysis.New(analysis.Config{Store: r.db, Analyse: r.an.analyse, AnalyseHDR10Plus: r.readHDR10Plus,
		Playing: r.play.playing, PathMap: pm, Roots: []string{r.root}, Scratch: filepath.Join(t.TempDir(), "scratch"),
		ToolsReady: true, Clock: r.clock, Logf: t.Logf, Lane: r.lane})
	r.start()
	rec := r.waitState("a.ts", analysis.StateFailed)
	if !strings.Contains(rec.Error, "switched off") || rec.RemuxRefusal != "" {
		t.Fatalf("%+v", rec)
	}
	r.remuxMu.Lock()
	defer r.remuxMu.Unlock()
	if len(r.remuxCalls) != 0 {
		t.Fatalf("the file was probed: %v", r.remuxCalls)
	}
}

// A profile 7 or HDR10+ answer never stands for a remux one, nor the other
// way round: asking for another kind reads the file again, and the new
// record carries nothing of the old one.
func TestARemuxAnalysisIsNeverTakenForAnotherKind(t *testing.T) {
	r := newRig(t, "a.ts")
	r.remuxRefusal["a.ts"] = "container flv: a remux from it is not proved in this version"
	r.enqueue("a.ts")
	r.start()
	r.waitState("a.ts", analysis.StateDone)

	for i, kind := range []string{diagnose.AnalysisRemux, diagnose.AnalysisHDR10Plus, diagnose.AnalysisRemux, diagnose.AnalysisDVProfile7} {
		if res := r.enqueueKind(kind, "a.ts"); res.Queued != 1 {
			t.Fatalf("step %d (%s): %+v", i, kind, res)
		}
		eventually(t, kind+" analysis", func() bool {
			rec := r.record("a.ts")
			return rec.State == analysis.StateDone && analysis.KindOf(rec) == kind
		})
		rec := r.record("a.ts")
		switch kind {
		case diagnose.AnalysisRemux:
			if rec.Summary != nil || rec.Loss != "" || rec.HDR10Plus != 0 || rec.RemuxRefusal == "" {
				t.Fatalf("step %d: %+v", i, rec)
			}
		default:
			if rec.RemuxRefusal != "" {
				t.Fatalf("step %d: the remux refusal was carried over: %+v", i, rec)
			}
		}
	}
}
