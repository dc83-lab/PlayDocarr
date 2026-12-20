package server

import (
	"fmt"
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
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// tsFile is an MPEG-TS file whose streams the rigs' profile plays (HEVC,
// AC-3): only its file type stops direct play.
func tsFile(id, name string) diagnose.File {
	return diagnose.File{ItemID: "i" + id, SourceID: id, Title: name, Kind: diagnose.KindMovie,
		Path: "/srv/media/" + name + "/" + name + ".ts", Container: "ts",
		Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}
}

// writeFilm puts a film's file in its folder under root.
func writeFilm(t *testing.T, root, name, ext string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name+ext)
	if err := os.WriteFile(p, []byte("media "+name), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// remuxRig serves two MPEG-TS films to a profile that plays their streams in
// Matroska only: "TS Film" can be remuxed, "Data Film" carries a data stream
// the copy would drop (the fake reader refuses it). on sets the remux switch.
func remuxRig(t *testing.T, ff *fakeFixer, on bool) *analysisRig {
	t.Helper()
	rig := newRigWithFixWorker(t, "", ff.run,
		func(fc *fixqueue.Config, _ *store.Store) { fc.RemuxOn = on },
		func(cfg *Config) {
			cfg.Library = fakeLib{[]diagnose.File{tsFile("s-ts", "TS Film (2024)"), tsFile("s-data", "Data Film (2024)")}}
		})
	for _, n := range []string{"TS Film (2024)", "Data Film (2024)"} {
		writeFilm(t, rig.root, n, ".ts")
	}
	return rig
}

// The whole path of the remux while it is on: the report offers it, file
// analysis probes the file, the fix runs the remux recipe beside the
// original, and a file the probe refused is refused with its reason.
func TestRemuxFixRoundTrip(t *testing.T) {
	ff := &fakeFixer{}
	rig := remuxRig(t, ff, true)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)
	if f := finding(t, rep, "s-ts", diagnose.FindingContainer); f["remedy"] != diagnose.RemedyLossless ||
		f["action"] != diagnose.ActionRemuxContainer || !strings.Contains(f["explain"].(string), "bit for bit") {
		t.Fatalf("finding: %v", f)
	}
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)

	if _, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-ts"]}`); m["queued"] != float64(0) ||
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
		refusal, _ := a["remux_refusal"].(string)
		if a["kind"] != diagnose.AnalysisRemux || a["size"] == nil || a["mod_time"] == nil ||
			(a["source_id"] == "s-data") != (refusal != "") {
			t.Fatalf("analysis: %v", a)
		}
	}

	// The report now says why the refused file stays as it is, and asks for
	// no analysis of it again; the other file still offers the remux.
	_, again := do(t, "GET", rig.url+"/api/v1/reports/"+repID, "", "")
	if f := finding(t, again, "s-data", diagnose.FindingContainer); f["remedy"] != diagnose.RemedyReportOnly || f["action"] != nil ||
		!strings.Contains(f["explain"].(string), "cannot be remuxed provably: stream 2 is of type data") {
		t.Fatalf("refused file: %v", f)
	}
	if c := choiceOf(t, again, "s-data"); c["recommended"].(map[string]any)["class"] != diagnose.RouteKeep {
		t.Fatalf("refused file's choice: %v", c)
	}
	if f := finding(t, again, "s-ts", diagnose.FindingContainer); f["remedy"] != diagnose.RemedyLossless {
		t.Fatalf("remuxable file: %v", f)
	}
	if _, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"source_ids":["s-data"]}`); q["queued"] != float64(0) ||
		refusalCodes(q) != RefuseNotAnalysable || !strings.Contains(fmt.Sprint(q["refused"]), "type data") {
		t.Fatalf("analysis of the refused file again: %v", q)
	}

	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-ts","s-data"]}`)
	if m["queued"] != float64(1) || refusalCodes(m) != RefuseNotLossless {
		t.Fatalf("fix: %v", m)
	}
	if why := m["refused"].([]any)[0].(map[string]any)["reason"].(string); !strings.Contains(why, "data") {
		t.Fatalf("reason: %s", why)
	}
	got := waitFixes(t, rig.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	rec := got["fixes"].([]any)[0].(map[string]any)
	if rec["remedy"] != fixqueue.RemedyRemuxToMKV || rec["source_id"] != "s-ts" || rec["approval"] != nil {
		t.Fatalf("record: %v", rec)
	}
	if jobs := ff.Jobs(); len(jobs) != 1 || jobs[0].Recipe != fix.RecipeRemuxToMKV || jobs[0].Replace {
		t.Fatalf("jobs: %+v", jobs)
	}

	// The preview names the Matroska copy of the MPEG-TS original.
	resp, p := do(t, "GET", rig.url+"/api/v1/fixes/preview?source_id=s-ts", "", "")
	if resp.StatusCode != 200 || p["copy_name"] != "TS Film (2024) - direct play.mkv" {
		t.Fatalf("preview: %d %v", resp.StatusCode, p)
	}
}

// Off (PLAYDOCARR_REMUX_FIX=off): the status lists the remedy as off and why; no
// file is probed for it, a named one is refused with the reason, and a fix of
// a file analysed some other way is refused with the switch's reason.
func TestRemuxFixSwitchedOff(t *testing.T) {
	ff := &fakeFixer{}
	rig := remuxRig(t, ff, false)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)

	remuxOff := func(list []any) map[string]any {
		for _, x := range list {
			if o := x.(map[string]any); o["remedy"] == fixqueue.RemedyRemuxToMKV {
				return o
			}
		}
		return nil
	}
	_, l := do(t, "GET", rig.url+"/api/v1/fixes", "", "")
	off, _ := l["worker"].(map[string]any)["remedies_off"].([]any)
	if o := remuxOff(off); o == nil || o["code"] != fixqueue.RemedyOffSwitch || !strings.Contains(o["reason"].(string), fixqueue.EnvRemuxFix+"=off") {
		t.Fatalf("status: %v", l["worker"])
	}
	_, h := do(t, "GET", rig.url+"/api/v1/health", "", "")
	hoff, _ := h["fixes"].(map[string]any)["remedies_off"].([]any)
	if o := remuxOff(hoff); o == nil || o["code"] != fixqueue.RemedyOffSwitch {
		t.Fatalf("health: %v", h["fixes"])
	}
	if _, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`); q["queued"] != float64(0) || refusalCodes(q) != "" {
		t.Fatalf("report-wide analysis: %v", q)
	}
	_, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"source_ids":["s-ts"]}`)
	if q["queued"] != float64(0) || refusalCodes(q) != fixqueue.RefuseRemedyOff ||
		!strings.Contains(q["refused"].([]any)[0].(map[string]any)["reason"].(string), fixqueue.EnvRemuxFix) {
		t.Fatalf("named analysis: %v", q)
	}
	if len(rig.reader.Paths()) != 0 {
		t.Fatalf("a file was read: %v", rig.reader.Paths())
	}

	// An analysis that exists anyway (made while the switch was on, say):
	// the fix worker refuses the remedy with the switch's reason.
	if _, err := rig.api.cfg.Analysis.Enqueue([]analysis.Target{{SourceID: "s-ts", ItemID: "is-ts",
		ServerPath: "/srv/media/TS Film (2024)/TS Film (2024).ts", Kind: diagnose.AnalysisRemux}}); err != nil {
		t.Fatal(err)
	}
	waitDone(t, rig.url, 1)
	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-ts"]}`)
	if m["queued"] != float64(0) || refusalCodes(m) != fixqueue.RefuseRemedyOff ||
		!strings.Contains(m["refused"].([]any)[0].(map[string]any)["reason"].(string), fixqueue.EnvRemuxFix) {
		t.Fatalf("fix: %v", m)
	}
	if len(ff.Jobs()) != 0 {
		t.Fatalf("jobs: %+v", ff.Jobs())
	}
}

// choiceOf is the server's choice for one file of a served report.
func choiceOf(t *testing.T, rep map[string]any, source string) map[string]any {
	t.Helper()
	for _, x := range rep["results"].([]any) {
		if r := x.(map[string]any); r["file"].(map[string]any)["source_id"] == source {
			c, _ := r["choice"].(map[string]any)
			return c
		}
	}
	t.Fatalf("no row for %s", source)
	return nil
}

// With the remux off (the default) nothing offers it, to people or agents:
// the report row is report only and says why, the choice is keep, no
// analysis is asked for or awaited, and no plan — a dry run included — holds
// it, even when an analysis made while it was on still answers.
func TestRemuxOffOffersNothing(t *testing.T) {
	pr := newPlanRigWith(t, planRigSetup{analyse: true,
		fixChange: func(fc *fixqueue.Config) { fc.RemuxOn = false },
		change: func(cfg *Config, _ *store.Store) {
			lib := cfg.Library.(fakeLib)
			cfg.Library = fakeLib{append(append([]diagnose.File(nil), lib.files...), tsFile("s-ts", "TS Film (2024)"))}
		}})
	writeFilm(t, pr.root, "TS Film (2024)", ".ts")

	check := func(when string) {
		t.Helper()
		_, rep := do(t, "GET", pr.url+"/api/v1/reports/"+pr.repID, "", "")
		if f := finding(t, rep, "s-ts", diagnose.FindingContainer); f["remedy"] != diagnose.RemedyReportOnly ||
			f["action"] != nil || f["explain"] != diagnose.ExplainRemuxOff {
			t.Fatalf("%s: finding %v", when, f)
		}
		if c := choiceOf(t, rep, "s-ts"); c["recommended"].(map[string]any)["class"] != diagnose.RouteKeep || c["alternative"] != nil {
			t.Fatalf("%s: choice %v", when, c)
		}
		st, m, _ := agentCall(t, pr, "GET", "files/s-ts", "")
		// Never "needed": not_needed, or the state of an analysis that ran anyway.
		if f, _ := m["file"].(map[string]any); st != 200 || f["analysis"] == "needed" ||
			(when == "never analysed" && f["analysis"] != "not_needed") ||
			f["recommended"].(map[string]any)["class"] != diagnose.RouteKeep {
			t.Fatalf("%s: get_file %d %v", when, st, m)
		}
		st, m, _ = agentCall(t, pr, "POST", "plans", `{"device":"`+pr.devID+`","file_ids":["s-ts"],"dry_run":true}`)
		if m["analysis_needed"] != nil || m["code"] == "propose_again_after_analysis" || strings.Contains(fmt.Sprint(m["plan"]), "remux") {
			t.Fatalf("%s: agent dry run %d %v", when, st, m)
		}
		st, dry := call(t, "POST", pr.url+"/api/v1/plans", "", "web",
			fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"untested","dry_run":true}`, pr.devID, pr.repID))
		if st != 200 || itemsBy(t, dry)["s-ts"] != nil {
			t.Fatalf("%s: report-wide dry run %d %v", when, st, dry)
		}
	}
	check("never analysed")
	if len(pr.reader.Paths()) != 2 { // the two profile 7 files only
		t.Fatalf("files read: %v", pr.reader.Paths())
	}
	// An analysis that answers anyway (made while the remux was on, say).
	if _, err := pr.api.cfg.Analysis.Enqueue([]analysis.Target{{SourceID: "s-ts", ItemID: "is-ts",
		ServerPath: "/srv/media/TS Film (2024)/TS Film (2024).ts", Kind: diagnose.AnalysisRemux}}); err != nil {
		t.Fatal(err)
	}
	waitDone(t, pr.url, 3)
	check("analysed before")
}

// A report saved before this version made its container findings with the
// remux's remedy and action but never checked that the file type was the
// only stop: read now, it is report only and says to make a new report, and
// a profile 7 file in such a container is analysed and fixed as a profile 7
// file again.
func TestAReportFromBeforeTheRemuxOffersNone(t *testing.T) {
	rig := remuxRig(t, &fakeFixer{}, true)
	writeFilm(t, rig.root, "P7 Film (2024)", ".ts")
	old := diagnose.Finding{Code: diagnose.FindingContainer, Reason: "container ts is not played by this device",
		Remedy: diagnose.RemedyLossless, Action: diagnose.ActionRemuxContainer,
		Explain: "The streams can be moved into another container without re-encoding."}
	ts := tsFile("s-ts", "TS Film (2024)")
	p7 := tsFile("s-p7", "P7 Film (2024)")
	p7.Video = &diagnose.Video{Codec: "hevc", DVProfile: 7}
	res := []diagnose.Result{diagnose.Diagnose(ts, prof), diagnose.Diagnose(p7, prof)}
	for i := range res {
		for j := range res[i].Findings {
			if res[i].Findings[j].Code == diagnose.FindingContainer {
				res[i].Findings[j] = old
			}
		}
	}
	if diagnose.AnalysisKind(res[1]) != diagnose.AnalysisRemux {
		t.Fatalf("the saved row should look like a remux: %+v", res[1].Findings)
	}
	if err := rig.api.cfg.Reports.SaveReport(Report{ID: "before", CreatedAt: time.Now().UTC(), Profile: prof, Results: res}); err != nil {
		t.Fatal(err)
	}
	_, rep := do(t, "GET", rig.url+"/api/v1/reports/before", "", "")
	for _, id := range []string{"s-ts", "s-p7"} {
		if f := finding(t, rep, id, diagnose.FindingContainer); f["remedy"] != diagnose.RemedyReportOnly ||
			f["explain"] != diagnose.ExplainRemuxOldReport {
			t.Fatalf("%s: %v", id, f)
		}
	}
	if c := choiceOf(t, rep, "s-ts"); c["recommended"].(map[string]any)["class"] != diagnose.RouteKeep {
		t.Fatalf("choice: %v", c)
	}
	if c := choiceOf(t, rep, "s-p7"); c["recommended"].(map[string]any)["finding"] != diagnose.FindingDVProfile7 {
		t.Fatalf("profile 7 choice: %v", c)
	}
	_, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"before","source_ids":["s-ts","s-p7"]}`)
	if q["queued"] != float64(1) || refusalCodes(q) != RefuseNotAnalysable {
		t.Fatalf("analysis: %v", q)
	}
}

// fixable gives the remux only for a remux analysis that found nothing to
// refuse; no other kind of analysis stands in for it, nor it for another.
func TestFixableReadsOnlyARemuxAnalysisForARemux(t *testing.T) {
	ts := diagnose.Diagnose(diagnose.File{SourceID: "s", Path: "/srv/a.ts", Container: "ts",
		Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, prof)
	p7 := diagnose.Diagnose(diagnose.File{SourceID: "s", Path: "/srv/a.ts", Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc", DVProfile: 7}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, prof)
	done := func(kind, refusal string) analysis.Record {
		return analysis.Record{SourceID: "s", ServerPath: "/srv/a.ts", Size: 1, ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			State: analysis.StateDone, Kind: kind, RemuxRefusal: refusal, HDR10Plus: 5,
			Loss: map[bool]string{true: dovi.LossNone}[kind == "" || kind == diagnose.AnalysisDVProfile7]}
	}
	for name, c := range map[string]struct {
		x      diagnose.Result
		rec    analysis.Record
		remedy string
		why    string
	}{
		"remux analysed":                 {ts, done(diagnose.AnalysisRemux, ""), fixqueue.RemedyRemuxToMKV, ""},
		"remux refused by the analysis":  {ts, done(diagnose.AnalysisRemux, "stream 2 is of type data"), "", "stream 2 is of type data"},
		"remux file, profile 7 analysis": {ts, done(diagnose.AnalysisDVProfile7, ""), "", "analyse it first"},
		"remux file, kindless analysis":  {ts, done("", ""), "", "analyse it first"},
		"remux file, HDR10+ analysis":    {ts, done(diagnose.AnalysisHDR10Plus, ""), "", "analyse it first"},
		"profile 7, remux analysis":      {p7, done(diagnose.AnalysisRemux, ""), "", "analyse it first"},
	} {
		s := &Server{cfg: Config{Analysis: oneResult{c.rec}}}
		if _, remedy, why := s.fixable(c.x); remedy != c.remedy || (remedy == "" && !strings.Contains(why, c.why)) {
			t.Errorf("%s: %q %q", name, remedy, why)
		}
	}
}

// The current-evidence rule applies to the remux as to every fix: an answer
// that names the file type supports it. A container finding that is report
// only never hides the evidence check of the fix that does run.
func TestRemuxFixNeedsCurrentEvidence(t *testing.T) {
	s := &Server{cfg: Config{ForecastEnv: "on", Forecasts: &store.Store{}}}
	x := diagnose.Diagnose(diagnose.File{ItemID: "i1", SourceID: "s1", Size: 10, Container: "ts",
		Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, prof)
	if why := s.lacksEvidence(x, &fixEvidence{}); why != diagnose.ExplainStaticOnly {
		t.Fatalf("rules only: %q", why)
	}
	x.Provenance.Tier = diagnose.TierForecast
	if why := s.lacksEvidence(x, &fixEvidence{}); why != explainNotCurrent {
		t.Fatalf("nothing current: %q", why)
	}
	answer := func(reason string) diagnose.Forecast {
		return diagnose.Forecast{ForecastKey: diagnose.ForecastKey{ItemID: "i1", SourceID: "s1", FileSize: 10},
			Transcode: true, Reasons: []string{reason}}
	}
	if why := s.lacksEvidence(x, &fixEvidence{forecasts: []diagnose.Forecast{answer("ContainerNotSupported")}}); why != "" {
		t.Fatalf("a current answer for the file type: %q", why)
	}
	// An answer that names another cause beside the file type: the copy would
	// still not play directly, so nothing supports the remux, not even a
	// playback that was not direct.
	both := answer("ContainerNotSupported")
	both.Reasons = append(both.Reasons, "AudioCodecNotSupported")
	seen := &fixEvidence{forecasts: []diagnose.Forecast{both},
		players: []players.Player{{ID: players.ID("d", "App"), ClientVersion: "1"}},
		obs:     []diagnose.Observation{{ItemID: "i1", SourceID: "s1", DeviceID: "d", Client: "App", ClientVersion: "1", Method: "Transcode"}}}
	if why := s.lacksEvidence(x, seen); why != explainOtherCause {
		t.Fatalf("another cause beside the file type: %q", why)
	}
	seen.forecasts = nil
	if why := s.lacksEvidence(x, seen); why != "" {
		t.Fatalf("a playback that was not direct, no answer against it: %q", why)
	}
	// A playback under the player's current app that names another reason
	// vetoes the remux as an answer would.
	seen.obs[0].Reasons = []string{"ContainerNotSupported", "AudioChannelsNotSupported"}
	if why := s.lacksEvidence(x, seen); why != explainOtherCause {
		t.Fatalf("a current playback names another cause: %q", why)
	}
	// So does the playback the report takes (observedFor), which the current
	// players' list may not show.
	seen.obs = nil
	seen.heard = []diagnose.Observation{{ItemID: "i1", SourceID: "s1", DeviceID: "d", Client: "App", ClientVersion: "1",
		Method: "Transcode", Reasons: []string{"AudioCodecNotSupported"}}}
	if why := s.lacksEvidence(x, seen); why != explainOtherCause {
		t.Fatalf("the report's playback names another cause: %q", why)
	}

	// A profile 7 file in MPEG-TS: the container finding is report only (the
	// profile 7 finding stops direct play too), and the conversion still
	// needs its own current answer.
	p7 := diagnose.Diagnose(diagnose.File{ItemID: "i1", SourceID: "s1", Size: 10, Container: "ts",
		Video: &diagnose.Video{Codec: "hevc", DVProfile: 7}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, prof)
	if f := p7.Findings[0]; f.Code != diagnose.FindingContainer || f.Remedy != diagnose.RemedyReportOnly {
		t.Fatalf("findings: %+v", p7.Findings)
	}
	p7.Provenance.Tier = diagnose.TierForecast
	if why := s.lacksEvidence(p7, &fixEvidence{}); why != explainNotCurrent {
		t.Fatalf("profile 7 in MPEG-TS, nothing current: %q", why)
	}
	if why := s.lacksEvidence(p7, &fixEvidence{forecasts: []diagnose.Forecast{answer("VideoRangeTypeNotSupported")}}); why != "" {
		t.Fatalf("profile 7 in MPEG-TS, a current answer: %q", why)
	}
}

// With forecasts off there is no other evidence check, but the remux, which
// must be the only fix needed, is still refused while the playback a report
// takes names another reason; playback naming the file type alone, or none,
// leaves it alone. An older app version's playback is stale.
func TestRemuxSingleCauseCheckWithForecastsOff(t *testing.T) {
	s := &Server{}
	x := diagnose.Diagnose(diagnose.File{ItemID: "i1", SourceID: "s1", Size: 10, Container: "ts",
		Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, prof)
	seen := func(version string, day int, reasons ...string) diagnose.Observation {
		return diagnose.Observation{ItemID: "i1", SourceID: "s1", DeviceID: "d", Client: "App", ClientVersion: version,
			Method: "Transcode", Reasons: reasons, LastSeen: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)}
	}
	for name, c := range map[string]struct {
		heard []diagnose.Observation
		want  string
	}{
		"nothing seen":            {nil, ""},
		"the file type alone":     {[]diagnose.Observation{seen("2", 2, "ContainerNotSupported")}, ""},
		"no reason given":         {[]diagnose.Observation{seen("2", 2)}, ""},
		"audio too":               {[]diagnose.Observation{seen("2", 2, "ContainerNotSupported", "AudioCodecNotSupported")}, explainOtherCause},
		"audio on an older app":   {[]diagnose.Observation{seen("1", 1, "AudioCodecNotSupported"), seen("2", 2, "ContainerNotSupported")}, ""},
		"another file's playback": {[]diagnose.Observation{func() diagnose.Observation { o := seen("2", 2, "AudioCodecNotSupported"); o.SourceID = "s2"; return o }()}, ""},
	} {
		if why := s.lacksEvidence(x, &fixEvidence{heard: c.heard}); why != c.want {
			t.Errorf("%s: %q", name, why)
		}
	}
}

// With forecasts off, a file that has played directly under the player's
// current app version since the report is not changed, by any fix; a direct
// playback under an older app version of that player is stale and refuses
// nothing.
func TestForecastsOffDirectPlaybackRefusesTheFix(t *testing.T) {
	s := &Server{}
	p := players.Player{ID: players.ID("d", "App"), DeviceID: "d", Client: "App", ClientVersion: "2"}
	played := func(version, method string) *fixEvidence {
		return &fixEvidence{players: []players.Player{p}, obs: []diagnose.Observation{{ItemID: "i1", SourceID: "s1",
			DeviceID: "d", Client: "App", ClientVersion: version, Method: method}}}
	}
	remux := diagnose.Diagnose(diagnose.File{ItemID: "i1", SourceID: "s1", Size: 10, Container: "ts",
		Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, prof)
	p7 := diagnose.Diagnose(diagnose.File{ItemID: "i1", SourceID: "s1", Size: 10, Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc", DVProfile: 7}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, prof)
	for _, x := range []diagnose.Result{remux, p7} {
		if x.Verdict != diagnose.NoDirectPlay {
			t.Fatalf("fixture: %+v", x)
		}
	}
	for name, c := range map[string]struct {
		x    diagnose.Result
		ev   *fixEvidence
		want string
	}{
		"remux, direct on the current app":      {remux, played("2", "DirectPlay"), explainPlayedDirectly},
		"remux, direct on an older app":         {remux, played("1", "DirectPlay"), ""},
		"remux, transcoded on the current app":  {remux, played("2", "Transcode"), ""},
		"remux, no evidence read":               {remux, nil, ""},
		"profile 7, direct on the current app":  {p7, played("2", "DirectPlay"), explainPlayedDirectly},
		"profile 7, direct on an older app":     {p7, played("1", "DirectPlay"), ""},
		"profile 7, another file played direct": {p7, func() *fixEvidence { e := played("2", "DirectPlay"); e.obs[0].SourceID = "s2"; return e }(), ""},
	} {
		if why := s.lacksEvidence(c.x, c.ev); why != c.want {
			t.Errorf("%s: %q", name, why)
		}
	}
}

// Through the API, forecasts off: a remux the report offered is refused when
// one player's current playback names another reason, even though another
// player on a newer app since saw the file type alone — each player is read
// by its own newest app version.
func TestRemuxRefusedByAnotherPlayersCurrentPlayback(t *testing.T) {
	ff := &fakeFixer{}
	var db *store.Store
	rig := newRigWithFixWorker(t, "", ff.run,
		func(fc *fixqueue.Config, _ *store.Store) { fc.RemuxOn = true },
		func(c *Config) {
			db = c.Forecasts.(*store.Store)
			p := prof
			p.MatchClients = []string{"Example TV", "Example Box"}
			c.Library = fakeLib{[]diagnose.File{tsFile("s-ts", "TS Film (2024)")}}
			c.Profiles, c.Observed, c.Players = []diagnose.Profile{p}, db, db
		})
	writeFilm(t, rig.root, "TS Film (2024)", ".ts")
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	if f := finding(t, rep, "s-ts", diagnose.FindingContainer); f["remedy"] != diagnose.RemedyLossless {
		t.Fatalf("finding: %v", f)
	}
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+rep["id"].(string)+`"}`)
	waitDone(t, rig.url, 1)

	day := time.Now().UTC().Add(-48 * time.Hour)
	for _, o := range []diagnose.Observation{
		{DeviceID: "living-room", Device: "Example TV", Client: "Example TV", ClientVersion: "1.0", Method: "Transcode",
			Reasons: []string{"ContainerNotSupported", "VideoRangeTypeNotSupported"}, LastSeen: day},
		{DeviceID: "bedroom", Device: "Example Box", Client: "Example Box", ClientVersion: "5.0", Method: "Transcode",
			Reasons: []string{"ContainerNotSupported"}, LastSeen: day.Add(24 * time.Hour)},
	} {
		o.ItemID, o.SourceID = "is-ts", "s-ts"
		if err := db.SaveObservation(o); err != nil {
			t.Fatal(err)
		}
	}
	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-ts"]}`)
	if m["queued"] != float64(0) || refusalCodes(m) != RefuseNeedsEvidence {
		t.Fatalf("fix: %v", m)
	}
	if why := m["refused"].([]any)[0].(map[string]any)["reason"]; why != explainOtherCause {
		t.Fatalf("reason: %v", why)
	}
	if len(ff.Jobs()) != 0 {
		t.Fatalf("jobs: %+v", ff.Jobs())
	}
}

// A remux copy keeps the original's range type: the copy check asks whether
// each player takes that one, and skips a file whose range type is not known.
func TestTheRemuxCopyKeepsTheOriginalsRange(t *testing.T) {
	f := diagnose.File{Container: "ts", Video: &diagnose.Video{Codec: "hevc", Range: "HDR10"}}
	refuses := []forecastTarget{{profile: []byte(`{"CodecProfiles":[{"Type":"Video","Codec":"hevc","Conditions":[` +
		`{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR"}]}]}`)}}
	if why := copyFormatProblemFor(f, fixqueue.RemedyRemuxToMKV, refuses); !strings.Contains(why, "keeps this file's HDR type (HDR10)") {
		t.Fatalf("%q", why)
	}
	takes := []forecastTarget{{profile: []byte(`{"CodecProfiles":[{"Type":"Video","Codec":"hevc","Conditions":[` +
		`{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR|HDR10"}]}]}`)}}
	if why := copyFormatProblemFor(f, fixqueue.RemedyRemuxToMKV, takes); why != "" {
		t.Fatalf("%q", why)
	}
	f.Video.Range = ""
	if why := copyFormatProblemFor(f, fixqueue.RemedyRemuxToMKV, refuses); why != "" {
		t.Fatalf("unknown range: %q", why)
	}
	// Another remedy plans the copy as before.
	f.Video.Range = "HDR10Plus"
	if copyFormatProblemFor(f, fixqueue.RemedyHDR10PlusToHDR10, refuses) != copyFormatProblem(f, refuses) {
		t.Fatal("the other remedies' check changed")
	}
}

// A dry run holds the remux item as a lossless fix of its own kind, with its
// own test film and batch beside a profile 7 conversion of the same plan.
func TestAPlanHoldsTheRemuxAsItsOwnKind(t *testing.T) {
	pr := newPlanRigWith(t, planRigSetup{change: func(cfg *Config, _ *store.Store) {
		lib := cfg.Library.(fakeLib)
		cfg.Library = fakeLib{append(append([]diagnose.File(nil), lib.files...), tsFile("s-ts", "TS Film (2024)"))}
	}})
	writeFilm(t, pr.root, "TS Film (2024)", ".ts")
	do(t, "POST", pr.url+"/api/v1/analyses", "", `{"report_id":"`+pr.repID+`"}`)
	waitDone(t, pr.url, 3)

	body := fmt.Sprintf(`{"device":%q,"source_ids":["s-mel","s-ts"],"mode":"test_first","dry_run":true}`, pr.devID)
	st, dry := call(t, "POST", pr.url+"/api/v1/plans", "", "web", body)
	if st != 200 || dry["dry_run"] != true {
		t.Fatalf("dry run: %d %v", st, dry)
	}
	items := itemsBy(t, dry)
	ts, mel := items["s-ts"], items["s-mel"]
	if ts == nil || mel == nil {
		t.Fatalf("items: %v", dry)
	}
	if ts["remedy"] != fixqueue.RemedyRemuxToMKV || ts["action_class"] != "lossless" || ts["recipe"] != string(fix.RecipeRemuxToMKV) ||
		ts["test"] != true || ts["batch"] == mel["batch"] || !strings.HasSuffix(fmt.Sprint(ts["batch"]), string(fix.RecipeRemuxToMKV)) {
		t.Fatalf("remux item: %v\nprofile 7 item: %v", ts, mel)
	}
	if alt, _ := ts["alternative"].(map[string]any); alt["class"] != diagnose.RouteKeep {
		t.Fatalf("alternative: %v", ts["alternative"])
	}
}

// A remux analysis and a remux copy are told as what they are, not as a
// Dolby Vision conversion.
func TestNotifyRemuxWording(t *testing.T) {
	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":["job_done"]}`)
	r.n.AnalysisFinished(analysis.Record{SourceID: "s1", Title: "ok", State: analysis.StateDone, Kind: diagnose.AnalysisRemux})
	r.n.AnalysisFinished(analysis.Record{SourceID: "s2", Title: "data", State: analysis.StateDone, Kind: diagnose.AnalysisRemux,
		RemuxRefusal: "stream 2 is of type data; the copy would drop it"})
	r.n.FixFinished(fixqueue.Record{Title: "copy", State: fixqueue.StateDone, Remedy: fixqueue.RemedyRemuxToMKV})
	eventuallyTrue(t, "three events", func() bool { return len(rc.got()) == 3 })
	got := rc.got()
	for i, want := range []string{"copied unchanged into a Matroska file", "cannot be remuxed provably: stream 2 is of type data",
		"verified Matroska copy"} {
		text := got[i]["text"].(string)
		if !strings.Contains(text, want) || strings.Contains(text, "Dolby Vision") || strings.Contains(text, "could not tell") {
			t.Fatalf("event %d: %q", i, text)
		}
	}
}

// The API description carries the remux wherever it lists remedies or recipes:
// the enums, its switch and remedies_off, its checks and sources, keep-both
// only, and the analysis kind with its refusal.
func TestSpecCarriesTheRemux(t *testing.T) {
	s := srv("")
	defer s.Close()
	spec := get(t, s.URL, "/api/v1/openapi.yaml")
	mustContain(t, "openapi.yaml", spec,
		"remedy: {type: string, enum: [hdr10plus_to_hdr10, remux_to_mkv",
		"enum: [dv_p7_mel_to_p81, dv_p7_fel_to_p81, hdr10plus_to_hdr10, remux_to_mkv",
		"recipe: {type: string, enum: [dv_p7_to_p81, hdr10plus_to_hdr10, remux_to_mkv, add_eac3_track",
		"(dv_p7_to_p81, hdr10plus_to_hdr10, remux_to_mkv",
		"(dv_p7_to_p81, hdr10plus_to_hdr10, remux_container",
		"remux_to_mkv is listed with code switched_off when PLAYDOCARR_REMUX_FIX=off",
		"remux_to_mkv is off when the server runs with",
		"action remux_container", "hdr10plus, remux, audio", "remux_refusal",
		"MPEG-TS, MP4/QuickTime or AVI", "a file already in Matroska,", "never by the tool's exit status",
		"never in its place, whatever the library's originals choice")
	if n := strings.Count(spec, "remux_to_mkv"); n < 8 {
		t.Errorf("openapi.yaml names remux_to_mkv %d times; every remedy and recipe list should carry it", n)
	}
}
