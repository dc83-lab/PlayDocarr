package diagnose

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// hdr10PlusDev refuses plain HDR10+ and plays HDR10: an HDR10+ file there
// offers the HDR10+ to HDR10 fix.
var hdr10PlusDev = func() Profile {
	p := dev
	p.RefusedRangeTypes = []string{"HDR10Plus"}
	return p
}()

func hdrFinding(r Result) Finding { return codes(r)[FindingHDRRangeType] }

// OfferFixes settles each gate's finding against what holds now, the same
// way for every entry of the table: made before this version, then off, then
// a current refusal; first reason wins.
func TestOfferFixesSettlesEveryGate(t *testing.T) {
	ts := tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"})
	ts.SourceID = "ts"
	hdr := file(Video{Codec: "hevc", Range: "HDR10Plus"}, Audio{Codec: "ac3"})
	hdr.SourceID = "hdr"
	remux, plus := Diagnose(ts, dev), Diagnose(hdr10Plus(hdr), hdr10PlusDev)
	if f := hdrFinding(plus); f.Remedy != RemedyLossless || f.Action != ActionHDR10PlusToHDR10 {
		t.Fatalf("the HDR10+ file should offer its fix before the gate: %+v", plus.Findings)
	}
	before := Diagnose(ts, dev)
	before.Findings[0].Explain = explainRemuxBefore
	refuse := func(File) string { return "the analysis says no" }
	none := func(File) string { return "" }
	// An HDR10+ gate with a refusal: the table's machinery, though the
	// shipped HDR10+ entry has none.
	hdrRefusing := func(on bool) Gate { g := HDR10PlusGate(on); g.Refusal = refuse; return g }

	for name, c := range map[string]struct {
		r       Result
		gate    Gate
		of      func(Result) Finding
		explain string // "" = the fix stays offered
	}{
		"remux on":                          {remux, RemuxGate(true, nil), remuxOf, ""},
		"remux on, analysis can remux":      {remux, RemuxGate(true, none), remuxOf, ""},
		"remux off":                         {remux, RemuxGate(false, nil), remuxOf, ExplainRemuxOff},
		"remux on, refused":                 {remux, RemuxGate(true, refuse), remuxOf, ExplainRemuxRefused("the analysis says no")},
		"remux off, refused":                {remux, RemuxGate(false, refuse), remuxOf, ExplainRemuxOff},
		"remux before":                      {before, RemuxGate(true, nil), remuxOf, ExplainRemuxOldReport},
		"remux before, off":                 {before, RemuxGate(false, refuse), remuxOf, ExplainRemuxOldReport},
		"HDR10+ on":                         {plus, HDR10PlusGate(true), hdrFinding, ""},
		"HDR10+ off":                        {plus, HDR10PlusGate(false), hdrFinding, ExplainHDR10PlusOff},
		"HDR10+ on, refused":                {plus, hdrRefusing(true), hdrFinding, "the analysis says no"},
		"HDR10+ off, refused":               {plus, hdrRefusing(false), hdrFinding, ExplainHDR10PlusOff},
		"HDR10+ on, no history to mistake":  {withExplain(plus, ""), HDR10PlusGate(true), hdrFinding, ""},
		"a remux finding, the HDR10+ gate":  {remux, HDR10PlusGate(false), remuxOf, ""},
		"an HDR10+ finding, the remux gate": {plus, RemuxGate(false, refuse), hdrFinding, ""},
	} {
		rs := []Result{c.r}
		rs[0].Findings = slices.Clone(c.r.Findings)
		OfferFixes(rs, []Gate{c.gate})
		f := c.of(rs[0])
		if c.explain == "" {
			if f.Remedy != RemedyLossless || f.Action == "" || AnalysisKind(rs[0]) == "" {
				t.Errorf("%s: %+v", name, f)
			}
			continue
		}
		if f.Remedy != RemedyReportOnly || f.Action != "" || f.Explain != c.explain ||
			AnalysisKind(rs[0]) != "" || Choose(rs[0]).Recommended.Class != RouteKeep {
			t.Errorf("%s: %+v", name, f)
		}
		if NeedsAnalysis(rs[0]) {
			t.Errorf("%s: still waits for an analysis", name)
		}
	}
}

// hdr10Plus is f with an HDR10+ range and no Dolby Vision.
func hdr10Plus(f File) File {
	v := *f.Video
	v.Range, v.DVProfile = "HDR10Plus", 0
	f.Video = &v
	return f
}

// withExplain is r with its HDR finding's explanation replaced.
func withExplain(r Result, explain string) Result {
	r.Findings = slices.Clone(r.Findings)
	for i := range r.Findings {
		if r.Findings[i].Code == FindingHDRRangeType {
			r.Findings[i].Explain = explain
		}
	}
	return r
}

// A finding no gate names is never touched, whatever the table says: the
// profile 7 fix, a report-only HDR finding of another kind (HDR10+ on a
// device that refuses HDR10 too), a video codec finding.
func TestOfferFixesTouchesNoOtherFinding(t *testing.T) {
	both := dev
	both.RefusedRangeTypes = []string{"HDR10Plus", "HDR10"}
	hdr := hdr10Plus(file(Video{Codec: "hevc"}, Audio{Codec: "ac3"}))
	vp9 := file(Video{Codec: "vp9"}, Audio{Codec: "ac3"})
	rs := []Result{Diagnose(p7file("p7"), dev), Diagnose(hdr, both), Diagnose(vp9, dev)}
	want := make([][]Finding, len(rs))
	for i := range rs {
		want[i] = slices.Clone(rs[i].Findings)
	}
	off := []Gate{RemuxGate(false, func(File) string { return "no" }), HDR10PlusGate(false)}
	OfferFixes(rs, off)
	for i := range rs {
		if !reflect.DeepEqual(rs[i].Findings, want[i]) {
			t.Errorf("result %d changed: %+v → %+v", i, want[i], rs[i].Findings)
		}
	}
	if f := hdrFinding(rs[1]); f.Remedy != RemedyReportOnly || !strings.Contains(f.Explain, "re-encode") {
		t.Fatalf("the re-encode finding: %+v", f)
	}
	// Both gates in one table, both off: each settles its own finding.
	ts := tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"})
	mixed := []Result{Diagnose(ts, dev), Diagnose(hdr10Plus(file(Video{Codec: "hevc"}, Audio{Codec: "ac3"})), hdr10PlusDev)}
	OfferFixes(mixed, off)
	if remuxOf(mixed[0]).Explain != ExplainRemuxOff || hdrFinding(mixed[1]).Explain != ExplainHDR10PlusOff {
		t.Fatalf("mixed: %+v %+v", mixed[0].Findings, mixed[1].Findings)
	}
}
