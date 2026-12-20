package server

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// playedWith is a playback of file by the rig's player now, with the film's
// track on (-1 = the server did not say what was on).
func playedWith(file diagnose.File, method string, track int, reasons ...string) diagnose.Observation {
	o := diagnose.Observation{DeviceID: "box", Device: "Example TV Box", Client: capClient, ClientVersion: capVersion,
		ItemID: file.ItemID, SourceID: file.SourceID, Method: method, Reasons: reasons, LastSeen: time.Now().UTC()}
	if track >= 0 {
		o.Selection, o.SubtitleIndex = diagnose.SelectionTrack, &track
	}
	return o
}

// The same app played the film directly with its SRT track on and converted it
// with its ASS track on: the report offers the sidecar for that track, and the
// direct fix queue and a plan take it, forecasts on or off, also when the media
// server's answer is that the film plays. A direct playback that does not say
// what was on refuses it, as any direct playback did before.
func TestTheFixGateFollowsTheSubtitleRuleOfTheReport(t *testing.T) {
	film := assFile("s-ass", "Styled Film (2024)", diagnose.Subtitle{Index: 3, Codec: "ass", Language: "ukr"},
		diagnose.Subtitle{Index: 4, Codec: "subrip", Language: "eng"})
	for name, c := range map[string]struct{ forecast, answer bool }{
		"forecasts off":                    {},
		"forecasts on, no answer":          {forecast: true},
		"forecasts on, the answer is play": {forecast: true, answer: true},
	} {
		t.Run(name, func(t *testing.T) {
			var cp players.ClientProfile
			pr := newPlanRigWith(t, planRigSetup{change: func(cfg *Config, db *store.Store) {
				p := prof
				p.MatchClients = []string{capClient}
				cfg.Library = answeringLib{fakeLib{[]diagnose.File{film}}}
				cfg.Profiles, cfg.Observed, cfg.Players = []diagnose.Profile{p}, db, db
				if !c.forecast {
					return
				}
				cfg.ForecastEnv = "on"
				at, pid := time.Now().UTC().Add(-time.Hour), players.ID("box", capClient)
				if err := db.SaveConfirmation(players.Confirmation{ID: pid, DeviceID: "box", Client: capClient,
					State: players.StateMine, OpensIn: players.OpensInApp, UpdatedAt: at}); err != nil {
					t.Fatal(err)
				}
				var ok bool
				if cp, ok = players.NewClientProfile("box", "Example TV Box", capClient, capVersion, json.RawMessage(
					`{"Name":"a","MaxStreamingBitrate":80000000,"DirectPlayProfiles":[{"Type":"Video","Container":"mkv"}]}`), at); !ok {
					t.Fatal("no profile")
				}
				cp.Origin, cp.PlayerID, cp.Captured = players.OriginClientReport, pid, at
				if err := db.SaveClientProfile(cp); err != nil {
					t.Fatal(err)
				}
			}})
			writeFilm(t, pr.root, "Styled Film (2024)", ".mkv")
			save := func(o diagnose.Observation) {
				t.Helper()
				if err := pr.db.SaveObservation(o); err != nil {
					t.Fatal(err)
				}
			}
			save(playedWith(film, "Transcode", 3, "SubtitleCodecNotSupported"))
			save(playedWith(film, "DirectPlay", 4))
			newReport := func() map[string]any {
				t.Helper()
				_, rep := do(t, "POST", pr.url+"/api/v1/reports", "", `{"device_id":"`+pr.devID+`"}`)
				return rep
			}
			rep := newReport()
			if c.answer {
				stored, err := pr.api.cfg.Reports.Report(rep["id"].(string))
				if err != nil || stored == nil {
					t.Fatalf("%v %v", stored, err)
				}
				saveAnswer(t, pr.db, cp, "s-ass", func(f *diagnose.Forecast) {
					f.FileMTime, f.DirectPlay, f.HDROutcome = stored.Results[0].File.MTime, true, diagnose.HDRNone
				})
				rep = newReport()
				ev, err := pr.api.currentEvidence(t.Context(), stored.Profile, nil)
				if err != nil {
					t.Fatal(err)
				}
				if plays, _ := diagnose.ForecastsOn(diagnose.FindingSubtitleBurnIn, stored.Results[0].File, ev.forecasts); !plays {
					t.Fatal("the rig's answer does not speak about the film")
				}
			}
			if f := finding(t, rep, "s-ass", diagnose.FindingSubtitleBurnIn); f["action"] != diagnose.ActionMakeSRTSidecar ||
				mustString(f["subtitle_track"]) != `{"index":3,"language":"ukr"}` {
				t.Fatalf("finding: %v", f)
			}
			do(t, "POST", pr.url+"/api/v1/analyses", "", `{"source_ids":["s-ass"]}`)
			waitDone(t, pr.url, 1)

			plan := func(files string) map[string]any {
				t.Helper()
				st, dry := call(t, "POST", pr.url+"/api/v1/plans", "", "web",
					fmt.Sprintf(`{"device":%q,"report_id":%q%s,"dry_run":true}`, pr.devID, rep["id"], files))
				if st != 200 {
					t.Fatalf("plan%s: %d %v", files, st, dry)
				}
				return itemsBy(t, dry)["s-ass"]
			}
			if it := plan(""); it == nil || it["remedy"] != fixqueue.RemedySRTSidecar || mustString(it["subtitle_track"]) != `{"index":3,"language":"ukr"}` {
				t.Fatalf("plan item: %v", it)
			}
			fix := func() map[string]any {
				t.Helper()
				_, m := do(t, "POST", pr.url+"/api/v1/fixes", "", `{"source_ids":["s-ass"],"approve_lossy":true}`)
				return m
			}
			if m := fix(); m["queued"] != float64(1) || refusalCodes(m) != "" {
				t.Fatalf("fix: %v", m)
			}

			save(playedWith(film, "DirectPlay", -1))
			want := explainPlayedDirectly
			if c.forecast {
				want = explainNotCurrent
			}
			m := fix()
			if m["queued"] != float64(0) || refusalCodes(m) != RefuseNeedsEvidence ||
				m["refused"].([]any)[0].(map[string]any)["reason"] != want {
				t.Fatalf("a direct playback that does not say what was on: %v", m)
			}
			if it := plan(""); it != nil {
				t.Fatalf("a plan holds it: %v", it)
			}
		})
	}
}

// The checks that weigh a conversion's reasons read the newest one of the film,
// whatever subtitles an older one had on: the remux is refused only while the
// newest names another cause, and a conversion over the streaming limit alone
// confirms no fix although an older one named the cause.
func TestTheFixGateReadsTheNewestConversion(t *testing.T) {
	f := diagnose.File{ItemID: "i1", SourceID: "s1", Size: 10}
	conv := func(track, hour int, reasons ...string) diagnose.Observation {
		o := playedWith(f, "Transcode", track, reasons...)
		o.LastSeen = time.Date(2026, 1, 2, hour, 0, 0, 0, time.UTC)
		return o
	}
	now := func(obs ...diagnose.Observation) *fixEvidence {
		return &fixEvidence{obs: obs, players: []players.Player{{ID: players.ID("box", capClient), DeviceID: "box",
			Client: capClient, ClientVersion: capVersion}}}
	}
	const container, hdr, limit = "ContainerNotSupported", "VideoRangeTypeNotSupported", "ContainerBitrateExceedsLimit"
	if now(conv(4, 2, container), conv(3, 1, container, hdr)).otherCause(diagnose.FindingContainer, f) {
		t.Error("an older conversion with another track on still names another cause")
	}
	if !now(conv(4, 1, container), conv(3, 2, container, hdr)).otherCause(diagnose.FindingContainer, f) {
		t.Error("the newest conversion's other cause is not seen")
	}
	if now(conv(4, 2, limit), conv(3, 1, hdr)).supports(diagnose.FindingDVProfile7, f) {
		t.Error("the newest conversion names only the streaming limit, and the fix is supported")
	}
	if !now(conv(4, 1, limit), conv(3, 2, hdr)).supports(diagnose.FindingDVProfile7, f) {
		t.Error("the newest conversion names the cause, and the fix is not supported")
	}
}

// Only the finding about the very track that was set apart passes a direct
// playback. A fix the playback withdrew never speaks for the one that is left,
// and every other finding keeps the veto of the whole file.
func TestOnlyTheTrackSetApartPassesADirectPlayback(t *testing.T) {
	p := prof
	p.MatchClients = []string{capClient}
	film := assFile("s-ass", "Styled Film (2024)", diagnose.Subtitle{Index: 3, Codec: "ass", Language: "ukr"},
		diagnose.Subtitle{Index: 4, Codec: "subrip", Language: "eng"}, diagnose.Subtitle{Index: 5, Codec: "ass", Language: "ger"})
	p7 := film
	p7.Video = &diagnose.Video{Codec: "hevc", DVProfile: 7}
	conv := playedWith(film, "Transcode", 3, "SubtitleCodecNotSupported")
	direct := playedWith(film, "DirectPlay", 4)
	result := func(f diagnose.File, obs ...diagnose.Observation) diagnose.Result {
		rs, _ := diagnose.Report([]diagnose.File{f}, p, obs...)
		if rs[0].Verdict != diagnose.NoDirectPlay {
			t.Fatalf("fixture: %+v", rs[0])
		}
		return rs[0]
	}
	now := func(obs ...diagnose.Observation) *fixEvidence {
		return &fixEvidence{obs: obs, players: []players.Player{{ID: players.ID("box", capClient), DeviceID: "box",
			Client: capClient, ClientVersion: capVersion}}}
	}
	noTrack := result(film, conv, direct)
	noTrack.Findings = append([]diagnose.Finding(nil), noTrack.Findings...)
	for i := range noTrack.Findings {
		noTrack.Findings[i].SubtitleTrack = nil
	}
	profile7 := result(p7)
	profile7.Provenance.Tier = diagnose.TierObservedThisFile
	otherReason := playedWith(film, "Transcode", 3, "SubtitleCodecNotSupported", "VideoCodecNotSupported")
	for name, c := range map[string]struct {
		x       diagnose.Result
		ev      *fixEvidence
		refused bool
	}{
		"the track set apart":                      {result(film, conv, direct), now(conv, direct), false},
		"the direct playback is newer than it":     {result(film, conv), now(direct, conv), false},
		"a withdrawn profile 7 fix in front":       {result(p7, conv, direct), now(conv, direct), false},
		"that, and the same track played directly": {result(p7, conv, direct), now(conv, direct, playedWith(film, "DirectPlay", 3)), true},
		"the same track played directly":           {result(film, conv, direct), now(conv, direct, playedWith(film, "DirectPlay", 3)), true},
		"now another track is the one set apart":   {result(film, conv, direct), now(playedWith(film, "Transcode", 5, "SubtitleCodecNotSupported"), direct), true},
		"another reason was named besides":         {result(film, conv, direct), now(otherReason, direct), true},
		"only direct playback on the app in use":   {result(film, conv, direct), now(direct), true},
		"the finding names no track":               {noTrack, now(conv, direct), true},
		"a profile 7 fix, whatever the track says": {profile7, now(conv, direct), true},
	} {
		for mode, s := range map[string]*Server{"off": {}, "on": {cfg: Config{ForecastEnv: "on", Forecasts: &store.Store{}}}} {
			want := ""
			if c.refused {
				want = map[string]string{"off": explainPlayedDirectly, "on": explainNotCurrent}[mode]
			}
			if why := s.lacksEvidence(c.x, c.ev); why != want {
				t.Errorf("%s, forecasts %s: %q, want %q", name, mode, why, want)
			}
		}
	}
}
