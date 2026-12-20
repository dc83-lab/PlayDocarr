package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
)

// newReportRig is a forecast rig whose device profile describes its player.
func newReportRig(t *testing.T) *forecastRig {
	r := newForecastRig(t)
	p := prof
	p.MatchClients = []string{capClient}
	r.cfg.Profiles = []diagnose.Profile{p}
	r.api = New(r.cfg)
	return r
}

// answer stores the server's answer for a file under the player's current key.
func (r *forecastRig) answer(id string, change func(*diagnose.Forecast)) {
	r.t.Helper()
	_, url, _, _ := r.cfg.Media.snapshot()
	targets, err := r.api.forecastTargets("12.4.0", url)
	if err != nil || len(targets) != 1 {
		r.t.Fatalf("%v %v", targets, err)
	}
	f := diagnose.Forecast{ForecastKey: targets[0].keyFor(diagnose.File{ItemID: id, SourceID: "s-" + id}), Checked: r.now}
	change(&f)
	if err := r.db.SaveForecast(f); err != nil {
		r.t.Fatal(err)
	}
}

func plays(f *diagnose.Forecast) { f.DirectPlay, f.HDROutcome = true, diagnose.HDRNone }

func transcodes(reasons ...string) func(*diagnose.Forecast) {
	return func(f *diagnose.Forecast) {
		f.Transcode, f.Reasons, f.VideoCodec, f.HDROutcome = true, reasons, "h264", diagnose.HDRSDR
	}
}

// newReport builds a report through the API and gives its results by item.
func (r *forecastRig) newReport() map[string]diagnose.Result {
	r.t.Helper()
	w := httptest.NewRecorder()
	r.api.Handler().ServeHTTP(w, localRequest("POST", "/api/v1/reports", strings.NewReader(`{"profile_id":"p"}`)))
	var rep Report
	if err := json.Unmarshal(w.Body.Bytes(), &rep); w.Code != 201 || err != nil {
		r.t.Fatalf("%d %s", w.Code, w.Body)
	}
	out := map[string]diagnose.Result{}
	n := 0
	for _, x := range rep.Results {
		out[x.File.ItemID] = x
		n += len(x.Findings)
	}
	sum := 0
	for _, k := range rep.Summary.ByRemedy {
		sum += k
	}
	if len(out) != 3 || sum != n { // the summary is of what the report shows
		r.t.Fatalf("%d results, %d findings, %+v", len(out), n, rep.Summary)
	}
	return out
}

func findingOf(x diagnose.Result, code string) diagnose.Finding {
	for _, f := range x.Findings {
		if f.Code == code {
			return f
		}
	}
	return diagnose.Finding{}
}

func TestReportUsesTheForecasts(t *testing.T) {
	r := newReportRig(t)
	r.answer("i1", plays)
	r.answer("i2", transcodes("AudioChannelsNotSupported"))
	res := r.newReport()
	if x := res["i1"]; x.Verdict != diagnose.Unknown || x.Findings[0].Code != diagnose.FindingForecastPlays ||
		x.Findings[0].Reason != "Jellyfin says this file plays directly on Example (its own device report, 2026-11-30)" ||
		findingOf(x, diagnose.FindingDVProfile7).Action != "" {
		t.Fatalf("%+v", x)
	}
	if x := res["i2"]; x.Verdict != diagnose.NoDirectPlay || x.Provenance.Tier != diagnose.TierForecast ||
		findingOf(x, diagnose.FindingForecastNotDirect).Remedy != diagnose.RemedyAdvice {
		t.Fatalf("%+v", x)
	}
	// Only the general rules say i3 will not play.
	if f := findingOf(res["i3"], "container"); f.Remedy != diagnose.RemedyAdvice || f.Action != "" || f.Explain != diagnose.ExplainStaticOnly {
		t.Fatalf("%+v", f)
	}

	r.answer("i1", transcodes("VideoRangeTypeNotSupported"))
	r.answer("i3", transcodes("ContainerNotSupported"))
	res = r.newReport()
	if x := res["i1"]; x.Provenance.Tier != diagnose.TierForecast || findingOf(x, diagnose.FindingDVProfile7).Action != "dv_p7_to_p81" ||
		!strings.Contains(findingOf(x, diagnose.FindingForecastNotDirect).Reason, "HDR type not supported; the transcode drops to SDR") {
		t.Fatalf("%+v", x)
	}
	if f := findingOf(res["i3"], "container"); f.Remedy != diagnose.RemedyLossless || f.Action != "remux_container" {
		t.Fatalf("%+v", f)
	}

	// What was seen has the last word.
	if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Example", Client: capClient, ClientVersion: capVersion,
		ItemID: "i1", SourceID: "s-i1", Method: "DirectPlay", VideoDirect: true, AudioDirect: true, LastSeen: r.now}); err != nil {
		t.Fatal(err)
	}
	x := r.newReport()["i1"]
	if x.Verdict != diagnose.Unknown || x.Findings[0].Code != "observed_plays_against_forecast" {
		t.Fatalf("%+v", x)
	}
	for _, f := range x.Findings {
		if f.Action != "" || f.Remedy != diagnose.RemedyNone {
			t.Fatalf("an action survived: %+v", f)
		}
	}
}

func TestReportWithForecastsOffIgnoresStoredAnswers(t *testing.T) {
	r := newReportRig(t)
	r.answer("i1", plays)
	r.cfg.ForecastEnv = "off"
	r.api = New(r.cfg)
	res := r.newReport()
	if x := res["i1"]; x.Verdict != diagnose.NoDirectPlay || x.Provenance.Tier != diagnose.TierCommunityProfile ||
		findingOf(x, diagnose.FindingDVProfile7).Action != "dv_p7_to_p81" {
		t.Fatalf("%+v", x)
	}
	if f := findingOf(res["i3"], "container"); f.Remedy != diagnose.RemedyLossless {
		t.Fatalf("%+v", f)
	}
}

// An answer whose key no longer describes the player is not used.
func TestReportDoesNotUseAnOldAnswer(t *testing.T) {
	for name, change := range map[string]func(r *forecastRig){
		"stale report": func(r *forecastRig) {
			cp := r.bind(capVersion, "a", "mkv")
			cp.StaleReason = "a newer app version was observed"
			r.save(cp)
		},
		"newer app":          func(r *forecastRig) { r.seen("0.21.0") },
		"another report":     func(r *forecastRig) { r.bind(capVersion, "b", "mkv,mp4") },
		"server upgraded":    func(r *forecastRig) { r.jf.version = "12.5.0" },
		"accepts every file": func(r *forecastRig) { r.bind(capVersion, "open", "") },
		"another profile chosen": func(r *forecastRig) {
			r.db.SaveConfirmation(players.Confirmation{ID: r.pid, DeviceID: "box", Client: capClient, ProfileID: "other",
				State: players.StateMine, OpensIn: players.OpensInApp, UpdatedAt: r.now})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newReportRig(t)
			r.answer("i1", plays)
			if x := r.newReport()["i1"]; x.Verdict != diagnose.Unknown {
				t.Fatalf("not used at all: %+v", x)
			}
			r.now = r.now.Add(time.Minute)
			change(r)
			x := r.newReport()["i1"]
			if x.Verdict != diagnose.NoDirectPlay || x.Provenance.Tier != diagnose.TierCommunityProfile {
				t.Fatalf("%+v", x)
			}
		})
	}
}

func TestReportFailsWhenTheServerDoesNotSayItsVersion(t *testing.T) {
	r := newReportRig(t)
	r.answer("i1", plays)
	r.jf.version = ""
	w := httptest.NewRecorder()
	r.api.Handler().ServeHTTP(w, localRequest("POST", "/api/v1/reports", strings.NewReader(`{"profile_id":"p"}`)))
	if w.Code != 502 || !strings.Contains(w.Body.String(), "media_server_error") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestWatchMarksTheBoundReportStaleWhenANewerAppPlays(t *testing.T) {
	r := newReportRig(t)
	play := func(version string) players.Player {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Watch(ctx, fakeSessions{Playing: []diagnose.Observation{{DeviceID: "box", Device: "Example", Client: capClient, ClientVersion: version,
			ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: r.now}}}, r.db, time.Hour, t.Logf, nil)
		ps, err := r.api.playerList()
		if err != nil || len(ps) != 1 {
			t.Fatalf("%v %+v", err, ps)
		}
		return ps[0]
	}
	r.now = r.now.Add(time.Minute)
	if p := play(capVersion); !p.ForecastReady {
		t.Fatal(p.ForecastWhy)
	}
	r.now = r.now.Add(time.Minute)
	if p := play("0.21.0"); p.ForecastReady || p.ForecastWhy != players.StaleVersion("0.21.0") {
		t.Fatalf("%v %q", p.ForecastReady, p.ForecastWhy)
	}
	cps, err := r.db.ClientProfiles(false)
	if err != nil || len(cps) != 1 || cps[0].StaleReason != players.StaleVersion("0.21.0") {
		t.Fatalf("%v %+v", err, cps)
	}
}

func TestFixOfAFileOnlyTheRulesBlameIsRefused(t *testing.T) {
	ff := &fakeFixer{}
	rig := newRigWithFixes(t, "", ff.run, func(c *Config) { c.ForecastEnv = "on" })
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+rep["id"].(string)+`"}`)
	waitDone(t, rig.url, 2)
	// First the report made before the analysis, then one that knows its result.
	for i := 0; i < 2; i++ {
		_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel","s-plain"]}`)
		if m["queued"] != float64(0) || refusalCodes(m) != RefuseNeedsEvidence+","+RefuseNotLossless {
			t.Fatalf("%v", m)
		}
		_, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"report_id":"`+rep["id"].(string)+`"}`)
		if m["queued"] != float64(0) || len(ff.Jobs()) != 0 {
			t.Fatalf("%v", m)
		}
		_, rep = do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	}
	if !strings.Contains(string(mustJSON(rep)), diagnose.ExplainStaticOnly) {
		t.Fatal("the report does not say why nothing is proposed")
	}
}
