package diagnose

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/dovi"
)

func p7file(source string) File {
	f := file(Video{Codec: "hevc", DVProfile: 7, DVEnhancementLayer: true, DVCompatID: 6}, Audio{Codec: "ac3"})
	f.ItemID, f.SourceID, f.Title = "i-"+source, source, source
	return f
}

func TestAnalysisSettlesTheProfile7Remedy(t *testing.T) {
	results, _ := Report([]File{p7file("mel"), p7file("fel"), p7file("unknown"), p7file("none")}, dev)
	found := map[string]Analysed{
		"mel":     {dovi.LossNone, "the enhancement layer is minimal (MEL): it carries no picture data"},
		"fel":     {dovi.LossPicture, "the enhancement layer is full (FEL): it carries picture data that profile 8.1 cannot keep"},
		"unknown": {dovi.LossUnknown, "the tool did not say"},
	}
	ApplyAnalyses(results, func(f File) (Analysed, bool) { a, ok := found[f.SourceID]; return a, ok })
	sum := Summarize(results)

	want := map[string]string{"mel": RemedyLossless, "fel": RemedyLossy, "unknown": RemedyNeedsCheck, "none": RemedyNeedsCheck}
	for _, r := range results {
		f := codes(r)[FindingDVProfile7]
		if f.Remedy != want[r.File.SourceID] {
			t.Fatalf("%s: remedy %s, want %s", r.File.SourceID, f.Remedy, want[r.File.SourceID])
		}
		if f.Action != "dv_p7_to_p81" || r.Verdict != NoDirectPlay {
			t.Fatalf("%s: the verdict and the action stay: %+v", r.File.SourceID, r)
		}
		if a, ok := found[r.File.SourceID]; ok && a.Loss != dovi.LossUnknown && !strings.Contains(f.Explain, a.Reason) {
			t.Fatalf("%s: the analysis reason is not shown: %s", r.File.SourceID, f.Explain)
		}
		if r.File.SourceID == "unknown" && !strings.Contains(f.Explain, "ran but could not decide: the tool did not say") {
			t.Fatalf("an analysis without an answer must say it ran: %s", f.Explain)
		}
		if !NeedsAnalysis(r) {
			t.Fatalf("%s: a profile 7 finding is analysable", r.File.SourceID)
		}
	}
	if sum.ByRemedy[RemedyLossless] != 1 || sum.ByRemedy[RemedyLossy] != 1 || sum.ByRemedy[RemedyNeedsCheck] != 2 {
		t.Fatalf("summary does not follow: %v", sum.ByRemedy)
	}
}

func TestAWithdrawnRemedyStaysWithdrawnAfterAnalysis(t *testing.T) {
	f := p7file("seen")
	p := dev
	p.MatchClients = []string{"App"}
	results, _ := Report([]File{f}, p, Observation{Client: "App", ClientVersion: "1", ItemID: f.ItemID,
		SourceID: f.SourceID, Method: "DirectPlay", LastSeen: time.Now()})
	ApplyAnalyses(results, func(File) (Analysed, bool) { return Analysed{dovi.LossNone, "minimal"}, true })
	if got := codes(results[0])[FindingDVProfile7]; got.Remedy != RemedyNone || got.Action != "" {
		t.Fatalf("analysis revived a withdrawn remedy: %+v", got)
	}
	if NeedsAnalysis(results[0]) {
		t.Fatal("a withdrawn finding is not worth analysing")
	}
}
