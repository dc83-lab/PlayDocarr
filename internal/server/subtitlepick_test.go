package server

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

const pickPath = "/api/v1/settings/subtitle-tracks/"

// pickRig serves one film with two ASS tracks of one language, none shown by
// default, which a playback converted without saying which track was on.
type pickRig struct {
	*analysisRig
	db    *store.Store
	files []diagnose.File // the media server's library; a test changes it in place
	film  string          // the film's path on disk
}

func newPickRig(t *testing.T, ff *fakeFixer, srtOn bool, change ...func(*Config)) *pickRig {
	t.Helper()
	const name = "Twice Film (2024)"
	pr := &pickRig{files: []diagnose.File{assFile("s-twice", name, diagnose.Subtitle{Index: 2, Codec: "ass", Language: "fre", Title: "Signs"},
		diagnose.Subtitle{Index: 3, Codec: "ass", Language: "fre"}, diagnose.Subtitle{Index: 4, Codec: "pgssub", Language: "fre"})}}
	pr.analysisRig = newRigWithFixWorker(t, "", ff.run,
		func(fc *fixqueue.Config, _ *store.Store) { fc.SRTOn = srtOn },
		append([]func(*Config){func(c *Config) {
			pr.db = c.Forecasts.(*store.Store)
			p := srtProf
			p.MatchClients = []string{"Example TV"}
			c.Library, c.Profiles = fakeLib{pr.files}, []diagnose.Profile{p}
			c.Observed, c.Players, c.SubtitlePicks, c.Audit = pr.db, pr.db, pr.db, pr.db
		}}, change...)...)
	writeFilm(t, pr.root, name, ".mkv")
	pr.film = filepath.Join(pr.root, name, name+".mkv")
	st, err := os.Stat(pr.film)
	if err != nil {
		t.Fatal(err)
	}
	pr.files[0].Size = st.Size()
	do(t, "PUT", pr.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", pr.url+"/api/v1/settings/placement/"+LibraryID(pr.root), "", `{"preset":"side_by_side"}`)
	pr.played(t, nil)
	return pr
}

// played records a playback that converted the video for a subtitle track;
// on is the track the media server named.
func (pr *pickRig) played(t *testing.T, on *int) {
	t.Helper()
	f := pr.files[0]
	if err := pr.db.SaveObservation(diagnose.Observation{DeviceID: "living-room", Device: "Example TV", Client: "Example TV", ClientVersion: "1.0",
		ItemID: f.ItemID, SourceID: f.SourceID, Method: "Transcode", AudioDirect: true,
		Reasons: []string{"SubtitleCodecNotSupported"}, LastSeen: time.Now().UTC(), SubtitleIndex: on}); err != nil {
		t.Fatal(err)
	}
}

// report makes a new report and returns its id and the film's subtitle finding.
func (pr *pickRig) report(t *testing.T) (string, map[string]any) {
	t.Helper()
	_, rep := do(t, "POST", pr.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	return rep["id"].(string), finding(t, rep, "s-twice", diagnose.FindingSubtitleBurnIn)
}

// stored is the film's subtitle finding as the stored report id reads now.
func (pr *pickRig) stored(t *testing.T, id string) map[string]any {
	t.Helper()
	_, rep := do(t, "GET", pr.url+"/api/v1/reports/"+id, "", "")
	return finding(t, rep, "s-twice", diagnose.FindingSubtitleBurnIn)
}

func (pr *pickRig) pick(t *testing.T, body string) (*http.Response, map[string]any) {
	t.Helper()
	return do(t, "PUT", pr.url+pickPath+"s-twice", "", body)
}

func (pr *pickRig) picks(t *testing.T) int {
	t.Helper()
	ps, err := pr.db.SubtitlePicks()
	if err != nil {
		t.Fatal(err)
	}
	return len(ps)
}

func wantCode(t *testing.T, what string, resp *http.Response, m map[string]any, status int, code string) {
	t.Helper()
	if resp.StatusCode != status || m["error"] != code {
		t.Errorf("%s: %d %v, want %d %s", what, resp.StatusCode, m, status, code)
	}
}

// The whole path of a pick: the finding lists the film's ASS tracks, the pick
// makes it that track's in the stored report at once, the analysis, the loss a
// person approves and the fix are all for it, and clearing asks again.
func TestSubtitlePickRoundTrip(t *testing.T) {
	ff := &fakeFixer{}
	pr := newPickRig(t, ff, true)
	repID, f := pr.report(t)
	if f["remedy"] != diagnose.RemedyReportOnly || f["action"] != nil || f["subtitle_track"] != nil || mustString(f["subtitle_choices"]) !=
		`[{"codec":"ass","index":2,"label":"ASS, fre, \"Signs\", track 2 of the file","language":"fre","title":"Signs"},`+
			`{"codec":"ass","index":3,"label":"ASS, fre, track 3 of the file","language":"fre"}]` {
		t.Fatalf("nothing picked: %s", mustString(f))
	}
	if _, m := do(t, "POST", pr.url+"/api/v1/fixes", "", `{"source_ids":["s-twice"],"approve_lossy":true}`); m["queued"] != float64(0) {
		t.Fatalf("a fix without a pick: %v", m)
	}

	resp, m := pr.pick(t, `{"index":3,"report_id":"`+repID+`"}`)
	if resp.StatusCode != 200 || m["source_id"] != "s-twice" || m["report_id"] != repID || mustString(m["subtitle_track"]) != `{"index":3,"language":"fre"}` {
		t.Fatalf("pick: %d %v", resp.StatusCode, m)
	}
	f = pr.stored(t, repID)
	if mustString(f) != mustString(m["finding"]) || f["remedy"] != diagnose.RemedyLossy || f["action"] != diagnose.ActionMakeSRTSidecar ||
		!strings.Contains(f["reason"].(string), "the track picked for this film is ASS, fre, track 3 of the file") || len(f["subtitle_choices"].([]any)) != 2 {
		t.Fatalf("picked: %s", mustString(f))
	}
	rows, err := pr.db.AuditRows(1, 0)
	if err != nil || len(rows) != 1 || rows[0].Route != "PUT "+pickPath+"{id}" || rows[0].Target != "s-twice" ||
		rows[0].Fields != "index,report_id" || rows[0].Outcome != store.AuditOK {
		t.Fatalf("audit: %v %+v", err, rows)
	}

	// The analysis reads that track (about no track the fake reader refuses).
	if _, q := do(t, "POST", pr.url+"/api/v1/analyses", "", `{"source_ids":["s-twice"]}`); q["queued"] != float64(1) {
		t.Fatalf("analysis queue: %v", q)
	}
	a := waitDone(t, pr.url, 1)["analyses"].([]any)[0].(map[string]any)
	if a["subtitle_refusal"] != nil || mustString(a["subtitle_track"]) != `{"index":3,"language":"fre"}` {
		t.Fatalf("analysis: %v", a)
	}

	// Another pick is another question: that analysis does not answer it.
	if resp, m := pr.pick(t, `{"index":2}`); resp.StatusCode != 200 {
		t.Fatalf("second pick: %v", m)
	}
	if _, m := do(t, "POST", pr.url+"/api/v1/fixes", "", `{"source_ids":["s-twice"],"approve_lossy":true}`); m["queued"] != float64(0) {
		t.Fatalf("queued on an analysis of another track: %v", m)
	}
	pr.pick(t, `{"index":3}`)

	// The approval names the track.
	loss := fix.SRTLoss + "; the SRT is made from the subtitle track ASS, fre, track 3 of the file"
	_, m = do(t, "POST", pr.url+"/api/v1/fixes", "", `{"source_ids":["s-twice"]}`)
	if refusalCodes(m) != RefuseLossyNeedsApproval || m["refused"].([]any)[0].(map[string]any)["reason"] != loss {
		t.Fatalf("without approval: %v", m)
	}
	if _, m := do(t, "POST", pr.url+"/api/v1/fixes", "", `{"source_ids":["s-twice"],"approve_lossy":true}`); m["queued"] != float64(1) {
		t.Fatalf("with approval: %v", m)
	}
	got := waitFixes(t, pr.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	if rec := got["fixes"].([]any)[0].(map[string]any); rec["approval"].(map[string]any)["loss"] != loss {
		t.Fatalf("record: %v", rec)
	}
	if jobs := ff.Jobs(); len(jobs) != 1 || jobs[0].SubtitleTrack == nil || *jobs[0].SubtitleTrack != (diagnose.SubtitleTrack{Index: 3, Language: "fre"}) {
		t.Fatalf("jobs: %+v", jobs)
	}

	// Cleared: the stored report asks again.
	if resp, m := do(t, "DELETE", pr.url+pickPath+"s-twice", "", ""); resp.StatusCode != 200 || m["cleared"] != true {
		t.Fatalf("clear: %v", m)
	}
	if f := pr.stored(t, repID); f["remedy"] != diagnose.RemedyReportOnly || f["subtitle_track"] != nil || f["subtitle_choices"] == nil {
		t.Fatalf("cleared: %v", f)
	}
	resp, m = do(t, "DELETE", pr.url+pickPath+"s-twice", "", "")
	wantCode(t, "cleared twice", resp, m, 404, "not_found")
}

// An SRT made from the picked track is that track's only: for another track of
// the language, picked later, it is not called made, and no second file of the
// same name is offered.
func TestAnSRTFromOnePickIsNotAnothers(t *testing.T) {
	pr := newPickRig(t, &fakeFixer{ending: ".fre.srt"}, true)
	pr.report(t)
	pr.pick(t, `{"index":2}`)
	do(t, "POST", pr.url+"/api/v1/analyses", "", `{"source_ids":["s-twice"]}`)
	waitDone(t, pr.url, 1)
	if _, m := do(t, "POST", pr.url+"/api/v1/fixes", "", `{"source_ids":["s-twice"],"approve_lossy":true}`); m["queued"] != float64(1) {
		t.Fatalf("queue: %v", m)
	}
	waitFixes(t, pr.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })

	// The media server lists the new file.
	f := &pr.files[0]
	f.Subtitles = append(f.Subtitles, diagnose.Subtitle{Codec: "subrip", Language: "fre", External: true,
		Path: strings.TrimSuffix(f.Path, ".mkv") + ".fre.srt"})
	repID, fd := pr.report(t)
	if fd["remedy"] != diagnose.RemedyAdvice || !strings.Contains(fd["explain"].(string), "This service already made") {
		t.Fatalf("its own track: %s", mustString(fd))
	}
	if resp, m := pr.pick(t, `{"index":3}`); resp.StatusCode != 200 {
		t.Fatalf("another pick: %v", m)
	}
	fd = pr.stored(t, repID)
	if fd["remedy"] != diagnose.RemedyReportOnly || fd["action"] != nil || mustString(fd["subtitle_track"]) != `{"index":3,"language":"fre"}` ||
		!strings.Contains(fd["explain"].(string), "from another subtitle track of the film (track 2 of the file)") ||
		strings.Contains(fd["explain"].(string), "already made") || fd["subtitle_choices"] == nil {
		t.Fatalf("another track: %s", mustString(fd))
	}
	if _, m := do(t, "POST", pr.url+"/api/v1/fixes", "", `{"source_ids":["s-twice"],"approve_lossy":true}`); m["queued"] != float64(0) {
		t.Fatalf("a second file was queued: %v", m)
	}
}

// A playback that says which track was on settles it: no question is left,
// and a pick made before does not outrank it.
func TestSubtitlePickYieldsToAPlayback(t *testing.T) {
	pr := newPickRig(t, &fakeFixer{}, true)
	pr.report(t)
	if resp, m := pr.pick(t, `{"index":3}`); resp.StatusCode != 200 {
		t.Fatalf("pick: %v", m)
	}
	on := 2
	pr.played(t, &on)
	if _, f := pr.report(t); mustString(f["subtitle_track"]) != `{"index":2,"language":"fre","title":"Signs"}` || f["subtitle_choices"] != nil {
		t.Fatalf("finding: %v", f)
	}
	resp, m := pr.pick(t, `{"index":3}`)
	wantCode(t, "a settled finding", resp, m, 409, RefuseNothingToPick)
}

// A file replaced after its playback is asked about again: the playback's track
// number is the file's before.
func TestAPlaybacksTrackEndsWithItsFile(t *testing.T) {
	pr := newPickRig(t, &fakeFixer{}, true)
	on := 2
	pr.played(t, &on)
	if _, f := pr.report(t); mustString(f["subtitle_track"]) != `{"index":2,"language":"fre","title":"Signs"}` {
		t.Fatalf("played: %v", f)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(pr.film, later, later); err != nil {
		t.Fatal(err)
	}
	if _, f := pr.report(t); f["remedy"] != diagnose.RemedyReportOnly || f["subtitle_track"] != nil || f["subtitle_choices"] == nil {
		t.Fatalf("replaced: %v", f)
	}
}

// A film with a Dolby Vision finding and a sidecar offered is analysed for its
// video. That answer is about no subtitle track, so another pick does not have
// the whole film read again.
func TestAPickDoesNotRepeatAVideoAnalysis(t *testing.T) {
	pr := newPickRig(t, &fakeFixer{}, true)
	pr.files[0].Video = &diagnose.Video{Codec: "hevc", DVProfile: 7, DVEnhancementLayer: true}
	pr.report(t)
	for i, body := range []string{`{"index":2}`, `{"index":3}`} {
		resp, m := pr.pick(t, body)
		if resp.StatusCode != 200 || m["finding"].(map[string]any)["action"] != diagnose.ActionMakeSRTSidecar {
			t.Fatalf("pick %s: %d %v", body, resp.StatusCode, m)
		}
		_, q := do(t, "POST", pr.url+"/api/v1/analyses", "", `{"source_ids":["s-twice"]}`)
		if q["queued"] != float64(1-i) || q["already_analysed"] != float64(i) {
			t.Fatalf("pick %s: %v", body, q)
		}
		if a := waitDone(t, pr.url, 1)["analyses"].([]any)[0].(map[string]any); a["kind"] != diagnose.AnalysisDVProfile7 || a["subtitle_track"] != nil {
			t.Fatalf("pick %s, analysis: %v", body, a)
		}
	}
	if n := len(pr.reader.Paths()); n != 1 {
		t.Fatalf("the film was read %d times", n)
	}
}

// Only a track the finding offers, of a file as it is now, is taken.
func TestSubtitlePickRefusals(t *testing.T) {
	pr := newPickRig(t, &fakeFixer{}, true)
	resp, m := pr.pick(t, `{"index":3,"report_id":"nope"}`)
	wantCode(t, "no such report", resp, m, 404, "not_found")
	repID, _ := pr.report(t)
	for _, body := range []string{``, `{}`, `{"index":"3"}`, `{"index":3,"codec":"ass"}`} {
		resp, m := pr.pick(t, body)
		wantCode(t, "body "+body, resp, m, 400, "bad_request")
	}
	for _, body := range []string{`{"index":4}`, `{"index":9}`, `{"index":-1}`} { // a picture track, none, none
		resp, m := pr.pick(t, body)
		wantCode(t, "track "+body, resp, m, 400, RefuseNotAChoice)
	}
	resp, m = do(t, "PUT", pr.url+pickPath+"s-other", "", `{"index":3}`)
	wantCode(t, "another file", resp, m, 404, RefuseNotInReport)

	// The file was replaced after the report.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(pr.film, later, later); err != nil {
		t.Fatal(err)
	}
	resp, m = pr.pick(t, `{"index":3,"report_id":"`+repID+`"}`)
	wantCode(t, "a report of the file before", resp, m, 409, RefuseReportOutdated)
	if n := pr.picks(t); n != 0 {
		t.Fatalf("%d refused picks were kept", n)
	}
}

// The pick is for one file: another size, modification time or stream list
// ends it, and the next report drops it. A file that only cannot be reached
// keeps its pick, which does not count until the file is back.
func TestSubtitlePickEndsWithItsFile(t *testing.T) {
	for what, change := range map[string]func(t *testing.T, pr *pickRig){
		"size": func(_ *testing.T, pr *pickRig) { pr.files[0].Size++ },
		"modification time": func(t *testing.T, pr *pickRig) {
			later := time.Now().Add(time.Hour)
			if err := os.Chtimes(pr.film, later, later); err != nil {
				t.Fatal(err)
			}
		},
		"streams": func(_ *testing.T, pr *pickRig) {
			pr.files[0].Subtitles = append([]diagnose.Subtitle{{Index: 1, Codec: "ass", Language: "ger"}}, pr.files[0].Subtitles...)
		},
	} {
		t.Run(what, func(t *testing.T) {
			pr := newPickRig(t, &fakeFixer{}, true)
			pr.report(t)
			if resp, m := pr.pick(t, `{"index":3}`); resp.StatusCode != 200 {
				t.Fatalf("pick: %v", m)
			}
			if _, f := pr.report(t); f["action"] != diagnose.ActionMakeSRTSidecar || pr.picks(t) != 1 {
				t.Fatalf("the same file in a new report: %v", f)
			}
			change(t, pr)
			if _, f := pr.report(t); f["remedy"] != diagnose.RemedyReportOnly || f["subtitle_track"] != nil || f["subtitle_choices"] == nil {
				t.Fatalf("the changed file: %v", f)
			}
			if n := pr.picks(t); n != 0 {
				t.Fatal("the pick of a changed file was kept")
			}
		})
	}

	t.Run("unreachable", func(t *testing.T) {
		pr := newPickRig(t, &fakeFixer{}, true)
		pr.report(t)
		if resp, m := pr.pick(t, `{"index":3}`); resp.StatusCode != 200 {
			t.Fatalf("pick: %v", m)
		}
		away := pr.film + ".away"
		if err := os.Rename(pr.film, away); err != nil {
			t.Fatal(err)
		}
		awayID, f := pr.report(t)
		if f["subtitle_track"] != nil || pr.picks(t) != 1 {
			t.Fatalf("away: %v, %d picks", f, pr.picks(t))
		}
		if err := os.Rename(away, pr.film); err != nil {
			t.Fatal(err)
		}
		// A report made while it was away does not say which file it read.
		resp, m := pr.pick(t, `{"index":2,"report_id":"`+awayID+`"}`)
		wantCode(t, "a report of the unreachable file", resp, m, 409, RefuseReportOutdated)
		if _, f := pr.report(t); mustString(f["subtitle_track"]) != `{"index":3,"language":"fre"}` {
			t.Fatalf("back: %v", f)
		}
	})
}

// While the sidecar is off nothing is asked, a pick is refused with the
// reason, and one made before does not count.
func TestSubtitlePickNeedsTheSidecarOn(t *testing.T) {
	pr := newPickRig(t, &fakeFixer{}, false)
	if _, f := pr.report(t); f["subtitle_choices"] != nil || f["remedy"] != diagnose.RemedyReportOnly {
		t.Fatalf("off: %v", f)
	}
	resp, m := pr.pick(t, `{"index":3}`)
	wantCode(t, "off", resp, m, 409, fixqueue.RefuseRemedyOff)
}

// brokenPicks cannot be read.
type brokenPicks struct{ SubtitlePickStore }

func (brokenPicks) SubtitlePicks() ([]diagnose.SubtitlePick, error) {
	return nil, errors.New("database is locked")
}

// Picks that cannot be read offer nothing; a server that keeps none asks
// nothing and says so.
func TestSubtitlePicksUnavailable(t *testing.T) {
	pr := newPickRig(t, &fakeFixer{}, true, func(c *Config) { c.SubtitlePicks = brokenPicks{c.SubtitlePicks} })
	pr.report(t)
	pr.pick(t, `{"index":3}`)
	if _, f := pr.report(t); f["remedy"] != diagnose.RemedyReportOnly || f["subtitle_track"] != nil {
		t.Fatalf("unreadable picks: %v", f)
	}

	pr = newPickRig(t, &fakeFixer{}, true, func(c *Config) { c.SubtitlePicks = nil })
	if _, f := pr.report(t); f["subtitle_choices"] != nil {
		t.Fatalf("no store: %v", f)
	}
	resp, m := pr.pick(t, `{"index":3}`)
	wantCode(t, "no store", resp, m, 503, picksUnavailable)
	resp, m = do(t, "DELETE", pr.url+pickPath+"s-twice", "", "")
	wantCode(t, "no store, clear", resp, m, 503, picksUnavailable)
}

// The pick is the owner's: an agent or a read token neither makes nor clears
// one.
func TestSubtitlePickIsTheOwners(t *testing.T) {
	const env = "env-owner-secret"
	rig := newAccessRig(t, env, func(c *Config) { c.SubtitlePicks = c.Tokens.(*store.Store) })
	for who, code := range map[string]string{"bot": "agent_namespace_only", "viewer": "role_forbidden"} {
		for method, body := range map[string]string{"PUT": `{"index":3}`, "DELETE": ""} {
			if status, m := call(t, method, rig.url+pickPath+"s1", rig.secrets[who], "", body); status != 403 || m["error"] != code {
				t.Errorf("%s %s: %d %v", who, method, status, m)
			}
		}
	}
	if status, m := call(t, "DELETE", rig.url+pickPath+"s1", env, "", ""); status != 404 || m["error"] != "not_found" {
		t.Errorf("owner: %d %v", status, m)
	}
}
