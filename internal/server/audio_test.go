package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// audioProf is prof with E-AC-3 played: a Matroska file whose only problem is
// a DTS or TrueHD track is offered the added track.
var audioProf = func() diagnose.Profile {
	p := prof
	p.AudioCodecs = []string{"ac3", "eac3"}
	return p
}()

// dtsFile is a Matroska film whose only problem is its DTS 5.1 track.
func dtsFile(id, name string) diagnose.File {
	return diagnose.File{ItemID: "i" + id, SourceID: id, Title: name, Kind: diagnose.KindMovie,
		Path: "/srv/media/" + name + "/" + name + ".mkv", Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "dts", Channels: 6, Default: true}}}
}

// audioRig serves two Matroska DTS films: "DTS Film" can take the track,
// "Cover Film" carries a cover image (the fake reader refuses it). on sets
// the added track's switch; the library is not approved for it yet.
func audioRig(t *testing.T, ff *fakeFixer, on bool) *analysisRig {
	t.Helper()
	rig := newRigWithFixWorker(t, "", ff.run,
		func(fc *fixqueue.Config, _ *store.Store) { fc.AudioOn = on },
		func(cfg *Config) {
			cfg.Library = fakeLib{[]diagnose.File{dtsFile("s-dts", "DTS Film (2024)"), dtsFile("s-cover", "Cover Film (2024)")}}
			cfg.Profiles = []diagnose.Profile{audioProf}
		})
	for _, n := range []string{"DTS Film (2024)", "Cover Film (2024)"} {
		writeFilm(t, rig.root, n, ".mkv")
	}
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	return rig
}

func approveAudio(t *testing.T, url, root string, on bool) {
	t.Helper()
	if st, m := do(t, "PUT", url+"/api/v1/settings/placement/"+LibraryID(root), "", fmt.Sprintf(`{"add_audio_tracks":%v}`, on)); st.StatusCode != 200 {
		t.Fatalf("approve: %d %v", st.StatusCode, m)
	}
}

func remedyOffIn(list []any, remedy string) map[string]any {
	for _, x := range list {
		if o := x.(map[string]any); o["remedy"] == remedy {
			return o
		}
	}
	return nil
}

// Switched off (PLAYDOCARR_AUDIO_FIX=off): listed under remedies_off with the switch; the report
// row is report only and says so; nothing is analysed, a named analysis or
// fix is refused remedy_off with the switch's reason, even with the library
// approved.
func TestAudioFixSwitchedOff(t *testing.T) {
	ff := &fakeFixer{}
	rig := audioRig(t, ff, false)
	approveAudio(t, rig.url, rig.root, true)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)
	if f := finding(t, rep, "s-dts", diagnose.FindingAudioCodec); f["remedy"] != diagnose.RemedyReportOnly ||
		f["action"] != nil || f["explain"] != diagnose.ExplainAudioOff {
		t.Fatalf("finding: %v", f)
	}
	if c := choiceOf(t, rep, "s-dts"); c["recommended"].(map[string]any)["class"] != diagnose.RouteKeep {
		t.Fatalf("choice: %v", c)
	}
	_, l := do(t, "GET", rig.url+"/api/v1/fixes", "", "")
	off, _ := l["worker"].(map[string]any)["remedies_off"].([]any)
	if o := remedyOffIn(off, fixqueue.RemedyAddEAC3Track); o == nil || o["code"] != fixqueue.RemedyOffSwitch ||
		!strings.Contains(o["reason"].(string), fixqueue.EnvAudioFix+"=off") {
		t.Fatalf("status: %v", l["worker"])
	}
	if _, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`); q["queued"] != float64(0) || refusalCodes(q) != "" {
		t.Fatalf("report-wide analysis: %v", q)
	}
	_, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"source_ids":["s-dts"]}`)
	if q["queued"] != float64(0) || refusalCodes(q) != fixqueue.RefuseRemedyOff ||
		!strings.Contains(q["refused"].([]any)[0].(map[string]any)["reason"].(string), fixqueue.EnvAudioFix) {
		t.Fatalf("named analysis: %v", q)
	}
	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-dts"],"approve_lossy":true}`)
	if m["queued"] != float64(0) || refusalCodes(m) != fixqueue.RefuseRemedyOff {
		t.Fatalf("named fix: %v", m)
	}
	if len(rig.reader.Paths()) != 0 || len(ff.Jobs()) != 0 {
		t.Fatalf("read %v, jobs %+v", rig.reader.Paths(), ff.Jobs())
	}
}

// The whole path while it is on: a library not approved is report only and
// refuses a named request library_not_approved; approved, the report offers
// the track, file analysis probes the files, a refused one says why, and a
// report-wide request queues the fix with no approval of the file; approval
// withdrawn, the same requests queue nothing.
func TestAudioFixRoundTrip(t *testing.T) {
	ff := &fakeFixer{}
	rig := audioRig(t, ff, true)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)

	// Not approved: report only, and a named request is refused.
	if f := finding(t, rep, "s-dts", diagnose.FindingAudioCodec); f["remedy"] != diagnose.RemedyReportOnly ||
		f["explain"] != diagnose.ExplainAudioNotApproved {
		t.Fatalf("not approved: %v", f)
	}
	if _, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"source_ids":["s-dts"]}`); q["queued"] != float64(0) ||
		refusalCodes(q) != fixqueue.RefuseLibraryNotApproved {
		t.Fatalf("named analysis, not approved: %v", q)
	}
	if _, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-dts"],"approve_lossy":true}`); m["queued"] != float64(0) ||
		refusalCodes(m) != fixqueue.RefuseLibraryNotApproved {
		t.Fatalf("named fix, not approved: %v", m)
	}

	// Approved: the same stored report offers it.
	approveAudio(t, rig.url, rig.root, true)
	_, rep = do(t, "GET", rig.url+"/api/v1/reports/"+repID, "", "")
	if f := finding(t, rep, "s-dts", diagnose.FindingAudioCodec); f["remedy"] != diagnose.RemedyAdditive ||
		f["action"] != diagnose.ActionAddAudioTrack || f["explain"] != diagnose.ExplainAddAudio("dts") {
		t.Fatalf("approved: %v", f)
	}
	if c := choiceOf(t, rep, "s-dts"); c["recommended"].(map[string]any)["class"] != diagnose.RouteAdditive {
		t.Fatalf("choice: %v", c)
	}
	if _, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-dts"]}`); m["queued"] != float64(0) ||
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
		refusal, _ := a["audio_refusal"].(string)
		if a["kind"] != diagnose.AnalysisAudio || (a["source_id"] == "s-cover") != (refusal != "") {
			t.Fatalf("analysis: %v", a)
		}
	}
	_, again := do(t, "GET", rig.url+"/api/v1/reports/"+repID, "", "")
	if f := finding(t, again, "s-cover", diagnose.FindingAudioCodec); f["remedy"] != diagnose.RemedyReportOnly ||
		!strings.Contains(f["explain"].(string), "cannot be added to this file provably: stream 3 is a cover image") {
		t.Fatalf("refused file: %v", f)
	}

	// The approval withdrawn: a report-wide request queues nothing, and a
	// named one says where to approve the library.
	approveAudio(t, rig.url, rig.root, false)
	if _, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"report_id":"`+repID+`"}`); m["queued"] != float64(0) {
		t.Fatalf("report-wide, not approved: %v", m)
	}
	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-dts"]}`)
	if m["queued"] != float64(0) || refusalCodes(m) != fixqueue.RefuseLibraryNotApproved ||
		!strings.Contains(m["refused"].([]any)[0].(map[string]any)["reason"].(string), "Settings → Libraries: add audio tracks") {
		t.Fatalf("named, not approved: %v", m)
	}
	// The library's approval is the only one: a report-wide request queues it.
	approveAudio(t, rig.url, rig.root, true)
	if _, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"report_id":"`+repID+`"}`); m["queued"] != float64(1) || refusalCodes(m) != "" {
		t.Fatalf("report-wide fix: %v", m)
	}
	got := waitFixes(t, rig.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	rec := got["fixes"].([]any)[0].(map[string]any)
	if rec["remedy"] != fixqueue.RemedyAddEAC3Track || rec["approval"] != nil {
		t.Fatalf("record: %v", rec)
	}
	if jobs := ff.Jobs(); len(jobs) != 1 || jobs[0].Recipe != fix.RecipeAddEAC3 || jobs[0].Replace {
		t.Fatalf("jobs: %+v", jobs)
	}

	// Withdrawn: report only again, and the agent's view and fix route agree.
	approveAudio(t, rig.url, rig.root, false)
	_, rep = do(t, "GET", rig.url+"/api/v1/reports/"+repID, "", "")
	if f := finding(t, rep, "s-dts", diagnose.FindingAudioCodec); f["explain"] != diagnose.ExplainAudioNotApproved {
		t.Fatalf("withdrawn: %v", f)
	}
}

// A plan holds the added track as an additive item that says what it adds
// and, its library being approved, approves it as it approves a lossless fix:
// no approval step of its own, for a person's plan and an agent's alike. The
// lossy film of the same report still waits for its yes.
func TestAPlanRunsTheAddedTrackWithNoApprovalOfItsOwn(t *testing.T) {
	pr := newPlanRigWith(t, planRigSetup{
		fixChange: func(fc *fixqueue.Config) { fc.AudioOn = true },
		change: func(cfg *Config, _ *store.Store) {
			lib := cfg.Library.(fakeLib)
			cfg.Library = fakeLib{append(append([]diagnose.File(nil), lib.files...), dtsFile("s-dts", "DTS Film (2024)"))}
			cfg.Profiles = []diagnose.Profile{audioProf}
		}})
	writeFilm(t, pr.root, "DTS Film (2024)", ".mkv")
	approveAudio(t, pr.url, pr.root, true)
	do(t, "POST", pr.url+"/api/v1/analyses", "", `{"report_id":"`+pr.repID+`"}`)
	waitDone(t, pr.url, 3)

	body := fmt.Sprintf(`{"device":%q,"report_id":%q,"dry_run":true}`, pr.devID, pr.repID)
	st, dry := call(t, "POST", pr.url+"/api/v1/plans", "", "web", body)
	if st != 200 {
		t.Fatalf("dry run: %d %v", st, dry)
	}
	items := itemsBy(t, dry)
	a, mel := items["s-dts"], items["s-mel"]
	if a == nil || mel == nil {
		t.Fatalf("items: %v", dry)
	}
	if a["remedy"] != fixqueue.RemedyAddEAC3Track || a["action_class"] != plans.ClassAdditive || a["state"] != plans.ItemApproved ||
		!strings.Contains(fmt.Sprint(a["adds"]), "E-AC-3 5.1 track at 640 kb/s made from the DTS track") || a["loss"] != nil {
		t.Fatalf("additive item: %v", a)
	}
	if mel["state"] != plans.ItemApproved {
		t.Fatalf("the lossless item is approved by the consent: %v", mel)
	}

	// An agent's dry run says the same.
	st, m, _ := agentCall(t, pr, "POST", "plans", `{"device":"`+pr.devID+`","file_ids":["s-dts"],"dry_run":true}`)
	if plan, _ := m["plan"].(map[string]any); st != 200 || plan == nil || plan["approval"] != planAutoApproved {
		t.Fatalf("agent dry run: %d %v", st, m)
	}

	st, p := call(t, "POST", pr.url+"/api/v1/plans", "", "web", fmt.Sprintf(`{"device":%q,"report_id":%q}`, pr.devID, pr.repID))
	if st != 200 && st != 201 {
		t.Fatalf("plan: %d %v", st, p)
	}
	if it := itemsBy(t, p)["s-dts"]; it["state"] == plans.ItemPending || it["approved_by"] != plans.RoleServer || it["approval"] != nil {
		t.Fatalf("plan item: %v", it)
	}
	ds, err := pr.api.cfg.Plans.Decisions(plans.DecisionFilter{State: store.DecisionOpen, PlanID: p["id"].(string)})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if strings.Contains(d.Note, "audio") {
			t.Fatalf("a decision asks about the added track: %+v", d)
		}
	}
}

// A report saved before this version carried every audio_codec finding with
// the added track's remedy and action: read now, it is report only and says
// to make a new report.
func TestAReportFromBeforeTheAddedTrackOffersNone(t *testing.T) {
	rig := audioRig(t, &fakeFixer{}, true)
	approveAudio(t, rig.url, rig.root, true)
	x := diagnose.Diagnose(dtsFile("s-dts", "DTS Film (2024)"), audioProf)
	for j := range x.Findings {
		if x.Findings[j].Code == diagnose.FindingAudioCodec {
			x.Findings[j] = diagnose.Finding{Code: diagnose.FindingAudioCodec, Reason: "no audio track in a format this device plays (default is dts)",
				Remedy: diagnose.RemedyAdditive, Action: diagnose.ActionAddAudioTrack,
				Explain: "A compatible audio track beside the original one would let it play directly; this version does not add tracks, so it is reported only."}
		}
	}
	if err := rig.api.cfg.Reports.SaveReport(Report{ID: "before", CreatedAt: time.Now().UTC(), Profile: audioProf,
		Results: []diagnose.Result{x}}); err != nil {
		t.Fatal(err)
	}
	_, rep := do(t, "GET", rig.url+"/api/v1/reports/before", "", "")
	if f := finding(t, rep, "s-dts", diagnose.FindingAudioCodec); f["remedy"] != diagnose.RemedyReportOnly ||
		f["explain"] != diagnose.ExplainAudioOldReport {
		t.Fatalf("finding: %v", f)
	}
	if _, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"before","source_ids":["s-dts"]}`); q["queued"] != float64(0) ||
		refusalCodes(q) != RefuseNotAnalysable {
		t.Fatalf("analysis: %v", q)
	}
}

// The evidence rule: an answer or a playback that names another reason
// besides the audio refuses the added track, forecasts on or off; an answer
// that names the audio alone supports it.
func TestAddedTrackNeedsTheAudioAsTheOnlyCause(t *testing.T) {
	s := &Server{cfg: Config{ForecastEnv: "on", Forecasts: &store.Store{}}}
	f := dtsFile("s1", "x")
	f.Size = 10
	x := diagnose.Diagnose(f, audioProf)
	x.Provenance.Tier = diagnose.TierForecast
	answer := func(reasons ...string) diagnose.Forecast {
		return diagnose.Forecast{ForecastKey: diagnose.ForecastKey{ItemID: f.ItemID, SourceID: "s1", FileSize: 10},
			Transcode: true, Reasons: reasons}
	}
	if why := s.lacksEvidence(x, &fixEvidence{forecasts: []diagnose.Forecast{answer("AudioCodecNotSupported")}}); why != "" {
		t.Fatalf("the audio alone: %q", why)
	}
	if why := s.lacksEvidence(x, &fixEvidence{forecasts: []diagnose.Forecast{answer("AudioCodecNotSupported", "SubtitleCodecNotSupported")}}); why != explainAudioOtherCause {
		t.Fatalf("another cause: %q", why)
	}
	off := &Server{}
	heard := []diagnose.Observation{{ItemID: f.ItemID, SourceID: "s1", ClientVersion: "1", Method: "Transcode",
		Reasons: []string{"AudioCodecNotSupported", "VideoLevelNotSupported"}, LastSeen: time.Now()}}
	if why := off.lacksEvidence(x, &fixEvidence{heard: heard}); why != explainAudioOtherCause {
		t.Fatalf("forecasts off, playback names another cause: %q", why)
	}
}

// fixable gives the added track only for an audio analysis that refused
// nothing; no other kind stands in.
func TestFixableReadsOnlyAnAudioAnalysisForTheAddedTrack(t *testing.T) {
	x := diagnose.Diagnose(dtsFile("s", "a"), audioProf)
	x.File.Path = "/srv/a.mkv"
	done := func(kind, refusal string) analysis.Record {
		return analysis.Record{SourceID: "s", ServerPath: "/srv/a.mkv", Size: 1, ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			State: analysis.StateDone, Kind: kind, AudioRefusal: refusal}
	}
	for name, c := range map[string]struct {
		rec    analysis.Record
		remedy string
		why    string
	}{
		"analysed":         {done(diagnose.AnalysisAudio, ""), fixqueue.RemedyAddEAC3Track, ""},
		"refused":          {done(diagnose.AnalysisAudio, "a cover image"), "", "a cover image"},
		"a remux analysis": {done(diagnose.AnalysisRemux, ""), "", "analyse it first"},
	} {
		s := &Server{cfg: Config{Analysis: oneResult{c.rec}}}
		if _, remedy, why := s.fixable(x); remedy != c.remedy || (remedy == "" && !strings.Contains(why, c.why)) {
			t.Errorf("%s: %q %q", name, remedy, why)
		}
	}
}

// The copy with an added track keeps the original's range type; the
// notifications say what the analysis and the copy are.
func TestAddedTrackCopyCheckAndWording(t *testing.T) {
	f := diagnose.File{Container: "mkv", Video: &diagnose.Video{Codec: "hevc", Range: "HDR10"}}
	refuses := []forecastTarget{{profile: []byte(`{"CodecProfiles":[{"Type":"Video","Codec":"hevc","Conditions":[` +
		`{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR"}]}]}`)}}
	if why := copyFormatProblemFor(f, fixqueue.RemedyAddEAC3Track, refuses); !strings.Contains(why, "keeps this file's HDR type (HDR10)") {
		t.Fatalf("%q", why)
	}

	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":["job_done"]}`)
	r.n.AnalysisFinished(analysis.Record{SourceID: "s1", Title: "ok", State: analysis.StateDone, Kind: diagnose.AnalysisAudio})
	r.n.AnalysisFinished(analysis.Record{SourceID: "s2", Title: "cover", State: analysis.StateDone, Kind: diagnose.AnalysisAudio,
		AudioRefusal: "stream 3 is a cover image"})
	r.n.FixFinished(fixqueue.Record{Title: "copy", State: fixqueue.StateDone, Remedy: fixqueue.RemedyAddEAC3Track})
	eventuallyTrue(t, "three events", func() bool { return len(rc.got()) == 3 })
	got := rc.got()
	for i, want := range []string{"can be added to this file beside every original stream", "cannot be added to this file provably: stream 3",
		"compatible E-AC-3 track added"} {
		text := got[i]["text"].(string)
		if !strings.Contains(text, want) || strings.Contains(text, "Dolby Vision") || strings.Contains(text, "could not tell") {
			t.Fatalf("event %d: %q", i, text)
		}
	}
}

// The library's approval of added tracks is the owner's in person, stamped
// by the server and audited, like the purge consent.
func TestAddAudioTracksIsPersonOnlyStampedAndAudited(t *testing.T) {
	rig := newAuditRig(t, "")
	place := rig.url + "/api/v1/settings/placement/" + LibraryID("/library")
	admin := rig.secrets["admin"]
	status, m := call(t, "PUT", place, admin, "mcp", `{"add_audio_tracks":true}`)
	if fields, _ := m["fields"].([]any); status != 403 || m["error"] != "person_only" || fmt.Sprint(fields) != "[add_audio_tracks]" {
		t.Fatalf("through mcp: %d %v", status, m)
	}
	status, m = call(t, "PUT", place, admin, "web", `{"add_audio_tracks":true,"add_audio_tracks_since":"2000-01-01T00:00:00Z"}`)
	st, _ := m["settings"].(map[string]any)
	since, _ := st["add_audio_tracks_since"].(string)
	if status != 200 || st["add_audio_tracks"] != true || since == "" || strings.HasPrefix(since, "2000") {
		t.Fatalf("by a person: %d %v", status, m)
	}
	if row := auditRows(t, rig)[0]; !strings.Contains(row.Fields, "add_audio_tracks") || row.Outcome != store.AuditOK {
		t.Fatalf("audit row: %+v", row)
	}
	// Kept while it stays on, whatever a client sends, agent or person.
	for _, client := range []string{"web", "mcp"} {
		status, m := call(t, "PUT", place, admin, client, `{"add_audio_tracks_since":"2000-01-01T00:00:00Z","label":"x"}`)
		if status != 200 || m["settings"].(map[string]any)["add_audio_tracks_since"] != since {
			t.Fatalf("%s rewrote the approval time: %d %v", client, status, m)
		}
	}
	status, m = call(t, "PUT", place, admin, "web", `{"add_audio_tracks":false}`)
	if status != 200 || m["settings"].(map[string]any)["add_audio_tracks_since"] != nil {
		t.Fatalf("withdrawn: %d %v", status, m)
	}
}

// With the added track off (the default) nothing offers it to agents or
// plans either: the agent's file view never says an analysis is needed, its
// dry run asks for none, and a report-wide dry run holds no item for it.
func TestAudioOffOffersNothingToAgentsOrPlans(t *testing.T) {
	pr := newPlanRigWith(t, planRigSetup{analyse: true,
		fixChange: func(fc *fixqueue.Config) { fc.AudioOn = false },
		change: func(cfg *Config, _ *store.Store) {
			lib := cfg.Library.(fakeLib)
			cfg.Library = fakeLib{append(append([]diagnose.File(nil), lib.files...), dtsFile("s-dts", "DTS Film (2024)"))}
			cfg.Profiles = []diagnose.Profile{audioProf}
		}})
	writeFilm(t, pr.root, "DTS Film (2024)", ".mkv")
	approveAudio(t, pr.url, pr.root, true)
	_, rep := do(t, "GET", pr.url+"/api/v1/reports/"+pr.repID, "", "")
	if f := finding(t, rep, "s-dts", diagnose.FindingAudioCodec); f["remedy"] != diagnose.RemedyReportOnly || f["explain"] != diagnose.ExplainAudioOff {
		t.Fatalf("finding %v", f)
	}
	st, m, _ := agentCall(t, pr, "GET", "files/s-dts", "")
	if f, _ := m["file"].(map[string]any); st != 200 || f["analysis"] != "not_needed" ||
		f["recommended"].(map[string]any)["class"] != diagnose.RouteKeep {
		t.Fatalf("get_file %d %v", st, m)
	}
	st, m, _ = agentCall(t, pr, "POST", "plans", `{"device":"`+pr.devID+`","file_ids":["s-dts"],"dry_run":true}`)
	if m["analysis_needed"] != nil || m["code"] == "propose_again_after_analysis" || strings.Contains(fmt.Sprint(m["plan"]), "add_eac3_track") {
		t.Fatalf("agent dry run %d %v", st, m)
	}
	st, dry := call(t, "POST", pr.url+"/api/v1/plans", "", "web",
		fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"untested","dry_run":true}`, pr.devID, pr.repID))
	if st != 200 || itemsBy(t, dry)["s-dts"] != nil {
		t.Fatalf("report-wide dry run %d %v", st, dry)
	}
	if len(pr.reader.Paths()) != 2 { // the two profile 7 files only
		t.Fatalf("files read: %v", pr.reader.Paths())
	}
}
