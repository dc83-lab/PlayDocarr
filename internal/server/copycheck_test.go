package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// The evidence of every report row, as the API sends it.
func TestReportRowsCarryTheirEvidence(t *testing.T) {
	r := newReportRig(t)
	r.answer("i1", transcodes("VideoRangeTypeNotSupported"))
	r.answer("i2", plays)
	golden := func(want map[string]string) {
		t.Helper()
		for id, x := range r.newReport() {
			if got := string(mustJSON(x.Evidence)); got != want[id] {
				t.Errorf("%s:\n got %s\nwant %s", id, got, want[id])
			}
		}
	}
	want := map[string]string{
		"i1": `{"ground":"forecast","profile_origin":"client-report","profile_date":"2026-11-30","checked":"2026-11-30","reasons":["HDR type not supported"],"hdr":"sdr"}`,
		"i2": `{"ground":"forecast","profile_origin":"client-report","profile_date":"2026-11-30","checked":"2026-11-30"}`,
		"i3": `{"ground":"rules","profile_origin":"catalogue"}`,
	}
	golden(want)

	r.now = r.now.Add(24 * time.Hour)
	if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Example", Client: capClient, ClientVersion: capVersion,
		ItemID: "i2", SourceID: "s-i2", Method: "DirectPlay", VideoDirect: true, AudioDirect: true, LastSeen: r.now}); err != nil {
		t.Fatal(err)
	}
	want["i2"] = `{"ground":"observed","checked":"2026-12-01"}`
	golden(want)

	// With forecasts off a report is what it was before there were any.
	r.cfg.ForecastEnv = "off"
	r.api = New(r.cfg)
	golden(map[string]string{"i1": "null", "i2": "null", "i3": "null"})
}

func TestTakesRange(t *testing.T) {
	cond := func(rest string) string { return `{"CodecProfiles":[{"Type":"Video",` + rest + `}]}` }
	for profile, want := range map[string]bool{
		`{}`:    true,
		`"odd"`: true,
		cond(`"Codec":"hevc","Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR|HDR10"}]`):                                   false,
		cond(`"Codec":"hevc","Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR|DOVIWithHDR10"}]`):                           true,
		cond(`"Codec":"hevc","Conditions":[{"Condition":"NotEquals","Property":"VideoRangeType","Value":"DOVIWithHDR10"}]`):                               false,
		cond(`"Codec":"hevc","Conditions":[{"Condition":"NotEquals","Property":"VideoRangeType","Value":"DOVI"}]`):                                        true,
		cond(`"Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR"}]`):                                                        false,
		cond(`"Codec":"h264","Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR"}]`):                                         true,
		cond(`"Codec":"-hevc","Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR"}]`):                                        true,
		cond(`"Codec":"hevc","Container":"mp4","Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR"}]`):                       true,
		cond(`"Codec":"hevc","ApplyConditions":[{}],"Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR"}]`):                  true,
		cond(`"Codec":"hevc","Conditions":[{"Condition":"LessThanEqual","Property":"VideoBitDepth","Value":"10"}]`):                                       true,
		`{"CodecProfiles":[{"Type":"VideoAudio","Codec":"ac3","Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR"}]}]}`:      true,
		cond(`"Codec":"h265","Conditions":[{"Condition":"Equals","Property":"VideoRangeType","Value":"DOVIWithHDR10"}]`):                                  true,
		cond(`"Codec":"av1,hevc","Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR| doviwithhdr10 "}]`):                     true,
		cond(`"Codec":"hevc","Container":"mkv,mp4","Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR|DOVIWithHDR10Plus"}]`): false,
	} {
		if got := takesRange(json.RawMessage(profile), "DOVIWithHDR10"); got != want {
			t.Errorf("%v for %s", got, profile)
		}
	}
	if plannedRange(diagnose.File{Video: &diagnose.Video{Range: "DOVIWithELHDR10Plus"}}) != "DOVIWithHDR10Plus" ||
		plannedRange(diagnose.File{Video: &diagnose.Video{Range: "DOVIWithEL"}}) != "DOVIWithHDR10" {
		t.Fatal("planned range")
	}
}

// copyRig is a fix rig whose player sent a device report with these range
// types and was seen transcoding every profile 7 file.
func copyRig(t *testing.T, ranges string, forecast bool) (*analysisRig, *fakeFixer, string) {
	t.Helper()
	rig, ff, rep, _ := evidenceRig(t, evidenceOpts{ranges: ranges, forecast: forecast, observed: true})
	return rig, ff, rep
}

// evidenceOpts says what stands behind the rig's report: playback seen on the
// player, the media server's answers, or both.
type evidenceOpts struct {
	ranges   string
	forecast bool
	observed bool // every profile 7 file was seen transcoding
	// observedReasons: the reasons of that playback; nil = the HDR type.
	observedReasons []string
	answers         []string // the media server's transcode reasons for every profile 7 file, nil = no answer
	// noFix: the evidence leaves no fix to analyse for, so no analysis is
	// waited for.
	noFix bool
}

// answeringLib is a media server that says its version; its dry run is never
// asked in these tests, the answers are stored beforehand.
type answeringLib struct{ fakeLib }

func (answeringLib) Info(context.Context) (mediaserver.Info, error) {
	return mediaserver.Info{Kind: "jellyfin", Version: "12.4.0"}, nil
}

func (answeringLib) Forecast(context.Context, mediaserver.ForecastRequest) (mediaserver.Forecast, error) {
	return mediaserver.Forecast{}, errors.New("not asked in this test")
}

// evidenceRig is a fix rig whose player sent a device report with these
// range types; it gives the rig, the fixer, the newest report and the store.
func evidenceRig(t *testing.T, o evidenceOpts) (*analysisRig, *fakeFixer, string, *store.Store) {
	t.Helper()
	ff := &fakeFixer{}
	at := time.Now().UTC().Add(-time.Hour)
	var db *store.Store
	rig := newRigWithFixes(t, "", ff.run, func(c *Config) {
		db = c.Forecasts.(*store.Store)
		p := prof
		p.MatchClients = []string{capClient}
		c.Profiles, c.Observed, c.Players = []diagnose.Profile{p}, db, db
		if o.forecast {
			c.ForecastEnv = "on"
		}
		for _, src := range []string{"s-mel", "s-fel"} {
			if !o.observed {
				break
			}
			reasons := o.observedReasons
			if reasons == nil {
				reasons = []string{"VideoRangeTypeNotSupported"}
			}
			if err := db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Example TV Box", Client: capClient, ClientVersion: capVersion,
				ItemID: "i" + src, SourceID: src, Method: "Transcode", Reasons: reasons, LastSeen: at}); err != nil {
				t.Fatal(err)
			}
		}
		pid := players.ID("box", capClient)
		if err := db.SaveConfirmation(players.Confirmation{ID: pid, DeviceID: "box", Client: capClient,
			State: players.StateMine, OpensIn: players.OpensInApp, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
		cp, ok := players.NewClientProfile("box", "Example TV Box", capClient, capVersion, json.RawMessage(
			`{"Name":"a","MaxStreamingBitrate":80000000,"DirectPlayProfiles":[{"Type":"Video","Container":"mkv"}],
			"CodecProfiles":[{"Type":"Video","Codec":"hevc","Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"`+o.ranges+`"}]}]}`), at)
		if !ok {
			t.Fatal("no profile")
		}
		cp.Origin, cp.PlayerID, cp.Captured = players.OriginClientReport, pid, at
		if err := db.SaveClientProfile(cp); err != nil {
			t.Fatal(err)
		}
		if o.answers == nil {
			return
		}
		c.Library = answeringLib{c.Library.(fakeLib)}
		for _, src := range []string{"s-mel", "s-fel"} {
			saveAnswer(t, db, cp, src, func(f *diagnose.Forecast) { f.Transcode, f.Reasons = true, o.answers })
		}
	})
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	if o.noFix {
		return rig, ff, rep["id"].(string), db
	}
	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+rep["id"].(string)+`"}`)
	waitDone(t, rig.url, 2)
	_, rep = do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	return rig, ff, rep["id"].(string), db
}

// saveAnswer stores the media server's answer for a profile 7 file of the rig
// under the player's key for this device report and the server version
// answeringLib says.
func saveAnswer(t *testing.T, db *store.Store, cp players.ClientProfile, src string, change func(*diagnose.Forecast)) {
	t.Helper()
	f := diagnose.Forecast{ForecastKey: diagnose.ForecastKey{ItemID: "i" + src, SourceID: src, FileMTime: rigMTime.Unix(),
		PlayerID:           players.ID("box", capClient),
		ProfileFingerprint: cp.Hash, ClientVersion: capVersion, ServerVersion: "12.4.0", Scenario: diagnose.Scenario(80000000, false)},
		HDROutcome: diagnose.HDRSDR, Checked: time.Now().UTC().Add(-time.Hour)}
	change(&f)
	if err := db.SaveForecast(f); err != nil {
		t.Fatal(err)
	}
}

func TestCopyInAFormatThePlayerDoesNotTakeIsNotQueued(t *testing.T) {
	rig, ff, rep := copyRig(t, "SDR|HDR10|HLG", true)
	for _, body := range []string{`{"source_ids":["s-mel"]}`, `{"report_id":"` + rep + `"}`, `{"source_ids":["s-fel"],"approve_lossy":true}`} {
		_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", body)
		if m["queued"] != float64(0) || refusalCodes(m) != RefuseCopyFormat {
			t.Fatalf("%s: %v", body, m)
		}
		why := m["refused"].([]any)[0].(map[string]any)["reason"].(string)
		if !strings.HasPrefix(why, "the copy would be Dolby Vision profile 8.1 with HDR10, and Example TV Box says it does not play that directly (its own device report, ") ||
			!strings.HasSuffix(why, "); a copy would not help") {
			t.Fatal(why)
		}
	}
	if len(ff.Jobs()) != 0 {
		t.Fatalf("a fix ran: %+v", ff.Jobs())
	}
}

func TestCopyInAFormatThePlayerTakesIsQueued(t *testing.T) {
	for name, c := range map[string]struct {
		ranges   string
		forecast bool
	}{"supported": {"SDR|HDR10|DOVIWithHDR10", true}, "forecasts off": {"SDR", false}} {
		t.Run(name, func(t *testing.T) {
			rig, _, _ := copyRig(t, c.ranges, c.forecast)
			_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
			if m["queued"] != float64(1) || refusalCodes(m) != "" {
				t.Fatalf("%v", m)
			}
			waitFixes(t, rig.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
		})
	}
}

// doneFixes is a fix worker of which only the records are asked.
type doneFixes struct {
	Fixer
	recs []fixqueue.Record
}

func (f doneFixes) Status() fixqueue.Status             { return fixqueue.Status{On: true} }
func (f doneFixes) Records() ([]fixqueue.Record, error) { return f.recs, nil }
func (f doneFixes) KeptTotals() (fixqueue.KeptTotals, error) {
	return fixqueue.KeptTotals{}, nil
}

func TestCopyThatPlaysWorseThanItsOriginalIsMarked(t *testing.T) {
	kept := func(f *diagnose.Forecast) {
		f.Transcode, f.VideoCodec, f.HDROutcome = true, "hevc", diagnose.HDRKept
	}
	// An older app was seen before the current one: the player stays on the
	// current version and its device report.
	when := func(r *forecastRig, version string) time.Time {
		if version != capVersion {
			return r.now.Add(-time.Hour)
		}
		return r.now
	}
	observedOf := func(item, version, method string) func(*forecastRig) {
		return func(r *forecastRig) {
			if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Example", Client: capClient, ClientVersion: version,
				ItemID: item, SourceID: "s-" + item, Method: method, LastSeen: when(r, version)}); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	observed := func(method string) func(*forecastRig) { return observedOf("i1", capVersion, method) }
	answers := func(orig, copied func(*diagnose.Forecast)) func(*forecastRig) {
		return func(r *forecastRig) {
			if orig != nil {
				r.answer("i1", orig)
			}
			if copied != nil {
				r.answer("i2", copied)
			}
		}
	}
	both := func(a, b func(*forecastRig)) func(*forecastRig) { return func(r *forecastRig) { a(r); b(r) } }
	for name, c := range map[string]struct {
		set    func(*forecastRig)
		reason string
	}{
		"direct becomes transcode": {answers(plays, transcodes("VideoCodecNotSupported")),
			"Jellyfin would transcode the copy on Example, and it plays the original directly there"},
		"seen direct becomes transcode": {both(answers(nil, transcodes()), observed("DirectPlay")),
			"Jellyfin would transcode the copy on Example, and the original was seen playing directly there"},
		"HDR kept becomes SDR": {answers(kept, transcodes()),
			"the copy would drop to SDR on Example, and the original keeps HDR there"},
		"the copy plays":       {answers(transcodes(), plays), ""},
		"both play":            {answers(plays, plays), ""},
		"both transcode alike": {answers(transcodes(), transcodes()), ""},
		"seen transcoding":     {both(answers(nil, transcodes()), observed("Transcode")), ""},
		// What was seen outranks the answer, but only under the app version in use.
		"the copy was seen playing": {both(answers(plays, transcodes()), observedOf("i2", capVersion, "DirectPlay")), ""},
		"the copy was seen playing on an older app": {both(answers(plays, transcodes("VideoCodecNotSupported")), observedOf("i2", "0.19.0", "DirectPlay")),
			"Jellyfin would transcode the copy on Example, and it plays the original directly there"},
		"the copy was not asked":     {answers(plays, nil), ""},
		"the original was not asked": {answers(nil, transcodes()), ""},
		"the device report changed": {both(answers(plays, transcodes()), func(r *forecastRig) {
			r.now = r.now.Add(time.Minute)
			r.bind(capVersion, "b", "mkv,mp4")
		}), ""},
		"two server versions": {both(answers(plays, nil), func(r *forecastRig) {
			_, url, _, _ := r.cfg.Media.snapshot()
			targets, _ := r.api.forecastTargets("12.5.0", url)
			f := diagnose.Forecast{ForecastKey: targets[0].keyFor(diagnose.File{ItemID: "i2", SourceID: "s-i2"}), Checked: r.now}
			transcodes()(&f)
			if err := r.db.SaveForecast(f); err != nil {
				r.t.Fatal(err)
			}
		}), ""},
		"not listed yet": {both(answers(plays, transcodes()), func(r *forecastRig) { r.report("i1") }), ""},
		"forecasts off":  {both(answers(plays, transcodes()), func(r *forecastRig) { r.cfg.ForecastEnv = "off" }), ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newForecastRig(t)
			r.now = r.now.Add(time.Minute) // the report that lists the copy is the newest
			r.cfg.Fixes = doneFixes{recs: []fixqueue.Record{
				{ID: "f1", SourceID: "s-i1", ItemID: "i1", Title: "Sample Film (2020)", State: fixqueue.StateDone,
					ServerPath: "/media/Sample Film (2020)/Sample Film.mkv",
					Result:     &fix.Result{Sibling: "/library/Sample Film (2020)/Sample Film - direct play.mkv"}},
				{ID: "f2", SourceID: "s-i3", ItemID: "i3", State: fixqueue.StateQueued, ServerPath: "/media/b.mkv"},
			}}
			row := func(id, path string) diagnose.Result {
				return diagnose.Result{File: diagnose.File{ItemID: id, SourceID: "s-" + id, Path: path}}
			}
			if err := r.cfg.Reports.SaveReport(Report{ID: "listed", CreatedAt: r.now, Results: []diagnose.Result{
				row("i1", "/media/Sample Film (2020)/Sample Film.mkv"),
				row("i2", "/media/Sample Film (2020)/Sample Film - direct play.mkv")}}); err != nil {
				t.Fatal(err)
			}
			r.api = New(r.cfg)
			r.now = r.now.Add(time.Minute)
			c.set(r)
			r.api = New(r.cfg)
			w := httptest.NewRecorder()
			r.api.Handler().ServeHTTP(w, localRequest("GET", "/api/v1/fixes", nil))
			var a struct{ Fixes []json.RawMessage }
			if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != 200 || len(a.Fixes) != 2 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			var f1 struct {
				ID, Title  string
				Regression *json.RawMessage
			}
			json.Unmarshal(a.Fixes[0], &f1)
			if f1.ID != "f1" || f1.Title != "Sample Film (2020)" || strings.Contains(string(a.Fixes[1]), "regression") {
				t.Fatalf("%s", w.Body)
			}
			got, want := "", ""
			if f1.Regression != nil {
				got = string(*f1.Regression)
			}
			if c.reason != "" {
				want = `{"player_id":"` + r.pid + `","player":"Example","reason":"` + c.reason + `","checked":"2026-11-30T02:02:00Z"}`
			}
			if got != want {
				t.Fatalf("\n got %s\nwant %s", got, want)
			}
		})
	}
}

// A published copy is a file of its own: once listed, the runner asks about it
// like about any other.
func TestCopyIsAskedAboutOnceItIsListed(t *testing.T) {
	r := newForecastRig(t)
	r.step("i1")
	r.later()
	r.step("i1,i2")
	r.now = r.now.Add(time.Minute)
	r.report("i1", "i2", "copy")
	r.step("i1,i2,copy")
}
