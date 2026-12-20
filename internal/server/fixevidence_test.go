package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// upgrade records a play by a newer version of the app on the rig's player:
// what was seen and answered under the old version is no longer current.
func upgrade(t *testing.T, db *store.Store) {
	t.Helper()
	if err := db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Example TV Box", Client: capClient, ClientVersion: "0.21.0",
		ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
}

// A fix request is checked against the evidence that is current when it is
// made, not the tier the report saved (release defect A4).
func TestFixRequestIsCheckedAgainstCurrentEvidence(t *testing.T) {
	const ranges = "SDR|HDR10|DOVIWithHDR10"
	rangeAnswer := []string{"VideoRangeTypeNotSupported"}
	// playedDirectly records a direct playback of s-mel under version, seen
	// at; a player's current app version is the one seen last.
	playedDirectly := func(version string, at time.Time) func(*testing.T, *store.Store) {
		return func(t *testing.T, db *store.Store) {
			if err := db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Example TV Box", Client: capClient,
				ClientVersion: version, ItemID: "is-mel", SourceID: "s-mel", Method: "DirectPlay", LastSeen: at}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		o     evidenceOpts
		after func(*testing.T, *store.Store)
		queue bool
		why   string // the refusal of s-mel; "" = explainNotCurrent
	}{
		"forecasts off, played directly under the current app since": {o: evidenceOpts{ranges: ranges, observed: true},
			after: playedDirectly(capVersion, time.Now().UTC()), why: explainPlayedDirectly},
		"forecasts off, played directly under an older app": {o: evidenceOpts{ranges: ranges, observed: true},
			after: playedDirectly("0.19.0", time.Now().UTC().Add(-3*time.Hour)), queue: true},
		"observed under the current app":    {o: evidenceOpts{ranges: ranges, forecast: true, observed: true}, queue: true},
		"observed under an older app":       {o: evidenceOpts{ranges: ranges, forecast: true, observed: true}, after: upgrade},
		"answered under the current key":    {o: evidenceOpts{ranges: ranges, forecast: true, answers: rangeAnswer}, queue: true},
		"answered under an older app":       {o: evidenceOpts{ranges: ranges, forecast: true, answers: rangeAnswer}, after: upgrade},
		"forecasts off, app upgraded since": {o: evidenceOpts{ranges: ranges, observed: true}, after: upgrade, queue: true},
		"the current answer now says it plays": {o: evidenceOpts{ranges: ranges, forecast: true, answers: rangeAnswer},
			after: func(t *testing.T, db *store.Store) {
				cps, err := db.ClientProfiles(false)
				if err != nil || len(cps) != 1 {
					t.Fatalf("%v %+v", err, cps)
				}
				saveAnswer(t, db, cps[0], "s-mel", func(f *diagnose.Forecast) {
					f.DirectPlay, f.HDROutcome, f.Checked = true, diagnose.HDRNone, time.Now().UTC()
				})
			}},
		"seen playing directly under the current app since": {o: evidenceOpts{ranges: ranges, forecast: true, observed: true},
			after: playedDirectly(capVersion, time.Now().UTC())},
	} {
		t.Run(name, func(t *testing.T) {
			rig, ff, rep, db := evidenceRig(t, c.o)
			if c.after != nil {
				c.after(t, db)
			}
			// The whole report first: a file without current evidence is
			// skipped silently there.
			_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"report_id":"`+rep+`"}`)
			if want := map[bool]float64{true: 1, false: 0}[c.queue]; m["queued"] != want || refusalCodes(m) != "" {
				t.Fatalf("report-wide: %v", m)
			}
			if c.queue {
				return
			}
			_, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
			if m["queued"] != float64(0) || refusalCodes(m) != RefuseNeedsEvidence {
				t.Fatalf("%v", m)
			}
			want := c.why
			if want == "" {
				want = explainNotCurrent
			}
			if why := m["refused"].([]any)[0].(map[string]any)["reason"]; why != want {
				t.Fatalf("%v", why)
			}
			if len(ff.Jobs()) != 0 {
				t.Fatalf("a fix ran: %+v", ff.Jobs())
			}
		})
	}
}

func TestEvidenceSupportsOnlyTheCurrentVersionAndNoDirectPlay(t *testing.T) {
	f := diagnose.File{ItemID: "i1", SourceID: "s1", Size: 10}
	pid := players.ID("box", capClient)
	p := players.Player{ID: pid, DeviceID: "box", Client: capClient, ClientVersion: "2"}
	seen := func(version, method string, at int) diagnose.Observation {
		return diagnose.Observation{DeviceID: "box", Client: capClient, ClientVersion: version, ItemID: "i1", SourceID: "s1",
			Method: method, LastSeen: time.Date(2026, 12, 1, at, 0, 0, 0, time.UTC)}
	}
	answer := func(size int64, direct bool, reasons ...string) diagnose.Forecast {
		return diagnose.Forecast{ForecastKey: diagnose.ForecastKey{ItemID: "i1", SourceID: "s1", FileSize: size, PlayerID: pid},
			DirectPlay: direct, Transcode: !direct, Reasons: reasons}
	}
	for name, c := range map[string]struct {
		ev   *fixEvidence
		want bool
	}{
		"nothing known":                 {ev: &fixEvidence{players: []players.Player{p}}},
		"no evidence read":              {ev: nil},
		"transcoded on the current app": {ev: &fixEvidence{players: []players.Player{p}, obs: []diagnose.Observation{seen("2", "Transcode", 1)}}, want: true},
		"transcoded on an older app":    {ev: &fixEvidence{players: []players.Player{p}, obs: []diagnose.Observation{seen("1", "Transcode", 2)}}},
		"newest current play direct": {ev: &fixEvidence{players: []players.Player{p},
			obs: []diagnose.Observation{seen("2", "Transcode", 1), seen("2", "DirectPlay", 2)}}},
		"current plays disagree, direct older": {ev: &fixEvidence{players: []players.Player{p},
			obs: []diagnose.Observation{seen("2", "DirectPlay", 1), seen("2", "Transcode", 2)}}},
		"answer names the cause":       {ev: &fixEvidence{forecasts: []diagnose.Forecast{answer(10, false, "VideoRangeTypeNotSupported")}}, want: true},
		"answer gives another cause":   {ev: &fixEvidence{forecasts: []diagnose.Forecast{answer(10, false, "AudioCodecNotSupported")}}},
		"answer for another file size": {ev: &fixEvidence{forecasts: []diagnose.Forecast{answer(9, false, "VideoRangeTypeNotSupported")}}},
		"one answer says it plays": {ev: &fixEvidence{forecasts: []diagnose.Forecast{
			answer(10, false, "VideoRangeTypeNotSupported"), answer(10, true)}}},
		"answer supports, current play direct": {ev: &fixEvidence{forecasts: []diagnose.Forecast{answer(10, false, "VideoRangeTypeNotSupported")},
			players: []players.Player{p}, obs: []diagnose.Observation{seen("2", "DirectPlay", 1)}}},
	} {
		if got := c.ev.supports(diagnose.FindingDVProfile7, f); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// A profile 7 finding a current answer already turned into advice is not a
// fix waiting for evidence: it is refused as not_lossless, not needs_evidence.
func TestAdviceOnlyFindingIsNotAskedForEvidence(t *testing.T) {
	s := &Server{cfg: Config{ForecastEnv: "on", Forecasts: &store.Store{}}}
	x := diagnose.Result{Verdict: diagnose.NoDirectPlay, File: diagnose.File{ItemID: "i1", SourceID: "s1"},
		Provenance: diagnose.Provenance{Tier: diagnose.TierForecast},
		Findings:   []diagnose.Finding{{Code: diagnose.FindingDVProfile7, Remedy: diagnose.RemedyAdvice}}}
	if diagnose.StaticOnly(x) {
		t.Skip("fixture is static-only; the case needs a forecast-tier result")
	}
	if why := s.lacksEvidence(x, &fixEvidence{}); why != "" {
		t.Fatalf("advice-only finding refused as needs_evidence: %s", why)
	}
}

// A streaming limit is advice beside the rules' findings, never in place of
// them: Jellyfin checks nothing else once the bitrate is over the limit, so
// the profile 7 finding stays, its fix waiting as advice until the film is
// played under the limit, and the report names the cap too.
func TestBitrateCapIsAdviceBesideTheFix(t *testing.T) {
	const ranges = "SDR|HDR10|DOVIWithHDR10"
	rig, _, rep, _ := evidenceRig(t, evidenceOpts{ranges: ranges, forecast: true,
		answers: []string{"ContainerBitrateExceedsLimit"}, noFix: true})
	_, got := do(t, "GET", rig.url+"/api/v1/reports/"+rep, "", "")
	sum, _ := got["summary"].(map[string]any)
	if by, _ := sum["by_finding"].(map[string]any); by[diagnose.FindingPlayerBitrateCap] != float64(2) {
		t.Fatalf("the report does not name the cap for both files: %v", sum)
	}
	// The answer names no cause the fix removes: the fix waits, and a named
	// request says what to do (raise the limit, play the film again).
	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"report_id":"`+rep+`"}`)
	if m["queued"] != float64(0) || refusalCodes(m) != "" {
		t.Fatalf("report-wide, the cap beside the profile 7 fix: %v", m)
	}
	_, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
	if m["queued"] != float64(0) || refusalCodes(m) != RefusePlayerSetting || !strings.Contains(fmt.Sprint(m["refused"]), "checked nothing else") {
		t.Fatalf("named, the cap beside the profile 7 fix: %v", m)
	}

	// A playback over the streaming limit says nothing about the file either.
	rig, _, _, _ = evidenceRig(t, evidenceOpts{ranges: ranges, forecast: true, observed: true,
		observedReasons: []string{"ContainerBitrateExceedsLimit"}, answers: []string{"ContainerBitrateExceedsLimit"}, noFix: true})
	_, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
	if m["queued"] != float64(0) || refusalCodes(m) != RefusePlayerSetting {
		t.Fatalf("named, a playback over the limit: %v", m)
	}

	// The bitrate beside the HDR type: the HDR type decides, as before.
	rig, _, rep, _ = evidenceRig(t, evidenceOpts{ranges: ranges, forecast: true,
		answers: []string{"VideoRangeTypeNotSupported", "ContainerBitrateExceedsLimit"}})
	_, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"report_id":"`+rep+`"}`)
	if m["queued"] != float64(1) || refusalCodes(m) != "" {
		t.Fatalf("report-wide, another reason beside the bitrate: %v", m)
	}
}
