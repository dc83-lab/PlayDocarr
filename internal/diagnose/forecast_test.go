package diagnose

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// answer is one stored forecast of the file "i"/"s" on an invented player.
func answer(outcome, hdr string, reasons ...string) Forecast {
	return Forecast{ForecastKey: ForecastKey{ItemID: "i", SourceID: "s", PlayerID: "p1", ClientVersion: "1.0"},
		DirectPlay: outcome == "play", DirectStream: outcome == "stream", Transcode: outcome == "transcode",
		Reasons: reasons, HDROutcome: hdr, Checked: day, Player: "Example TV Box", Reported: day.Add(-24 * time.Hour)}
}

// judged runs the steps of a report with forecasts on.
func judged(f File, p Profile, fc []Forecast, obs ...Observation) Result {
	f.ItemID, f.SourceID = "i", "s"
	rs := DiagnoseAll([]File{f}, p)
	ApplyForecasts(rs, fc)
	ApplyObservations(rs, obs)
	ApplyPlayerSettings(rs, fc, obs, "")
	RequireEvidence(rs)
	return rs[0]
}

var (
	p7HDR    = file(Video{Codec: "hevc", Range: "DOVIWithEL", DVProfile: 7, DVEnhancementLayer: true, DVCompatID: 6}, Audio{Codec: "ac3"})
	avi      = File{Title: "x", Container: "avi", Video: &Video{Codec: "hevc"}, Audio: []Audio{{Codec: "aac"}}}
	unlisted = file(Video{Codec: "hevc", Range: "DOVI", DVProfile: 4}, Audio{Codec: "ac3"})
)

func TestApplyForecasts(t *testing.T) {
	other := answer("transcode", HDRSDR, "VideoRangeTypeNotSupported")
	other.PlayerID, other.Player = "p2", "Example Stick"
	const who = "Example TV Box (its own device report, 2026-01-01)"
	for _, c := range []struct {
		name    string
		file    File
		fc      []Forecast
		obs     []Observation
		verdict Verdict
		tier    int
		code    string // this finding is there …
		says    string // … its reason has this …
		remedy  string // … and this remedy
		action  string // the only action left
	}{
		{"plays, the rules say no", p7HDR, []Forecast{answer("play", HDRNone)}, nil,
			Unknown, TierCommunityProfile, FindingForecastPlays, "Jellyfin says this file plays directly on " + who, RemedyNone, ""},
		{"plays, the rules agree", plain, []Forecast{answer("play", HDRNone)}, nil,
			DirectPlay, TierForecast, "", "", "", ""},
		{"plays, the rules do not know", unlisted, []Forecast{answer("play", HDRNone)}, nil,
			Unknown, TierCommunityProfile, "", "", "", ""}, // set below: base layer fallback off
		{"transcode to SDR, the rules agree", p7HDR, []Forecast{answer("transcode", HDRSDR, "VideoRangeTypeNotSupported", "SomethingNew")}, nil,
			NoDirectPlay, TierForecast, FindingForecastNotDirect, who + ": HDR type not supported, SomethingNew; the transcode drops to SDR", RemedyNone, "dv_p7_to_p81"},
		{"transcode in HDR, the rules agree", p7HDR, []Forecast{answer("transcode", HDRKept, "VideoRangeTypeNotSupported")}, nil,
			NoDirectPlay, TierForecast, FindingForecastNotDirect, "HDR type not supported; the transcode keeps HDR", RemedyNone, "dv_p7_to_p81"},
		{"container, the rules agree", avi, []Forecast{answer("stream", HDRUnknown, "ContainerNotSupported")}, nil,
			NoDirectPlay, TierForecast, FindingForecastNotDirect, "file type not supported; the video would be repackaged, not converted", RemedyNone, "remux_container"},
		{"another reason than the rules", p7HDR, []Forecast{answer("transcode", HDRSDR, "SubtitleCodecNotSupported")}, nil,
			NoDirectPlay, TierForecast, FindingDVProfile7, "", RemedyAdvice, ""},
		{"no reason given", p7HDR, []Forecast{answer("transcode", HDRSDR)}, nil,
			NoDirectPlay, TierForecast, FindingDVProfile7, "", RemedyAdvice, ""},
		{"transcode, the rules say it plays", plain, []Forecast{answer("transcode", HDRUnknown, "AudioChannelsNotSupported")}, nil,
			NoDirectPlay, TierForecast, FindingForecastNotDirect, "too many audio channels", RemedyAdvice, ""},
		{"transcode, the rules do not know", unlisted, []Forecast{answer("transcode", HDRSDR, "VideoRangeTypeNotSupported")}, nil,
			NoDirectPlay, TierForecast, FindingForecastNotDirect, "HDR type not supported; the transcode drops to SDR", RemedyAdvice, ""},
		{"players differ", p7HDR, []Forecast{answer("play", HDRNone), other}, nil,
			Unknown, TierCommunityProfile, FindingForecastConflict, "Example Stick", RemedyNone, ""},
		{"an answer that says nothing", plain, []Forecast{answer("", HDRUnknown)}, nil,
			DirectPlay, TierCommunityProfile, "", "", "", ""},
		{"no answer, a lossless fix", avi, nil, nil,
			NoDirectPlay, TierCommunityProfile, "container", "", RemedyAdvice, ""},
		{"seen playing, the answer says no", p7HDR, []Forecast{answer("transcode", HDRSDR, "VideoRangeTypeNotSupported")},
			[]Observation{seen("DirectPlay", "1.0", day)},
			Unknown, TierForecast, "observed_plays_against_forecast", "", RemedyNone, ""},
		{"seen playing, only the answer says no", plain, []Forecast{answer("transcode", HDRSDR, "AudioCodecNotSupported")},
			[]Observation{seen("DirectPlay", "1.0", day)},
			DirectPlay, TierObservedThisFile, "observed_plays_against_answer", "although Jellyfin's answer", RemedyNone, ""},
		{"seen not playing, the answer says it plays", p7HDR, []Forecast{answer("play", HDRNone)},
			[]Observation{seen("Transcode", "1.0", day, "VideoRangeTypeNotSupported")},
			Unknown, TierCommunityProfile, "observed_not_direct", "", RemedyNone, ""},
		{"seen not playing, no answer", avi, nil, []Observation{seen("Transcode", "1.0", day, "ContainerNotSupported")},
			NoDirectPlay, TierObservedThisFile, "container", "", RemedyLossless, "remux_container"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := dev
			if c.file.Video == unlisted.Video { // a file the rules know nothing about
				p.DVBaseLayerFallback = false
				if c.fc[0].DirectPlay {
					c.verdict, c.tier, c.code, c.says, c.remedy = DirectPlay, TierForecast, FindingForecastPlays, "plays directly on "+who, RemedyNone
				}
			}
			r := judged(c.file, p, c.fc, c.obs...)
			if r.Verdict != c.verdict || r.Provenance.Tier != c.tier {
				t.Fatalf("%s tier %d: %+v", r.Verdict, r.Provenance.Tier, r.Findings)
			}
			if c.code != "" {
				f, ok := codes(r)[c.code]
				if !ok || f.Remedy != c.remedy || !strings.Contains(f.Reason, c.says) {
					t.Fatalf("%+v", r.Findings)
				}
			} else if len(r.Findings) != 0 {
				t.Fatalf("%+v", r.Findings)
			}
			action := ""
			for _, f := range r.Findings {
				action += f.Action
				if f.Action == "" && automatic(f.Remedy) {
					t.Fatalf("an automatic remedy without an action: %+v", f)
				}
			}
			if action != c.action {
				t.Fatalf("action %q: %+v", action, r.Findings)
			}
		})
	}
}

func TestForecastProvenanceNamesThePlayerAndTheAnswer(t *testing.T) {
	r := judged(p7HDR, dev, []Forecast{answer("transcode", HDRSDR, "VideoRangeTypeNotSupported")})
	want := Provenance{Tier: TierForecast, ProfileID: "t", Source: "Jellyfin's answer for Example TV Box (its own device report, 2026-01-01)",
		ClientVersion: "1.0", CheckedOn: "2026-01-02"}
	if r.Provenance != want {
		t.Fatalf("%+v", r.Provenance)
	}
}

func TestAForecastOfAnotherFileChangesNothing(t *testing.T) {
	f := answer("transcode", HDRSDR, "VideoRangeTypeNotSupported")
	f.SourceID = "other"
	if r := judged(plain, dev, []Forecast{f}); r.Verdict != DirectPlay || r.Provenance.Tier != TierCommunityProfile {
		t.Fatalf("%+v", r)
	}
}

func TestOnlyStaticRulesGiveNoFix(t *testing.T) {
	for _, tier := range []int{TierObservedThisFile, TierObservedSameClass, TierForecast, TierCapturedProfile, TierCommunityProfile, TierQuestionnaire, 0} {
		for _, remedy := range []string{RemedyLossless, RemedyLossy, RemedyNeedsCheck, RemedyAdditive, RemedyReportOnly} {
			rs := []Result{{Provenance: Provenance{Tier: tier}, Findings: []Finding{{Remedy: remedy, Action: "a", Explain: "e"}}}}
			RequireEvidence(rs)
			f := rs[0].Findings[0]
			static := tier != TierObservedThisFile && tier != TierObservedSameClass && tier != TierForecast
			if static && (remedy == RemedyLossless || remedy == RemedyLossy || remedy == RemedyAdditive) {
				if f.Remedy != RemedyAdvice || f.Action != "" || f.Explain != ExplainStaticOnly {
					t.Errorf("tier %d %s: %+v", tier, remedy, f)
				}
			} else if !reflect.DeepEqual(f, Finding{Remedy: remedy, Action: "a", Explain: "e"}) {
				t.Errorf("tier %d %s: %+v", tier, remedy, f)
			}
		}
	}
}

func TestEvidenceRankPutsAForecastBetweenObservedAndCaptured(t *testing.T) {
	order := []int{TierObservedThisFile, TierObservedSameClass, TierForecast, TierCapturedProfile, TierCommunityProfile, TierQuestionnaire, 0}
	for i := 1; i < len(order); i++ {
		if EvidenceRank(order[i-1]) >= EvidenceRank(order[i]) {
			t.Fatalf("tier %d is not stronger than tier %d", order[i-1], order[i])
		}
	}
	p := dev
	p.Tier = TierForecast
	if p.Validate() == nil {
		t.Fatal("a catalogue profile claims to be a forecast")
	}
}

func TestDolbyVisionRangeTypes(t *testing.T) {
	ranges := map[string]string{"DOVIWithEL": DVTranscodeHDR, "DOVIWithELHDR10Plus": DVTranscodeSDR, "DOVIWithHDR10": DVDirect}
	for _, c := range []struct {
		name     string
		types    map[string]string
		profiles []int
		rangeIs  string
		dv       int
		finding  bool
		says     string
	}{
		{"absent: the rule stands", nil, []int{5, 8}, "DOVIWithEL", 7, true, "played by this device"},
		{"absent, profile 7 listed", nil, []int{7}, "DOVIWithEL", 7, false, ""},
		{"transcode in HDR", ranges, []int{5, 8}, "DOVIWithEL", 7, true, "; the transcode keeps HDR"},
		{"transcode to SDR", ranges, []int{5, 8}, "DOVIWithELHDR10Plus", 7, true, "; the transcode drops to SDR"},
		{"direct", ranges, []int{5, 8}, "DOVIWithHDR10", 7, false, ""},
		{"the map wins over the list", ranges, []int{7}, "DOVIWithEL", 7, true, "; the transcode keeps HDR"},
		{"a type not in the map", ranges, []int{5, 8}, "DOVI", 7, true, "played by this device"},
		{"a type not in the map, profile 7 listed", ranges, []int{7}, "DOVI", 7, false, ""},
		{"another profile: a type not in the map follows the list", ranges, []int{8}, "DOVI", 8, false, ""},
		{"another profile: direct in the map", ranges, []int{5}, "DOVIWithHDR10", 8, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := dev
			p.DVRangeTypes, p.DVProfiles = c.types, c.profiles
			if err := p.Validate(); err != nil {
				t.Fatal(err)
			}
			r := Diagnose(file(Video{Codec: "hevc", Range: c.rangeIs, DVProfile: c.dv, DVCompatID: 6}, Audio{Codec: "ac3"}), p)
			f, ok := codes(r)[FindingDVProfile7]
			if ok != c.finding || !strings.HasSuffix(f.Reason, c.says) || (!ok && r.Verdict != DirectPlay) {
				t.Fatalf("%s %+v", r.Verdict, r.Findings)
			}
			if ok && (r.Verdict != NoDirectPlay || f.Remedy != RemedyNeedsCheck || f.Action != "dv_p7_to_p81") {
				t.Fatalf("%s %+v", r.Verdict, f)
			}
		})
	}
	// A transcode on a profile other than 7 is dv_range_type: report only,
	// whether or not the profile is listed, never the base-layer fallback or
	// "the profile does not say".
	for _, c := range []struct {
		name     string
		profiles []int
		fallback bool
		rangeIs  string
		dv       int
		says     string
	}{
		{"profile 8 listed, keeps HDR", []int{8}, false, "DOVIWithEL", 8, "Dolby Vision profile 8 (range type DOVIWithEL) is not played by this device; the transcode keeps HDR"},
		{"profile 8 not listed, fallback on", []int{5}, true, "DOVIWithELHDR10Plus", 8, "Dolby Vision profile 8 (range type DOVIWithELHDR10Plus) is not played by this device; the transcode drops to SDR"},
		{"profile 8 not listed, no fallback", nil, false, "DOVIWithEL", 8, "Dolby Vision profile 8 (range type DOVIWithEL) is not played by this device; the transcode keeps HDR"},
		{"profile 5 is not dv_profile_5", []int{8}, false, "DOVIWithEL", 5, "Dolby Vision profile 5 (range type DOVIWithEL) is not played by this device; the transcode keeps HDR"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := dev
			p.DVRangeTypes, p.DVProfiles, p.DVBaseLayerFallback = ranges, c.profiles, c.fallback
			r := Diagnose(file(Video{Codec: "hevc", Range: c.rangeIs, DVProfile: c.dv, DVCompatID: 1}, Audio{Codec: "ac3"}), p)
			f, ok := codes(r)[FindingDVRangeType]
			if !ok || len(r.Findings) != 1 || r.Verdict != NoDirectPlay || f.Reason != c.says || f.Remedy != RemedyReportOnly || f.Action != "" ||
				f.Explain != "There is no lossless conversion for this; this version reports it and changes nothing." {
				t.Fatalf("%s %+v", r.Verdict, r.Findings)
			}
		})
	}
	for _, bad := range []map[string]string{{"HDR10": DVDirect}, {"doviwithel": DVDirect}, {"DOVIWithEL": "maybe"}, {"DOVIWithEL": ""}} {
		p := dev
		p.DVRangeTypes = bad
		if p.Validate() == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// Jellyfin keeps an item's ids when a file is replaced under the same name:
// an answer given for another size says nothing about the file there now, and
// a file whose size it matches is judged on it.
func TestApplyForecastsIgnoresAnAnswerForAReplacedFile(t *testing.T) {
	f := plain
	f.Size = 2_000
	old := answer("transcode", HDRSDR, "AudioCodecNotSupported")
	old.FileSize = 1_000
	if r := judged(f, dev, []Forecast{old}); r.Verdict == NoDirectPlay || r.Provenance.Tier == TierForecast {
		t.Fatalf("judged on the old file's answer: %s %+v", r.Verdict, r.Findings)
	}
	rs := []Result{{File: f}}
	rs[0].File.ItemID, rs[0].File.SourceID = "i", "s"
	if ExplainEvidence(rs, dev, []Forecast{old}, nil); rs[0].Evidence.Ground == GroundForecast {
		t.Fatalf("evidence rests on the old file's answer: %+v", rs[0].Evidence)
	}
	same := old
	same.FileSize = f.Size
	if ExplainEvidence(rs, dev, []Forecast{same}, nil); rs[0].Evidence.Ground != GroundForecast {
		t.Fatalf("evidence ignores this file's answer: %+v", rs[0].Evidence)
	}
	old.FileSize = f.Size
	if r := judged(f, dev, []Forecast{old}); r.Verdict != NoDirectPlay || r.Provenance.Tier != TierForecast {
		t.Fatalf("the answer for this file was not used: %s %+v", r.Verdict, r.Findings)
	}
}

// A file replaced by another of exactly the same size differs in its
// modification time: the answer for the file it replaced says nothing about
// it, in the report, its evidence and the fix checks alike. The same time, and
// a file whose time was not read (0, the answer's too), match as before.
func TestApplyForecastsIgnoresAnAnswerForASameSizeReplacement(t *testing.T) {
	f := plain
	f.Size, f.MTime = 2_000, 1_700_000_500
	old := answer("transcode", HDRSDR, "AudioCodecNotSupported")
	old.FileSize, old.FileMTime = f.Size, 1_700_000_000
	if r := judged(f, dev, []Forecast{old}); r.Verdict == NoDirectPlay || r.Provenance.Tier == TierForecast {
		t.Fatalf("judged on the replaced file's answer: %s %+v", r.Verdict, r.Findings)
	}
	g := f
	g.ItemID, g.SourceID = "i", "s"
	rs := []Result{{File: g}}
	if ExplainEvidence(rs, dev, []Forecast{old}, nil); rs[0].Evidence.Ground == GroundForecast {
		t.Fatalf("evidence rests on the replaced file's answer: %+v", rs[0].Evidence)
	}
	if plays, supports := ForecastsOn(FindingAudioCodec, g, []Forecast{old}); plays || supports {
		t.Fatalf("the fix check reads the replaced file's answer: %t %t", plays, supports)
	}
	if OtherCause(FindingContainer, g, []Forecast{old}, nil) {
		t.Fatal("the single-cause check reads the replaced file's answer")
	}

	same := old
	same.FileMTime = f.MTime
	if r := judged(f, dev, []Forecast{same}); r.Verdict != NoDirectPlay || r.Provenance.Tier != TierForecast {
		t.Fatalf("the answer for this file was not used: %s %+v", r.Verdict, r.Findings)
	}
	unread, zero := f, old
	unread.MTime, zero.FileMTime = 0, 0
	if r := judged(unread, dev, []Forecast{zero}); r.Verdict != NoDirectPlay || r.Provenance.Tier != TierForecast {
		t.Fatalf("an unreachable file no longer matches on size alone: %s %+v", r.Verdict, r.Findings)
	}
}

// A profile can say a player refuses plain HDR10+: such a file will not play
// directly, nothing is changed, and Dolby Vision with HDR10+ is not touched.
func TestRefusedRangeTypes(t *testing.T) {
	refuses := dev
	refuses.RefusedRangeTypes = []string{"HDR10Plus"}
	if err := refuses.Validate(); err != nil {
		t.Fatal(err)
	}
	hdr10plus := file(Video{Codec: "hevc", Range: "HDR10Plus"}, Audio{Codec: "ac3"})
	for _, c := range []struct {
		name    string
		p       Profile
		f       File
		finding bool
	}{
		{"listed", refuses, hdr10plus, true},
		{"listed, another case", refuses, file(Video{Codec: "hevc", Range: "hdr10plus"}, Audio{Codec: "ac3"}), true},
		{"not listed", dev, hdr10plus, false},
		{"another range type", refuses, file(Video{Codec: "hevc", Range: "HDR10"}, Audio{Codec: "ac3"}), false},
		{"Dolby Vision with HDR10+", refuses, file(Video{Codec: "hevc", Range: "DOVIWithHDR10Plus", DVProfile: 8, DVCompatID: 1}, Audio{Codec: "ac3"}), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := Diagnose(c.f, c.p)
			f, ok := codes(r)[FindingHDRRangeType]
			if ok != c.finding {
				t.Fatalf("%s %+v", r.Verdict, r.Findings)
			}
			if !ok {
				if r.Verdict != DirectPlay {
					t.Fatalf("%s %+v", r.Verdict, r.Findings)
				}
				return
			}
			// HDR10 plays there: the fix is a copy without the HDR10+
			// metadata, settled by file analysis first.
			if r.Verdict != NoDirectPlay || f.Remedy != RemedyLossless || f.Action != ActionHDR10PlusToHDR10 ||
				f.Reason != "HDR type "+c.f.Video.Range+" is not played by this device" ||
				!strings.Contains(f.Explain, "picture unchanged") || !strings.Contains(f.Explain, "only the HDR10+ dynamic metadata is dropped") ||
				AnalysisKind(r) != AnalysisHDR10Plus || !NeedsAnalysis(r) || !FixFinding(f, r.File) {
				t.Fatalf("%s %+v", r.Verdict, f)
			}
		})
	}

	// A profile that refuses HDR10 too must not promise that HDR10 plays,
	// and offers no fix: the finding stays report-only.
	both := dev
	both.RefusedRangeTypes = []string{"HDR10", "HDR10Plus"}
	if r := Diagnose(hdr10plus, both); NeedsAnalysis(r) {
		t.Fatalf("a fix offered with HDR10 refused too: %+v", r.Findings)
	} else if f := codes(r)[FindingHDRRangeType]; f.Code == "" || strings.Contains(f.Explain, "plays directly") ||
		f.Remedy != RemedyReportOnly || f.Action != "" {
		t.Fatalf("explain with HDR10 refused too: %+v", f)
	}
	// An HDR10 file a profile refuses: no copy changes its type.
	hlg := dev
	hlg.RefusedRangeTypes = []string{"HLG"}
	if r := Diagnose(file(Video{Codec: "hevc", Range: "HLG"}, Audio{Codec: "ac3"}), hlg); NeedsAnalysis(r) ||
		codes(r)[FindingHDRRangeType].Remedy != RemedyReportOnly || FixFinding(codes(r)[FindingHDRRangeType], r.File) {
		t.Fatalf("an HLG file got a fix: %+v", r.Findings)
	}
	// Only the general rules: the fix turns into advice, and nothing asks
	// for an analysis.
	static := []Result{Diagnose(hdr10plus, refuses)}
	RequireEvidence(static)
	if f := codes(static[0])[FindingHDRRangeType]; f.Remedy != RemedyAdvice || f.Action != "" || NeedsAnalysis(static[0]) {
		t.Fatalf("a rules-only HDR10+ fix was kept: %+v", f)
	}

	// The media server's own answer: a direct play withdraws the finding, a
	// transcode for the range type keeps it on the forecast.
	if r := judged(hdr10plus, refuses, []Forecast{answer("play", HDRNone)}); r.Verdict != Unknown ||
		codes(r)[FindingForecastPlays].Code == "" || codes(r)[FindingHDRRangeType].Remedy != RemedyNone {
		t.Fatalf("a forecast direct play did not withdraw it: %s %+v", r.Verdict, r.Findings)
	}
	if r := judged(hdr10plus, refuses, []Forecast{answer("transcode", HDRKept, "VideoRangeTypeNotSupported")}); r.Verdict != NoDirectPlay ||
		r.Provenance.Tier != TierForecast || codes(r)[FindingHDRRangeType].Remedy != RemedyLossless || !NeedsAnalysis(r) {
		t.Fatalf("%s %+v", r.Verdict, r.Findings)
	}
	// An answer that names another cause turns the fix into advice.
	if r := judged(hdr10plus, refuses, []Forecast{answer("transcode", HDRKept, "AudioCodecNotSupported")}); r.Verdict != NoDirectPlay ||
		codes(r)[FindingHDRRangeType].Remedy != RemedyAdvice || NeedsAnalysis(r) {
		t.Fatalf("%s %+v", r.Verdict, r.Findings)
	}
	if r := judged(hdr10plus, refuses, nil, seen("DirectPlay", "1.0", day)); r.Verdict == NoDirectPlay ||
		codes(r)[FindingHDRRangeType].Remedy != RemedyNone {
		t.Fatalf("an observed direct play did not withdraw it: %s %+v", r.Verdict, r.Findings)
	}
	if !supported(FindingHDRRangeType, []Forecast{answer("transcode", HDRKept, "VideoRangeTypeNotSupported")}) ||
		supported(FindingHDRRangeType, []Forecast{answer("transcode", HDRKept, "AudioCodecNotSupported")}) {
		t.Fatal("hdr_range_type does not map to VideoRangeTypeNotSupported")
	}

	for _, ok := range [][]string{{"HDR10"}, {"HDR10Plus"}, {"HLG"}, {"HDR10", "HDR10Plus", "HLG"}} {
		p := dev
		p.RefusedRangeTypes = ok
		if err := p.Validate(); err != nil {
			t.Errorf("%v refused: %v", ok, err)
		}
	}
	for _, bad := range [][]string{{"SDR"}, {"DOVIWithHDR10Plus"}, {"DOVI"}, {"hdr10plus"}, {""}, {"HDR10Plus", "Dolby"}} {
		p := dev
		p.RefusedRangeTypes = bad
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "refused_range_types") {
			t.Errorf("%v accepted: %v", bad, err)
		}
	}
}
