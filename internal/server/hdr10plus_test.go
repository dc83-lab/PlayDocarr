package server

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/dovi"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// hdr10PlusProf refuses plain HDR10+ and plays HDR10.
var hdr10PlusProf = func() diagnose.Profile {
	p := prof
	p.RefusedRangeTypes = []string{"HDR10Plus"}
	return p
}()

// hdr10PlusRig serves a library of two plain HDR10+ files, "plus film" (with
// HDR10+ messages) and "flat film" (the media server says HDR10+, the stream
// carries none), to a profile that refuses HDR10+ and plays HDR10. on sets
// the HDR10+ remedy's switch and tool.
func hdr10PlusRig(t *testing.T, ff *fakeFixer, on bool) *analysisRig {
	t.Helper()
	hdr := func(id, name string) diagnose.File {
		return diagnose.File{ItemID: "i" + id, SourceID: id, Title: name, Kind: diagnose.KindMovie,
			Path: "/srv/media/" + name + "/" + name + ".mkv", Container: "mkv",
			Video: &diagnose.Video{Codec: "hevc", Range: "HDR10Plus"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}
	}
	rig := newRigWithFixWorker(t, "", ff.run,
		func(fc *fixqueue.Config, _ *store.Store) { fc.HDR10PlusOn, fc.HDR10PlusToolReady = on, on },
		func(cfg *Config) {
			cfg.Library = fakeLib{[]diagnose.File{hdr("s-plus", "Plus Film (2024)"), hdr("s-flat", "Flat Film (2024)")}}
			cfg.Profiles = []diagnose.Profile{hdr10PlusProf}
		})
	for _, n := range []string{"Plus Film (2024)", "Flat Film (2024)"} {
		if err := os.MkdirAll(filepath.Join(rig.root, n), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rig.root, n, n+".mkv"), []byte("media "+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return rig
}

func finding(t *testing.T, rep map[string]any, source, code string) map[string]any {
	t.Helper()
	for _, x := range rep["results"].([]any) {
		r := x.(map[string]any)
		if r["file"].(map[string]any)["source_id"] != source {
			continue
		}
		for _, f := range r["findings"].([]any) {
			if fm := f.(map[string]any); fm["code"] == code {
				return fm
			}
		}
	}
	t.Fatalf("no %s finding for %s", code, source)
	return nil
}

// The whole path of the HDR10+ fix while it is on: the report offers it, file
// analysis confirms the metadata, the fix runs the HDR10+ recipe, and a file
// whose stream carries none is refused with the reason.
func TestHDR10PlusFixRoundTrip(t *testing.T) {
	ff := &fakeFixer{}
	rig := hdr10PlusRig(t, ff, true)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)
	if f := finding(t, rep, "s-plus", diagnose.FindingHDRRangeType); f["remedy"] != diagnose.RemedyLossless ||
		f["action"] != diagnose.ActionHDR10PlusToHDR10 || !strings.Contains(f["explain"].(string), "picture unchanged") {
		t.Fatalf("finding: %v", f)
	}
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)

	// Not analysed yet.
	if _, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-plus"]}`); m["queued"] != float64(0) ||
		refusalCodes(m) != RefuseNotLossless {
		t.Fatalf("before analysis: %v", m)
	}
	_, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`)
	if q["queued"] != float64(2) || refusalCodes(q) != "" {
		t.Fatalf("analysis queue: %v", q)
	}
	list := waitDone(t, rig.url, 2)
	for _, x := range list["analyses"].([]any) {
		a := x.(map[string]any)
		want := map[string]float64{"s-plus": 120, "s-flat": 0}[a["source_id"].(string)]
		if a["kind"] != diagnose.AnalysisHDR10Plus || a["summary"] != nil || a["size"] == nil || a["mod_time"] == nil {
			t.Fatalf("analysis: %v", a)
		}
		if got, _ := a["hdr10plus_messages"].(float64); got != want {
			t.Fatalf("messages: %v", a)
		}
	}
	// The Dolby Vision analyser read nothing: every path went to the HDR10+ reader.
	if len(rig.reader.Paths()) != 2 {
		t.Fatalf("reads: %v", rig.reader.Paths())
	}

	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-plus","s-flat"]}`)
	if m["queued"] != float64(1) || refusalCodes(m) != RefuseNotLossless {
		t.Fatalf("fix: %v", m)
	}
	if why := m["refused"].([]any)[0].(map[string]any)["reason"].(string); !strings.Contains(why, "no HDR10+") {
		t.Fatalf("reason: %s", why)
	}
	got := waitFixes(t, rig.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	rec := got["fixes"].([]any)[0].(map[string]any)
	if rec["remedy"] != fixqueue.RemedyHDR10PlusToHDR10 || rec["source_id"] != "s-plus" || rec["approval"] != nil {
		t.Fatalf("record: %v", rec)
	}
	if w := got["worker"].(map[string]any); w["remedies_off"] != nil {
		t.Fatalf("worker: %v", w)
	}
	if jobs := ff.Jobs(); len(jobs) != 1 || jobs[0].Recipe != fix.RecipeHDR10PlusToHDR10 {
		t.Fatalf("jobs: %+v", jobs)
	}

	// The preview names the copy and forecasts its tile as for profile 7.
	resp, p := do(t, "GET", rig.url+"/api/v1/fixes/preview?source_id=s-plus", "", "")
	if resp.StatusCode != 200 || p["copy_name"] != "Plus Film (2024) - direct play.mkv" || p["tile"] == "" || p["default_version"] == "" {
		t.Fatalf("preview: %d %v", resp.StatusCode, p)
	}
}

// Off (the default): the status lists the remedy as off and why; an HDR10+
// file is not read for a fix that cannot run, and a named one is refused with
// the reason.
func TestHDR10PlusFixOffByDefault(t *testing.T) {
	ff := &fakeFixer{}
	rig := hdr10PlusRig(t, ff, false)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)
	_, l := do(t, "GET", rig.url+"/api/v1/fixes", "", "")
	off, _ := l["worker"].(map[string]any)["remedies_off"].([]any)
	if len(off) != 1 || off[0].(map[string]any)["remedy"] != fixqueue.RemedyHDR10PlusToHDR10 ||
		off[0].(map[string]any)["code"] != fixqueue.RemedyOffSwitch {
		t.Fatalf("status: %v", l["worker"])
	}
	// GET /health lists it too, for the clients' help text.
	_, h := do(t, "GET", rig.url+"/api/v1/health", "", "")
	hoff, _ := h["fixes"].(map[string]any)["remedies_off"].([]any)
	if len(hoff) != 1 || hoff[0].(map[string]any)["remedy"] != fixqueue.RemedyHDR10PlusToHDR10 ||
		hoff[0].(map[string]any)["code"] != fixqueue.RemedyOffSwitch {
		t.Fatalf("health: %v", h["fixes"])
	}
	if _, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`); q["queued"] != float64(0) || refusalCodes(q) != "" {
		t.Fatalf("report-wide analysis: %v", q)
	}
	_, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"source_ids":["s-plus"]}`)
	if q["queued"] != float64(0) || refusalCodes(q) != fixqueue.RefuseRemedyOff ||
		!strings.Contains(q["refused"].([]any)[0].(map[string]any)["reason"].(string), fixqueue.EnvHDR10PlusFix) {
		t.Fatalf("named analysis: %v", q)
	}
	if len(rig.reader.Paths()) != 0 {
		t.Fatalf("a file was read: %v", rig.reader.Paths())
	}
}

// fixable reads only an analysis of the kind the file's finding asks for.
func TestFixableNeverMistakesOneAnalysisKindForAnother(t *testing.T) {
	hdr := diagnose.Diagnose(diagnose.File{SourceID: "s", Path: "/srv/a.mkv", Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc", Range: "HDR10Plus"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, hdr10PlusProf)
	p7 := diagnose.Diagnose(diagnose.File{SourceID: "s", Path: "/srv/a.mkv", Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc", DVProfile: 7}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, prof)
	done := func(kind string, n int64) analysis.Record {
		return analysis.Record{SourceID: "s", ServerPath: "/srv/a.mkv", Size: 1, ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), State: analysis.StateDone,
			Kind: kind, HDR10Plus: n, Loss: map[bool]string{true: dovi.LossNone}[kind != diagnose.AnalysisHDR10Plus]}
	}
	for name, c := range map[string]struct {
		x      diagnose.Result
		rec    analysis.Record
		remedy string
	}{
		"HDR10+ analysed":                 {hdr, done(diagnose.AnalysisHDR10Plus, 5), fixqueue.RemedyHDR10PlusToHDR10},
		"HDR10+ analysed, none found":     {hdr, done(diagnose.AnalysisHDR10Plus, 0), ""},
		"HDR10+ file, profile 7 analysis": {hdr, done(diagnose.AnalysisDVProfile7, 0), ""},
		"HDR10+ file, kindless analysis":  {hdr, done("", 0), ""},
		"profile 7, kindless analysis":    {p7, done("", 0), fixqueue.RemedyP7MELToP81},
		"profile 7, HDR10+ analysis":      {p7, done(diagnose.AnalysisHDR10Plus, 5), ""},
	} {
		s := &Server{cfg: Config{Analysis: oneResult{c.rec}}}
		if _, remedy, why := s.fixable(c.x); remedy != c.remedy || (remedy == "" && why == "") {
			t.Errorf("%s: %q %q", name, remedy, why)
		}
	}
}

// The current-evidence rule of the profile 7 fix applies to the HDR10+ fix.
func TestHDR10PlusFixNeedsCurrentEvidence(t *testing.T) {
	s := &Server{cfg: Config{ForecastEnv: "on", Forecasts: &store.Store{}}}
	x := diagnose.Diagnose(diagnose.File{ItemID: "i1", SourceID: "s1", Size: 10, Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc", Range: "HDR10Plus"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, hdr10PlusProf)
	if why := s.lacksEvidence(x, &fixEvidence{}); why != diagnose.ExplainStaticOnly {
		t.Fatalf("rules only: %q", why)
	}
	x.Provenance.Tier = diagnose.TierForecast
	if why := s.lacksEvidence(x, &fixEvidence{}); why != explainNotCurrent {
		t.Fatalf("nothing current: %q", why)
	}
	answer := diagnose.Forecast{ForecastKey: diagnose.ForecastKey{ItemID: "i1", SourceID: "s1", FileSize: 10},
		Transcode: true, Reasons: []string{"VideoRangeTypeNotSupported"}}
	if why := s.lacksEvidence(x, &fixEvidence{forecasts: []diagnose.Forecast{answer}}); why != "" {
		t.Fatalf("a current answer for the range type: %q", why)
	}
}

func TestTheHDR10PlusCopyIsPlannedAsHDR10(t *testing.T) {
	f := diagnose.File{Video: &diagnose.Video{Codec: "hevc", Range: "HDR10Plus"}}
	if plannedRange(f) != "HDR10" || rangeWords("HDR10") != "HDR10" {
		t.Fatalf("%s", plannedRange(f))
	}
	refuses := []forecastTarget{{profile: []byte(`{"CodecProfiles":[{"Type":"Video","Codec":"hevc","Conditions":[` +
		`{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR|HDR10Plus"}]}]}`)}}
	if why := copyFormatProblem(f, refuses); !strings.Contains(why, "the copy would be HDR10,") {
		t.Fatalf("%q", why)
	}
	takes := []forecastTarget{{profile: []byte(`{"CodecProfiles":[{"Type":"Video","Codec":"hevc","Conditions":[` +
		`{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR|HDR10"}]}]}`)}}
	if why := copyFormatProblem(f, takes); why != "" {
		t.Fatalf("%q", why)
	}
}

// oneResult is an Analyser that knows one valid result.
type oneResult struct{ rec analysis.Record }

func (o oneResult) Status() analysis.Status { return analysis.Status{On: true} }
func (o oneResult) Enqueue([]analysis.Target) (analysis.EnqueueResult, error) {
	return analysis.EnqueueResult{}, nil
}
func (o oneResult) Result(id string) (analysis.Record, bool, error) {
	return o.rec, id == o.rec.SourceID, nil
}
func (o oneResult) Records() ([]analysis.Record, error) { return []analysis.Record{o.rec}, nil }
func (o oneResult) Stop() (int, error)                  { return 0, nil }

// The page and the API description carry the HDR10+ remedy: its name, what
// its copy keeps, its switch and the tool it needs.
func TestPageAndSpecCarryTheHDR10PlusFix(t *testing.T) {
	s := srv("")
	defer s.Close()
	for path, wants := range map[string][]string{
		"/app.js": {"hdr10plus_to_hdr10: ['HDR10+ to HDR10'", "only the HDR10+ dynamic metadata is dropped", "remediesOffLine(wk.remedies_off)",
			"PLAYDOCARR_HDR10PLUS_FIX=off", "PLAYDOCARR_HDR10PLUS_TOOL", "b.kind === 'hdr10plus' && b.hdr10plus_messages > 0", "FIXNAME[x.remedy]"},
		"/api/v1/openapi.yaml": {"enum: [dv_p7_mel_to_p81, dv_p7_fel_to_p81, hdr10plus_to_hdr10, remux_to_mkv", "remedies_off:", "enum: [switched_off, tools_missing]",
			"PLAYDOCARR_HDR10PLUS_FIX=off", "PLAYDOCARR_HDR10PLUS_TOOL", "unknown_remedy | remedy_off", "hdr10plus_messages", "action hdr10plus_to_hdr10"},
	} {
		resp, err := http.Get(s.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		for _, want := range wants {
			if !strings.Contains(string(body), want) {
				t.Fatalf("%s does not contain %q", path, want)
			}
		}
	}
}
