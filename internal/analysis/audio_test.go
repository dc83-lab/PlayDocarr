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

// An audio analysis probes the file with the audio reader only (never the
// Dolby Vision analyser, the HDR10+ reader or the remux probe) and records
// the file as it was read. "A track can be added" is done with an empty
// refusal; a refusal is done too, with the reason; a probe that failed is
// failed.
func TestAnAudioAnalysisRecordsTheFileAndTheRefusal(t *testing.T) {
	r := newRig(t, "ok.mkv", "aac.mkv", "broken.mkv")
	r.audioRefusal["aac.mkv"] = "aac: adding a track from it is not proved in this version"
	r.audioErr["broken.mkv"] = errors.New("ffprobe: invalid data found when processing input")
	if res := r.enqueueKind(diagnose.AnalysisAudio, "ok.mkv", "aac.mkv", "broken.mkv"); res.Queued != 3 {
		t.Fatalf("%+v", res)
	}
	r.start()
	ok := r.waitState("ok.mkv", analysis.StateDone)
	aac := r.waitState("aac.mkv", analysis.StateDone)
	broken := r.waitState("broken.mkv", analysis.StateFailed)
	r.hdrMu.Lock()
	hdrCalls := append([]string(nil), r.hdrCalls...)
	r.hdrMu.Unlock()
	r.remuxMu.Lock()
	remuxCalls := append([]string(nil), r.remuxCalls...)
	r.remuxMu.Unlock()
	if len(r.an.Calls()) != 0 || len(hdrCalls) != 0 || len(remuxCalls) != 0 {
		t.Fatalf("another reader read an audio file: %v %v %v", r.an.Calls(), hdrCalls, remuxCalls)
	}

	fi, _ := os.Stat(filepath.Join(r.root, "ok.mkv"))
	if ok.Kind != diagnose.AnalysisAudio || analysis.KindOf(ok) != diagnose.AnalysisAudio || ok.AudioRefusal != "" ||
		ok.Size != fi.Size() || !ok.ModTime.Equal(fi.ModTime()) || ok.LocalPath == "" ||
		ok.Summary != nil || ok.Loss != "" || ok.HDR10Plus != 0 || ok.RemuxRefusal != "" ||
		!strings.Contains(ok.Reason, "can be added") {
		t.Fatalf("%+v", ok)
	}
	if aac.AudioRefusal != "aac: adding a track from it is not proved in this version" ||
		!strings.Contains(aac.Reason, "not proved in this version") || aac.Size == 0 || aac.Error != "" {
		t.Fatalf("a refusal is an answered question: %+v", aac)
	}
	if broken.AudioRefusal != "" || !strings.Contains(broken.Error, "invalid data") {
		t.Fatalf("%+v", broken)
	}
	// Both answers are still fresh: not read again.
	if res := r.enqueueKind(diagnose.AnalysisAudio, "ok.mkv", "aac.mkv"); res.AlreadyAnalysed != 2 {
		t.Fatalf("%+v", res)
	}
	// A changed file is read again.
	if err := os.WriteFile(filepath.Join(r.root, "ok.mkv"), []byte("a longer media file now"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := r.enqueueKind(diagnose.AnalysisAudio, "ok.mkv"); res.Queued != 1 {
		t.Fatalf("a changed file: %+v", res)
	}
}

// Without an audio reader (no ffprobe) an audio analysis is refused at
// enqueue with the reason, and nothing is recorded or read.
func TestAnAudioAnalysisWithoutAReaderIsRefused(t *testing.T) {
	r := newRig(t, "a.mkv")
	w := analysis.New(analysis.Config{Store: r.db, Analyse: r.an.analyse, AnalyseHDR10Plus: r.readHDR10Plus,
		AnalyseRemux: r.readRemux, Playing: r.play.playing, Roots: []string{r.root},
		Scratch: filepath.Join(t.TempDir(), "scratch"), ToolsReady: true, Clock: r.clock})
	res, err := w.Enqueue([]analysis.Target{{SourceID: "a.mkv", ServerPath: "/srv/a.mkv", Kind: diagnose.AnalysisAudio}})
	if err != nil || res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != analysis.RefuseKind ||
		!strings.Contains(res.Refused[0].Reason, "ffprobe") || !strings.Contains(res.Refused[0].Reason, "audio analysis") {
		t.Fatalf("%+v %v", res, err)
	}
	if _, ok, _ := r.db.Analysis("a.mkv"); ok {
		t.Fatal("a refused kind left a record")
	}
}

// An audio analysis still queued when the server restarts without a reader
// is never read: it fails with the reason, and the probe is not called.
func TestAnAudioAnalysisQueuedBeforeTheReaderWentAwayIsNotRead(t *testing.T) {
	r := newRig(t, "a.mkv")
	if res := r.enqueueKind(diagnose.AnalysisAudio, "a.mkv"); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	pm, err := libpath.ParsePathMap("/srv=" + r.root)
	if err != nil {
		t.Fatal(err)
	}
	r.w = analysis.New(analysis.Config{Store: r.db, Analyse: r.an.analyse, AnalyseHDR10Plus: r.readHDR10Plus,
		AnalyseRemux: r.readRemux, Playing: r.play.playing, PathMap: pm, Roots: []string{r.root},
		Scratch: filepath.Join(t.TempDir(), "scratch"), ToolsReady: true, Clock: r.clock, Logf: t.Logf, Lane: r.lane})
	r.start()
	rec := r.waitState("a.mkv", analysis.StateFailed)
	if !strings.Contains(rec.Error, "audio analysis is off") || rec.AudioRefusal != "" {
		t.Fatalf("%+v", rec)
	}
	r.audioMu.Lock()
	defer r.audioMu.Unlock()
	if len(r.audioCalls) != 0 {
		t.Fatalf("the file was probed: %v", r.audioCalls)
	}
}

// A remux, HDR10+ or profile 7 answer never stands for an audio one, nor the
// other way round: asking for another kind reads the file again, and the new
// record carries nothing of the old one.
func TestAnAudioAnalysisIsNeverTakenForAnotherKind(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.audioRefusal["a.mkv"] = "the file already has an E-AC-3 track"
	r.remuxRefusal["a.mkv"] = "already Matroska: nothing to remux"
	r.enqueue("a.mkv")
	r.start()
	r.waitState("a.mkv", analysis.StateDone)

	kinds := []string{diagnose.AnalysisAudio, diagnose.AnalysisRemux, diagnose.AnalysisAudio,
		diagnose.AnalysisHDR10Plus, diagnose.AnalysisAudio, diagnose.AnalysisDVProfile7}
	for i, kind := range kinds {
		if res := r.enqueueKind(kind, "a.mkv"); res.Queued != 1 {
			t.Fatalf("step %d (%s): %+v", i, kind, res)
		}
		eventually(t, kind+" analysis", func() bool {
			rec := r.record("a.mkv")
			return rec.State == analysis.StateDone && analysis.KindOf(rec) == kind
		})
		rec := r.record("a.mkv")
		switch kind {
		case diagnose.AnalysisAudio:
			if rec.Summary != nil || rec.Loss != "" || rec.HDR10Plus != 0 || rec.RemuxRefusal != "" ||
				rec.AudioRefusal != "the file already has an E-AC-3 track" {
				t.Fatalf("step %d: %+v", i, rec)
			}
		default:
			if rec.AudioRefusal != "" {
				t.Fatalf("step %d: the audio refusal was carried over: %+v", i, rec)
			}
		}
	}
	r.audioMu.Lock()
	defer r.audioMu.Unlock()
	if len(r.audioCalls) != 3 {
		t.Fatalf("audio reads: %v", r.audioCalls)
	}
}
