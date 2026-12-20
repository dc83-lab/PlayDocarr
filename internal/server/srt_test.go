package server

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// srtProf is prof on a player that shows ASS/SSA only by burning it in.
var srtProf = func() diagnose.Profile {
	p := prof
	p.SubtitleBurnIn = []string{"ass", "ssa"}
	return p
}()

// assFile is a Matroska film that plays directly but for its default ASS track.
func assFile(id, name string, subs ...diagnose.Subtitle) diagnose.File {
	if len(subs) == 0 {
		subs = []diagnose.Subtitle{{Index: 2, Codec: "ass", Language: "fre", Default: true}}
	}
	return diagnose.File{ItemID: "i" + id, SourceID: id, Title: name, Kind: diagnose.KindMovie,
		Path: "/srv/media/" + name + "/" + name + ".mkv", Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3", Channels: 6, Default: true}}, Subtitles: subs}
}

// srtRig serves two films with a default ASS track: "Styled Film" can be
// converted, "Twice Film" (the fake reader refuses it) cannot. on sets the
// sidecar's switch.
func srtRig(t *testing.T, ff *fakeFixer, on bool) *analysisRig {
	t.Helper()
	rig := newRigWithFixWorker(t, "", ff.run,
		func(fc *fixqueue.Config, _ *store.Store) { fc.SRTOn = on },
		func(cfg *Config) {
			cfg.Library = fakeLib{[]diagnose.File{assFile("s-ass", "Styled Film (2024)"), assFile("s-twice", "Twice Film (2024)")}}
			cfg.Profiles = []diagnose.Profile{srtProf}
		})
	for _, n := range []string{"Styled Film (2024)", "Twice Film (2024)"} {
		writeFilm(t, rig.root, n, ".mkv")
	}
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	return rig
}

// Off (the default): listed under remedies_off with the switch; the report
// row is report only and says so; nothing is analysed, and a named fix is
// refused remedy_off.
func TestSRTFixOffByDefault(t *testing.T) {
	ff := &fakeFixer{}
	rig := srtRig(t, ff, false)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	if f := finding(t, rep, "s-ass", diagnose.FindingSubtitleBurnIn); f["remedy"] != diagnose.RemedyReportOnly ||
		f["action"] != nil || f["explain"] != diagnose.ExplainSRTOff {
		t.Fatalf("finding: %v", f)
	}
	_, l := do(t, "GET", rig.url+"/api/v1/fixes", "", "")
	off, _ := l["worker"].(map[string]any)["remedies_off"].([]any)
	if o := remedyOffIn(off, fixqueue.RemedySRTSidecar); o == nil || o["code"] != fixqueue.RemedyOffSwitch ||
		!strings.Contains(o["reason"].(string), fixqueue.EnvSRTFix+"=on") {
		t.Fatalf("status: %v", l["worker"])
	}
	_, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"source_ids":["s-ass"]}`)
	if q["queued"] != float64(0) || refusalCodes(q) != fixqueue.RefuseRemedyOff {
		t.Fatalf("named analysis: %v", q)
	}
	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-ass"],"approve_lossy":true}`)
	if m["queued"] != float64(0) || refusalCodes(m) != fixqueue.RefuseRemedyOff {
		t.Fatalf("named fix: %v", m)
	}
	if len(rig.reader.Paths()) != 0 || len(ff.Jobs()) != 0 {
		t.Fatalf("read %v, jobs %+v", rig.reader.Paths(), ff.Jobs())
	}
}

// The whole path while it is on: the report offers the sidecar as lossy,
// file analysis probes the files, a refused one says why, the preview names
// the subtitle file, and the fix is queued only when the file is named with a
// person's approval, which records the styling loss.
func TestSRTFixRoundTrip(t *testing.T) {
	ff := &fakeFixer{}
	rig := srtRig(t, ff, true)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)
	if f := finding(t, rep, "s-ass", diagnose.FindingSubtitleBurnIn); f["remedy"] != diagnose.RemedyLossy ||
		f["action"] != diagnose.ActionMakeSRTSidecar {
		t.Fatalf("finding: %v", f)
	}
	if c := choiceOf(t, rep, "s-ass"); c["recommended"].(map[string]any)["class"] != diagnose.RouteLossy {
		t.Fatalf("choice: %v", c)
	}
	_, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`)
	if q["queued"] != float64(2) || refusalCodes(q) != "" {
		t.Fatalf("analysis queue: %v", q)
	}
	list := waitDone(t, rig.url, 2)
	for _, x := range list["analyses"].([]any) {
		a := x.(map[string]any)
		refusal, _ := a["subtitle_refusal"].(string)
		if a["kind"] != diagnose.AnalysisSubtitle || (a["source_id"] == "s-twice") != (refusal != "") {
			t.Fatalf("analysis: %v", a)
		}
	}
	_, again := do(t, "GET", rig.url+"/api/v1/reports/"+repID, "", "")
	if f := finding(t, again, "s-twice", diagnose.FindingSubtitleBurnIn); f["remedy"] != diagnose.RemedyReportOnly ||
		!strings.Contains(f["explain"].(string), "cannot be made from this file provably: the file has 2 ASS/SSA subtitle tracks") {
		t.Fatalf("refused file: %v", f)
	}

	resp, p := do(t, "GET", rig.url+"/api/v1/fixes/preview?source_id=s-ass", "", "")
	if resp.StatusCode != 200 || p["copy_name"] != "Styled Film (2024).fre.srt" || p["sidecar"] != true || p["tile"] != "together" || p["default_version"] != "original" ||
		p["original_note"] != nil {
		t.Fatalf("preview: %d %v", resp.StatusCode, p)
	}

	// Named without approval it is refused with what it loses; with
	// approval it is queued, beside the film.
	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-ass"]}`)
	if m["queued"] != float64(0) || refusalCodes(m) != RefuseLossyNeedsApproval ||
		m["refused"].([]any)[0].(map[string]any)["reason"] != fix.SRTLoss {
		t.Fatalf("without approval: %v", m)
	}
	if _, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-ass"],"approve_lossy":true}`); m["queued"] != float64(1) {
		t.Fatalf("with approval: %v", m)
	}
	got := waitFixes(t, rig.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	rec := got["fixes"].([]any)[0].(map[string]any)
	if rec["remedy"] != fixqueue.RemedySRTSidecar || rec["approval"].(map[string]any)["loss"] != fix.SRTLoss || rec["grouping_forecast"] != nil {
		t.Fatalf("record: %v", rec)
	}
	if jobs := ff.Jobs(); len(jobs) != 1 || jobs[0].Recipe != fix.RecipeSRTSidecar || jobs[0].Replace || jobs[0].BeforeClaim == nil {
		t.Fatalf("jobs: %+v", jobs)
	}
}

// A film with two ASS tracks of one language, none shown by default: what its
// playback had on settles which one. The report names it, file analysis reads
// that one, the preview and the fix are for it; an analysis of the file made
// before the playback, about no track, neither refuses nor allows it.
func TestSRTFixIsForTheTrackThatWasOn(t *testing.T) {
	ff := &fakeFixer{}
	var db *store.Store
	twice := assFile("s-twice", "Twice Film (2024)", diagnose.Subtitle{Index: 2, Codec: "ass", Language: "fre"},
		diagnose.Subtitle{Index: 3, Codec: "ass", Language: "fre"})
	rig := newRigWithFixWorker(t, "", ff.run,
		func(fc *fixqueue.Config, _ *store.Store) { fc.SRTOn = true },
		func(c *Config) {
			db = c.Forecasts.(*store.Store)
			p := srtProf
			p.MatchClients = []string{"Example TV"}
			c.Library = fakeLib{[]diagnose.File{twice}}
			c.Profiles, c.Observed, c.Players = []diagnose.Profile{p}, db, db
		})
	writeFilm(t, rig.root, "Twice Film (2024)", ".mkv")
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)

	played := func(on *int) map[string]any {
		t.Helper()
		if err := db.SaveObservation(diagnose.Observation{DeviceID: "living-room", Device: "Example TV", Client: "Example TV", ClientVersion: "1.0",
			ItemID: twice.ItemID, SourceID: twice.SourceID, Method: "Transcode", AudioDirect: true,
			Reasons: []string{"SubtitleCodecNotSupported"}, LastSeen: time.Now().UTC(), SubtitleIndex: on}); err != nil {
			t.Fatal(err)
		}
		_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
		return finding(t, rep, "s-twice", diagnose.FindingSubtitleBurnIn)
	}
	// the server did not say which one was on
	if f := played(nil); f["remedy"] != diagnose.RemedyReportOnly || f["subtitle_track"] != nil {
		t.Fatalf("no index: %v", f)
	}
	on := 3
	if f := played(&on); f["remedy"] != diagnose.RemedyLossy || f["action"] != diagnose.ActionMakeSRTSidecar ||
		mustString(f["subtitle_track"]) != `{"index":3,"language":"fre"}` || !strings.Contains(f["reason"].(string), "track 3 of the file") {
		t.Fatalf("the third stream: %v", f)
	}
	_, l := do(t, "GET", rig.url+"/api/v1/observations", "", "")
	if o := l["observations"].([]any)[0].(map[string]any); o["subtitle_index"] != float64(3) {
		t.Fatalf("observation: %v", o)
	}

	// An analysis about no track is not this track's: it is read again.
	if err := db.SaveAnalysis(analysis.Record{SourceID: "s-twice", ServerPath: twice.Path, State: analysis.StateDone,
		Kind: diagnose.AnalysisSubtitle, SubtitleRefusal: "which one to convert is not known"}); err != nil {
		t.Fatal(err)
	}
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	if f := finding(t, rep, "s-twice", diagnose.FindingSubtitleBurnIn); f["action"] != diagnose.ActionMakeSRTSidecar {
		t.Fatalf("after an analysis about no track: %v", f)
	}
	if _, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-twice"],"approve_lossy":true}`); m["queued"] != float64(0) {
		t.Fatalf("queued on an analysis of another track: %v", m)
	}
	if _, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"source_ids":["s-twice"]}`); q["queued"] != float64(1) {
		t.Fatalf("analysis queue: %v", q)
	}
	a := waitDone(t, rig.url, 1)["analyses"].([]any)[0].(map[string]any)
	if a["subtitle_refusal"] != nil || mustString(a["subtitle_track"]) != `{"index":3,"language":"fre"}` {
		t.Fatalf("analysis: %v", a)
	}

	resp, p := do(t, "GET", rig.url+"/api/v1/fixes/preview?source_id=s-twice", "", "")
	if resp.StatusCode != 200 || p["copy_name"] != "Twice Film (2024).fre.srt" || p["sidecar"] != true {
		t.Fatalf("preview: %d %v", resp.StatusCode, p)
	}
	if _, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-twice"],"approve_lossy":true}`); m["queued"] != float64(1) {
		t.Fatalf("with approval: %v", m)
	}
	waitFixes(t, rig.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	if jobs := ff.Jobs(); len(jobs) != 1 || jobs[0].SubtitleTrack == nil || *jobs[0].SubtitleTrack != (diagnose.SubtitleTrack{Index: 3, Language: "fre"}) {
		t.Fatalf("jobs: %+v", jobs)
	}
}

// The API description carries the SRT sidecar wherever it lists remedies,
// recipes, analysis kinds, stages or the preview: the enums, its switch and
// remedies_off, its checks, the analysis refusal and the sidecar preview.
func TestSpecCarriesTheSRTSidecar(t *testing.T) {
	s := srv("")
	defer s.Close()
	spec := get(t, s.URL, "/api/v1/openapi.yaml")
	mustContain(t, "openapi.yaml", spec,
		"remedy: {type: string, enum: [hdr10plus_to_hdr10, remux_to_mkv, add_eac3_track, srt_sidecar]}",
		"enum: [dv_p7_mel_to_p81, dv_p7_fel_to_p81, hdr10plus_to_hdr10, remux_to_mkv, add_eac3_track, srt_sidecar]",
		"recipe: {type: string, enum: [dv_p7_to_p81, hdr10plus_to_hdr10, remux_to_mkv, add_eac3_track, srt_sidecar]}",
		"srt_sidecar is listed with code switched_off unless PLAYDOCARR_SRT_FIX=on",
		"subtitle_burn_in", "make_srt_sidecar", "hdr10plus, remux, audio or subtitle;", "subtitle_refusal (subtitle:",
		"add_audio, srt, verify, hash or publish", "sidecar: {type: boolean",
		"(a person may have put it there), the fix is refused and nothing",
		"subtitle_index (the subtitle track that was on", "subtitle_track {index, language, title}",
		"subtitle_track: {$ref: \"#/components/schemas/SubtitleTrack\"}", "    SubtitleTrack:\n",
		"  /settings/subtitle-tracks/{id}:\n", "subtitle_choices:", "    SubtitleChoice:\n",
		RefuseNothingToPick, RefuseNotAChoice, RefuseReportOutdated, picksUnavailable,
		// Decision.copy_bytes names the recipe a sidecar is made by, not the
		// finding's action.
		"for subtitle sidecars (recipe srt_sidecar) the subtitle files' own measured size")
	if strings.Contains(spec, "subtitle sidecars (make_srt_sidecar)") {
		t.Fatal("Decision.copy_bytes names the finding action, not the recipe")
	}
}
