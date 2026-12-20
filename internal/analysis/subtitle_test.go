package analysis_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// A subtitle analysis probes the file with the subtitle reader only and
// records the file as it was read. An eligible track is done with an empty
// refusal, and promises no more than the check of the SRT when it is made; a
// refusal is done too, with the reason; a probe that failed is failed.
func TestASubtitleAnalysisRecordsTheFileAndTheRefusal(t *testing.T) {
	r := newRig(t, "ok.mkv", "two.mkv", "broken.mkv")
	r.subRefusal["two.mkv"] = "the file has 2 ASS/SSA subtitle tracks and none is shown by default, so which one to convert is not known"
	r.subErr["broken.mkv"] = errors.New("ffprobe: invalid data found when processing input")
	if res := r.enqueueKind(diagnose.AnalysisSubtitle, "ok.mkv", "two.mkv", "broken.mkv"); res.Queued != 3 {
		t.Fatalf("%+v", res)
	}
	r.start()
	ok := r.waitState("ok.mkv", analysis.StateDone)
	two := r.waitState("two.mkv", analysis.StateDone)
	broken := r.waitState("broken.mkv", analysis.StateFailed)
	r.audioMu.Lock()
	audioCalls := append([]string(nil), r.audioCalls...)
	r.audioMu.Unlock()
	r.remuxMu.Lock()
	remuxCalls := append([]string(nil), r.remuxCalls...)
	r.remuxMu.Unlock()
	if len(r.an.Calls()) != 0 || len(audioCalls) != 0 || len(remuxCalls) != 0 {
		t.Fatalf("another reader read a subtitle file: %v %v %v", r.an.Calls(), audioCalls, remuxCalls)
	}
	if ok.Kind != diagnose.AnalysisSubtitle || ok.SubtitleRefusal != "" || ok.Size == 0 || ok.LocalPath == "" ||
		ok.AudioRefusal != "" || !strings.Contains(ok.Reason, "checked cue by cue against it when it is made") ||
		strings.Contains(ok.Reason, "proved") {
		t.Fatalf("%+v", ok)
	}
	if two.SubtitleRefusal != r.subRefusal["two.mkv"] || !strings.Contains(two.Reason, "may not be made") || two.Error != "" {
		t.Fatalf("a refusal is an answered question: %+v", two)
	}
	if broken.SubtitleRefusal != "" || !strings.Contains(broken.Error, "invalid data") {
		t.Fatalf("%+v", broken)
	}
}

// Without a subtitle reader (the sidecar switched off, or no ffprobe) a
// subtitle analysis is refused at enqueue with the reason.
func TestASubtitleAnalysisWithoutAReaderIsRefused(t *testing.T) {
	r := newRig(t, "a.mkv")
	w := analysis.New(analysis.Config{Store: r.db, Analyse: r.an.analyse, Playing: r.play.playing, Roots: []string{r.root},
		Scratch: filepath.Join(t.TempDir(), "scratch"), ToolsReady: true, Clock: r.clock})
	res, err := w.Enqueue([]analysis.Target{{SourceID: "a.mkv", ServerPath: "/srv/a.mkv", Kind: diagnose.AnalysisSubtitle}})
	if err != nil || res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != analysis.RefuseKind ||
		!strings.Contains(res.Refused[0].Reason, "PLAYDOCARR_SRT_FIX") || !strings.Contains(res.Refused[0].Reason, "subtitle analysis") {
		t.Fatalf("%+v %v", res, err)
	}
}
