package diagnose

import (
	"strings"
	"testing"
	"time"
)

// subDev plays every stream of the test files; it shows ASS and SSA only by
// burning them into the video.
var subDev = Profile{ID: "s", Name: "subtitle test device", Tier: TierCommunityProfile, Source: "test",
	Containers: []string{"mkv", "mp4"}, VideoCodecs: []string{"h264", "hevc"},
	AudioCodecs: []string{"aac", "ac3", "eac3"}, SubtitleBurnIn: []string{"ass", "ssa"}}

// subFile is a file that plays directly but for its subtitle tracks.
func subFile(subs ...Subtitle) File {
	f := file(Video{Codec: "h264"}, Audio{Codec: "ac3", Default: true})
	f.Subtitles = subs
	return f
}

func subOf(r Result) (Finding, bool) {
	f, ok := codes(r)[FindingSubtitleBurnIn]
	return f, ok
}

func TestSubtitleBurnInValidation(t *testing.T) {
	for _, list := range [][]string{nil, {"ass"}, {"ass", "ssa"}} {
		p := subDev
		p.SubtitleBurnIn = list
		if err := p.Validate(); err != nil {
			t.Errorf("%v refused: %v", list, err)
		}
	}
	for _, list := range [][]string{{"pgssub"}, {"ASS"}, {"ass", "srt"}} {
		p := subDev
		p.SubtitleBurnIn = list
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "subtitle_burn_in") {
			t.Errorf("%v accepted: %v", list, err)
		}
	}
}

// The rules judge the track the server delivers by default (forced first,
// then default): the sidecar, lossy, unless an SRT of the same language is
// there to pick, or the track is not inside the file (decision
// 2026-12-11-srt-sidecar-when-offered).
func TestSubtitleBurnInFromTheRules(t *testing.T) {
	assEng := Subtitle{Index: 2, Codec: "ass", Language: "eng", Default: true}
	cases := []struct {
		name    string
		f       File
		p       Profile
		remedy  string // "" = no finding
		explain string
	}{
		{"a default ASS track", subFile(assEng), subDev, RemedyLossy, "styling is lost"},
		{"a default SSA track", subFile(Subtitle{Index: 2, Codec: "ssa", Default: true}), subDev, RemedyLossy, "made from the SSA track"},
		{"a forced ASS track, the default one in SRT", subFile(Subtitle{Index: 2, Codec: "subrip", Language: "fre", Default: true},
			Subtitle{Index: 3, Codec: "ass", Language: "eng", Forced: true}), subDev, RemedyLossy, "styling is lost"},
		{"no track flagged", subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng"}), subDev, "", ""},
		{"the default track is SRT", subFile(Subtitle{Index: 2, Codec: "subrip", Default: true},
			Subtitle{Index: 3, Codec: "ass"}), subDev, "", ""},
		{"a profile that does not say", subFile(assEng), dev, "", ""},
		{"an SRT track of the same language inside the file", subFile(assEng,
			Subtitle{Index: 3, Codec: "subrip", Language: "ENG"}), subDev, RemedyAdvice, "inside the file"},
		{"an SRT file of the same language beside it", subFile(assEng,
			Subtitle{Index: 4, Codec: "srt", Language: "eng", External: true}), subDev, RemedyAdvice, "beside the file"},
		{"an SRT of another language", subFile(assEng,
			Subtitle{Index: 3, Codec: "subrip", Language: "ger"}), subDev, RemedyLossy, "styling is lost"},
		{"an SRT of the same language under its other code", subFile(Subtitle{Index: 2, Codec: "ass", Language: "fre", Default: true},
			Subtitle{Index: 4, Codec: "srt", Language: "fra", External: true}), subDev, RemedyAdvice, "beside the file"},
		{"a forced ASS beside a full SRT of its language", subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng", Forced: true},
			Subtitle{Index: 3, Codec: "subrip", Language: "eng"}), subDev, RemedyLossy, "styling is lost"},
		{"a forced ASS beside a forced SRT of its language", subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng", Forced: true},
			Subtitle{Index: 3, Codec: "subrip", Language: "eng", Forced: true}), subDev, RemedyAdvice, "inside the file"},
		{"neither track names a language", subFile(Subtitle{Index: 2, Codec: "ass", Default: true},
			Subtitle{Index: 3, Codec: "subrip"}), subDev, RemedyLossy, "styling is lost"},
		{"one says und, the other nothing", subFile(Subtitle{Index: 2, Codec: "ass", Language: "und", Default: true},
			Subtitle{Index: 3, Codec: "subrip", External: true}), subDev, RemedyLossy, "styling is lost"},
		{"no language, and the SRT is this service's own", subFile(Subtitle{Index: 2, Codec: "ass", Default: true},
			Subtitle{Index: 3, Codec: "subrip", Language: "und", External: true, Own: true}), subDev, RemedyAdvice, "This service already made"},
		{"this service's own SRT, and the track has a language", subFile(assEng,
			Subtitle{Index: 3, Codec: "subrip", External: true, Own: true}), subDev, RemedyLossy, "styling is lost"},
		{"the default ASS is a separate file", subFile(Subtitle{Index: 5, Codec: "ass", Language: "eng", Default: true, External: true}),
			subDev, RemedyReportOnly, "only from a subtitle track inside the film file"},
	}
	for _, c := range cases {
		r := Diagnose(c.f, c.p)
		f, ok := subOf(r)
		if c.remedy == "" {
			if ok || r.Verdict != DirectPlay {
				t.Errorf("%s: %s %+v", c.name, r.Verdict, r.Findings)
			}
			continue
		}
		if !ok || f.Remedy != c.remedy || !strings.Contains(f.Explain, c.explain) || r.Verdict != NoDirectPlay {
			t.Errorf("%s: %s %+v", c.name, r.Verdict, r.Findings)
			continue
		}
		wantAction := ""
		if c.remedy == RemedyLossy {
			wantAction = ActionMakeSRTSidecar
		}
		if f.Action != wantAction {
			t.Errorf("%s: action %q, want %q", c.name, f.Action, wantAction)
		}
	}
	r := Diagnose(subFile(Subtitle{Index: 3, Codec: "ass", Language: "eng", Forced: true}), subDev)
	if f, _ := subOf(r); !strings.Contains(f.Reason, "(ASS, eng, forced)") || !strings.Contains(f.Reason, "converts the whole video") {
		t.Fatalf("reason: %q", f.Reason)
	}
}

// The two ISO 639-2 codes of a language are one language, either way round;
// different languages stay different.
func TestSameLanguage(t *testing.T) {
	for _, pair := range strings.Fields("fre/fra ger/deu cze/ces dut/nld chi/zho gre/ell rum/ron slo/slk per/fas arm/hye " +
		"baq/eus bur/mya geo/kat ice/isl mac/mkd mao/mri may/msa tib/bod wel/cym alb/sqi") {
		b, term, _ := strings.Cut(pair, "/")
		if !SameLanguage(b, term) || !SameLanguage(term, b) || !SameLanguage(b, b) || SameLanguage(b, "eng") {
			t.Errorf("%s", pair)
		}
	}
	if SameLanguage("slo", "slv") || SameLanguage("fre", "ger") || SameLanguage("eng", LanguageUnknown) {
		t.Error("different languages taken for one")
	}
}

// The subtitle stop beside a container stop: the remux alone would not let
// the file play directly, so it is report only; the sidecar stays.
func TestSubtitleBurnInBesideAnotherStop(t *testing.T) {
	f := subFile(Subtitle{Index: 2, Codec: "ass", Default: true})
	f.Container = "ts"
	p := subDev
	p.Containers = []string{"mkv", "mp4"}
	r := Diagnose(f, p)
	if c := codes(r)[FindingContainer]; c.Remedy != RemedyReportOnly || !strings.Contains(c.Explain, "another problem too") {
		t.Fatalf("container: %+v", c)
	}
	if s, _ := subOf(r); s.Action != ActionMakeSRTSidecar {
		t.Fatalf("subtitle: %+v", s)
	}
}

// Like every fix, the sidecar needs evidence beyond the general rules: the
// rules alone give advice; an answer that names the subtitle format keeps it;
// an answer that names something else only turns it into advice.
func TestSubtitleBurnInNeedsEvidence(t *testing.T) {
	f := subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng", Default: true})
	if s, _ := subOf(judged(f, subDev, nil)); s.Remedy != RemedyAdvice || s.Explain != ExplainStaticOnly {
		t.Fatalf("rules only: %+v", s)
	}
	r := judged(f, subDev, []Forecast{answer("transcode", HDRNone, "SubtitleCodecNotSupported")})
	if s, _ := subOf(r); s.Remedy != RemedyLossy || s.Action != ActionMakeSRTSidecar || r.Provenance.Tier != TierForecast {
		t.Fatalf("named: %+v", r.Findings)
	}
	if s, _ := subOf(judged(f, subDev, []Forecast{answer("transcode", HDRNone, "VideoBitrateNotSupported")})); s.Remedy != RemedyAdvice || s.Action != "" {
		t.Fatalf("another reason: %+v", s)
	}
	if s, _ := subOf(judged(f, subDev, []Forecast{answer("play", HDRNone)})); s.Action != "" {
		t.Fatalf("the answer says it plays: %+v", s)
	}
}

// A forecast that names the subtitle format gives the finding for a file the
// rules did not judge (no flagged track, or a profile that does not say).
func TestSubtitleBurnInFromAForecast(t *testing.T) {
	one := subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng"})
	r := judged(one, dev, []Forecast{answer("transcode", HDRNone, "SubtitleCodecNotSupported")})
	s, ok := subOf(r)
	if !ok || s.Remedy != RemedyLossy || s.Action != ActionMakeSRTSidecar || r.Verdict != NoDirectPlay ||
		!strings.Contains(s.Reason, "(ASS, eng)") {
		t.Fatalf("%s %+v", r.Verdict, r.Findings)
	}
	if _, ok := codes(r)[FindingForecastNotDirect]; !ok {
		t.Fatalf("the answer is not listed: %+v", r.Findings)
	}
	// the file already has an SRT track of that language: pick it
	withSRT := subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng"}, Subtitle{Index: 3, Codec: "subrip", Language: "eng"})
	if s, _ := subOf(judged(withSRT, dev, []Forecast{answer("transcode", HDRNone, "SubtitleCodecNotSupported")})); s.Remedy != RemedyAdvice {
		t.Fatalf("with SRT: %+v", s)
	}
	// no ASS/SSA track: nothing the sidecar could be made from
	pgs := subFile(Subtitle{Index: 2, Codec: "pgssub", Language: "eng"})
	if _, ok := subOf(judged(pgs, dev, []Forecast{answer("transcode", HDRNone, "SubtitleCodecNotSupported")})); ok {
		t.Fatal("a finding for a PGS file")
	}
	// another reason only: no subtitle finding
	if _, ok := subOf(judged(one, dev, []Forecast{answer("transcode", HDRNone, "VideoCodecNotSupported")})); ok {
		t.Fatal("a finding without the subtitle reason")
	}
}

// Observed playback converted for the subtitles: the file's own tracks
// explain it, so the sidecar is offered where an unexplained transcode would
// withdraw every action; with several ASS tracks and none delivered it is
// report only.
func TestSubtitleBurnInFromObservedPlayback(t *testing.T) {
	obs := seen("Transcode", "1.0", day, "SubtitleCodecNotSupported")
	report := func(f File) Result {
		f.ItemID, f.SourceID = "i", "s"
		rs, _ := Report([]File{f}, dev, obs)
		return rs[0]
	}
	r := report(subFile(Subtitle{Index: 2, Codec: "ass", Language: "jpn"}))
	s, ok := subOf(r)
	if !ok || s.Remedy != RemedyLossy || s.Action != ActionMakeSRTSidecar || r.Verdict != NoDirectPlay ||
		r.Provenance.Tier != TierObservedThisFile {
		t.Fatalf("%s %+v", r.Verdict, r.Findings)
	}
	if r.Findings[0].Code != "observed_not_direct" || !strings.Contains(r.Findings[0].Explain, "subtitle format") {
		t.Fatalf("first finding: %+v", r.Findings[0])
	}
	two := report(subFile(Subtitle{Index: 2, Codec: "ass", Language: "jpn"}, Subtitle{Index: 3, Codec: "ass", Language: "eng"}))
	if s, _ := subOf(two); s.Remedy != RemedyReportOnly || s.Action != "" || !strings.Contains(s.Explain, "several ASS/SSA") ||
		two.Verdict != NoDirectPlay {
		t.Fatalf("two tracks: %s %+v", two.Verdict, two.Findings)
	}
	// the second track is delivered by default: that one is meant
	flagged := report(subFile(Subtitle{Index: 2, Codec: "ass", Language: "jpn"}, Subtitle{Index: 3, Codec: "ass", Language: "eng", Default: true}))
	if s, _ := subOf(flagged); s.Action != ActionMakeSRTSidecar || !strings.Contains(s.Reason, "eng") {
		t.Fatalf("flagged: %+v", flagged.Findings)
	}
	// another reason: still withdrawn
	other := subFile(Subtitle{Index: 2, Codec: "ass"})
	other.ItemID, other.SourceID = "i", "s"
	rs, _ := Report([]File{other}, dev, seen("Transcode", "1.0", day, "VideoBitrateNotSupported"))
	if _, ok := subOf(rs[0]); ok || rs[0].Verdict != Unknown {
		t.Fatalf("other reason: %s %+v", rs[0].Verdict, rs[0].Findings)
	}
}

// The server's reason names no track. It is pinned to the file's one ASS/SSA
// track when that is the delivered one, or when nothing but SRT is beside it;
// with another track that could have caused it the finding is report only and
// names that track, from an answer and from playback alike.
func TestSubtitleEvidenceIsPinnedToATrackOnlyWhenItCouldBeNoOther(t *testing.T) {
	ass := Subtitle{Index: 2, Codec: "ass", Language: "eng"}
	assDefault := ass
	assDefault.Default = true
	pgs := Subtitle{Index: 3, Codec: "pgssub", Language: "fre"}
	pgsDefault := pgs
	pgsDefault.Default = true
	for _, c := range []struct {
		name            string
		f               File
		remedy, explain string
	}{
		{"the only track", subFile(ass), RemedyLossy, "styling is lost"},
		{"SRT of another language beside it", subFile(ass, Subtitle{Index: 3, Codec: "subrip", Language: "fre", Default: true}), RemedyLossy, "styling is lost"},
		{"a forced SRT of its language beside it", subFile(ass, Subtitle{Index: 3, Codec: "subrip", Language: "eng", Forced: true}), RemedyLossy, "styling is lost"},
		{"delivered, a PGS track beside it", subFile(assDefault, pgs), RemedyLossy, "styling is lost"},
		{"not delivered, a PGS track beside it", subFile(ass, pgs), RemedyReportOnly, "(PGS, fre) is not SRT either"},
		{"a PGS track is the delivered one", subFile(ass, pgsDefault), RemedyReportOnly, "(PGS, fre) is not SRT either"},
		{"a separate ASS file beside it", subFile(ass, Subtitle{Index: 4, Codec: "ass", Language: "ger", External: true}), RemedyReportOnly, "(ASS, ger) is not SRT either"},
	} {
		c.f.ItemID, c.f.SourceID = "i", "s"
		seenRes, _ := Report([]File{c.f}, dev, seen("Transcode", "1.0", day, "SubtitleCodecNotSupported"))
		for from, r := range map[string]Result{
			"answer":   judged(c.f, dev, []Forecast{answer("transcode", HDRNone, "SubtitleCodecNotSupported")}),
			"playback": seenRes[0],
		} {
			s, ok := subOf(r)
			if !ok || s.Remedy != c.remedy || (s.Action != "") != (c.remedy == RemedyLossy) || !strings.Contains(s.Explain, c.explain) ||
				r.Verdict != NoDirectPlay {
				t.Errorf("%s, from %s: %s %+v", c.name, from, r.Verdict, r.Findings)
			}
		}
	}
}

// seenWith is a transcode that named the subtitle format while the track at
// index was on.
func seenWith(index int) Observation {
	o := seen("Transcode", "1.0", day, "SubtitleCodecNotSupported")
	o.SubtitleIndex = &index
	return o
}

// A playback that says which track was on settles which one the finding is
// about, whatever other tracks the file has; an index that is no ASS/SSA track
// inside the file leaves the finding as it is without one.
func TestSubtitleBurnInIsForTheTrackThatWasOn(t *testing.T) {
	eng := Subtitle{Index: 2, Codec: "ass", Language: "eng"}
	eng2 := Subtitle{Index: 3, Codec: "ass", Language: "eng"}
	engDefault := eng
	engDefault.Default = true
	pgs := Subtitle{Index: 4, Codec: "pgssub", Language: "fre"}
	srt := Subtitle{Index: 5, Codec: "subrip", Language: "ger"}
	outside := Subtitle{Index: 6, Codec: "ass", Language: "ger", External: true}
	for _, c := range []struct {
		name            string
		f               File
		on              int
		track           int // 0 = no track is named
		remedy, explain string
	}{
		{"two ASS of one language, the second on", subFile(eng, eng2), 3, 3, RemedyLossy, "styling is lost"},
		{"two ASS of one language, the first on", subFile(eng, eng2), 2, 2, RemedyLossy, "styling is lost"},
		{"an SSA track", subFile(eng, Subtitle{Index: 3, Codec: "ssa", Language: "eng"}), 3, 3, RemedyLossy, "made from the SSA track"},
		{"beside a PGS track", subFile(eng, pgs), 2, 2, RemedyLossy, "styling is lost"},
		{"beside a separate ASS file", subFile(eng, outside), 2, 2, RemedyLossy, "styling is lost"},
		{"another one is shown by default", subFile(engDefault, eng2), 3, 3, RemedyLossy, "styling is lost"},
		{"an SRT with its words is there", subFile(eng, eng2, Subtitle{Index: 5, Codec: "subrip", Language: "eng"}), 3, 3, RemedyAdvice, "inside the file"},
		{"not in the file's list", subFile(eng, eng2), 9, 0, RemedyReportOnly, "several ASS/SSA"},
		{"a separate file", subFile(eng, outside), 6, 0, RemedyReportOnly, "(ASS, ger) is not SRT either"},
		{"a PGS track", subFile(eng, pgs), 4, 0, RemedyReportOnly, "(PGS, fre) is not SRT either"},
		{"an SRT track, the one ASS beside it", subFile(eng, srt), 5, 0, RemedyLossy, "styling is lost"},
	} {
		c.f.ItemID, c.f.SourceID = "i", "s"
		rs, _ := Report([]File{c.f}, dev, seenWith(c.on))
		s, ok := subOf(rs[0])
		if !ok || s.Remedy != c.remedy || (s.Action == ActionMakeSRTSidecar) != (c.remedy == RemedyLossy) ||
			!strings.Contains(s.Explain, c.explain) || rs[0].Verdict != NoDirectPlay {
			t.Errorf("%s: %s %+v", c.name, rs[0].Verdict, rs[0].Findings)
			continue
		}
		if c.track == 0 {
			if s.SubtitleTrack != nil {
				t.Errorf("%s: names %+v", c.name, s.SubtitleTrack)
			}
			continue
		}
		if s.SubtitleTrack == nil || s.SubtitleTrack.Index != c.track || s.SubtitleTrack.Language != "eng" {
			t.Errorf("%s: track %+v, want %d", c.name, s.SubtitleTrack, c.track)
		}
		if c.remedy != RemedyLossy {
			continue
		}
		if got, ok := FixSubtitle(rs[0]); !ok || got.Index != c.track || !SameTrack(FixTrack(rs[0]), s.SubtitleTrack) {
			t.Errorf("%s: the fix is for %+v", c.name, got)
		}
	}
}

// The index counts only on a transcode that named the subtitle format.
func TestASubtitleTrackThatWasNotTheCauseGivesNoFinding(t *testing.T) {
	f := subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng"}, Subtitle{Index: 3, Codec: "ass", Language: "eng"})
	f.ItemID, f.SourceID = "i", "s"
	o := seenWith(3)
	o.Reasons = []string{"VideoBitrateNotSupported"}
	rs, _ := Report([]File{f}, dev, o)
	if _, ok := subOf(rs[0]); ok {
		t.Fatalf("another reason: %+v", rs[0].Findings)
	}
	o = seenWith(3)
	o.Method, o.Reasons = "DirectPlay", nil
	rs, _ = Report([]File{f}, dev, o)
	if _, ok := subOf(rs[0]); ok || rs[0].Verdict != DirectPlay {
		t.Fatalf("played directly: %s %+v", rs[0].Verdict, rs[0].Findings)
	}
}

// The playback's track replaces what the rules or the server's answer said:
// made once, and kept as it was when it is already about that track.
func TestTheTrackThatWasOnReplacesAnEarlierSubtitleFinding(t *testing.T) {
	only := func(r Result) Finding {
		t.Helper()
		var out []Finding
		for _, f := range r.Findings {
			if f.Code == FindingSubtitleBurnIn {
				out = append(out, f)
			}
		}
		if len(out) != 1 {
			t.Fatalf("%d subtitle findings: %+v", len(out), r.Findings)
		}
		return out[0]
	}
	named := []Forecast{answer("transcode", HDRNone, "SubtitleCodecNotSupported")}
	eng := Subtitle{Index: 2, Codec: "ass", Language: "eng"}
	ger := Subtitle{Index: 3, Codec: "ass", Language: "ger"}

	// the answer could not say which of the two
	if f := only(judged(subFile(eng, ger), dev, named, seenWith(3))); f.Action != ActionMakeSRTSidecar || f.SubtitleTrack == nil ||
		f.SubtitleTrack.Index != 3 || !strings.Contains(f.Reason, "(ASS, ger, track 3 of the file)") {
		t.Fatalf("which one: %+v", f)
	}
	// the rules judged the default track
	eng.Default = true
	if f := only(judged(subFile(eng, ger), subDev, named, seenWith(3))); f.Action != ActionMakeSRTSidecar || f.SubtitleTrack == nil || f.SubtitleTrack.Index != 3 {
		t.Fatalf("another than the default: %+v", f)
	}
	if f := only(judged(subFile(eng, ger), subDev, named, seenWith(2))); f.Action != ActionMakeSRTSidecar || f.SubtitleTrack != nil {
		t.Fatalf("the default itself: %+v", f)
	}
	// the one that was on needs nothing made: that is the advice, not a sidecar
	// for the default one, which nobody was seen turning on
	withSRT := subFile(eng, ger, Subtitle{Index: 4, Codec: "subrip", Language: "ger"})
	if f := only(judged(withSRT, subDev, named, seenWith(3))); f.Remedy != RemedyAdvice || f.Action != "" ||
		!SameTrack(f.SubtitleTrack, &SubtitleTrack{Index: 3, Language: "ger"}) || !strings.Contains(f.Explain, "already an SRT subtitle track") {
		t.Fatalf("an SRT for the one that was on: %+v", f)
	}
}

// A playback last seen before the file was modified had another file on: its
// track number is not read into this one, and the question is asked again.
func TestThePlaybacksTrackEndsWithItsFile(t *testing.T) {
	for _, c := range []struct {
		name  string
		mtime int64
		named bool
	}{
		{"not known", 0, true},
		{"before the playback", day.Unix() - 60, true},
		{"the same second", day.Unix(), true},
		{"after the playback", day.Unix() + 1, false},
	} {
		f := subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng"}, Subtitle{Index: 3, Codec: "ass", Language: "eng"})
		f.MTime = c.mtime
		s, ok := subOf(judged(f, dev, nil, seenWith(3)))
		if !ok || (s.SubtitleTrack != nil) != c.named || (s.Action == ActionMakeSRTSidecar) != c.named || (len(s.SubtitleChoices) == 2) == c.named {
			t.Errorf("modified %s: %+v", c.name, s)
		}
	}
	// a newer playback of the file as it is now still counts
	f := subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng"}, Subtitle{Index: 3, Codec: "ass", Language: "eng"})
	f.MTime = day.Unix() + 60
	now := seenWith(2)
	now.DeviceID, now.LastSeen = "another", day.Add(time.Hour)
	if s, _ := subOf(judged(f, dev, nil, seenWith(3), now)); s.SubtitleTrack == nil || s.SubtitleTrack.Index != 2 {
		t.Errorf("played again: %+v", s)
	}
}

// This service's own SRT stands in only for the track it was made from. For
// another track of its language and forced flag nothing is offered, since the
// file would get the same name, and the finding says which track it is from.
func TestAnOwnSRTCountsOnlyForItsTrack(t *testing.T) {
	eng := Subtitle{Index: 2, Codec: "ass", Language: "eng"}
	eng2 := Subtitle{Index: 3, Codec: "ass", Language: "eng"}
	ger := Subtitle{Index: 4, Codec: "ass", Language: "ger"}
	fra := Subtitle{Index: 2, Codec: "ass", Language: "fra"}
	outside := Subtitle{Index: 2, Codec: "ass", Language: "eng", External: true}
	engDefault, engForced := eng, eng2
	engDefault.Default, engForced.Forced = true, true
	own := func(from *SubtitleTrack) Subtitle {
		return Subtitle{Codec: "subrip", Language: "eng", External: true, Own: true, OwnTrack: from}
	}
	second := own(&SubtitleTrack{Index: 2, Language: "eng"})
	ownForced := own(nil)
	ownForced.Forced = true
	ownFre := own(&SubtitleTrack{Index: 2, Language: "fre"})
	ownFre.Language = "fre"
	theirs := Subtitle{Codec: "subrip", Language: "eng", External: true}
	const made, other = "This service already made", "made by this service from another subtitle track of the film"
	for _, c := range []struct {
		name            string
		f               File
		t               Subtitle
		remedy, explain string
	}{
		{"its track", subFile(eng, eng2, second), eng, RemedyAdvice, made},
		{"its track, the language's other code", subFile(fra, ownFre), fra, RemedyAdvice, made},
		{"another of its language", subFile(eng, eng2, second), eng2, RemedyReportOnly, other + " (track 2 of the file)"},
		{"another language", subFile(eng, ger, second), ger, RemedyLossy, "styling is lost"},
		{"another forced flag", subFile(eng, engForced, second), engForced, RemedyLossy, "styling is lost"},
		{"a person's SRT beside it", subFile(eng, eng2, second, theirs), eng2, RemedyAdvice, "already an SRT subtitle track"},
		{"no track named, the flags' one", subFile(engDefault, eng2, own(nil)), engDefault, RemedyAdvice, made},
		{"no track named, another", subFile(engDefault, eng2, own(nil)), eng2, RemedyReportOnly, other + ", so"},
		{"no track named, its own forced file listed first", subFile(ownForced, eng, engForced), engForced, RemedyAdvice, made},
		{"a separate file", subFile(eng, outside, second), outside, RemedyReportOnly, explainSubtitleExternal},
	} {
		fd := subtitleFinding(c.f, c.t, "r")
		if fd.Remedy != c.remedy || !strings.Contains(fd.Explain, c.explain) || (fd.Action != "") != (c.remedy == RemedyLossy) {
			t.Errorf("%s: %+v", c.name, fd)
		}
	}
}

// A file analysis's refusal closes the sidecar only for the track it read.
func TestSubtitleGateAsksAboutTheFindingsTrack(t *testing.T) {
	f := subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng"}, Subtitle{Index: 3, Codec: "ass", Language: "eng"})
	for refused, offered := range map[int]bool{2: true, 3: false} {
		rs := []Result{judged(f, dev, nil, seenWith(3))}
		OfferFixes(rs, []Gate{SubtitleGate(true, func(_ File, track *SubtitleTrack) string {
			if track != nil && track.Index == refused {
				return "not this one"
			}
			return ""
		})})
		if s, _ := subOf(rs[0]); (s.Action == ActionMakeSRTSidecar) != offered || strings.Contains(s.Explain, "not this one") == offered {
			t.Errorf("track %d refused: %+v", refused, s)
		}
	}
}

// The rules found the burn-in, the forecast agreed and playback confirmed
// it: the finding stays, made once.
func TestSubtitleBurnInConfirmedByPlayback(t *testing.T) {
	f := subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng", Default: true})
	r := judged(f, subDev, []Forecast{answer("transcode", HDRNone, "SubtitleCodecNotSupported")},
		seen("Transcode", "1.0", day, "SubtitleCodecNotSupported"))
	n := 0
	for _, x := range r.Findings {
		if x.Code == FindingSubtitleBurnIn {
			n++
			if x.Action != ActionMakeSRTSidecar {
				t.Fatalf("%+v", x)
			}
		}
	}
	if n != 1 || r.Provenance.Tier != TierObservedThisFile {
		t.Fatalf("%d findings, tier %d: %+v", n, r.Provenance.Tier, r.Findings)
	}
}

// A finding only the answer gave is withdrawn when the file was seen playing
// directly: what was seen on the device decides.
func TestSubtitleBurnInFromAnAnswerYieldsToDirectPlayback(t *testing.T) {
	f := subFile(Subtitle{Index: 2, Codec: "ass", Language: "eng"})
	r := judged(f, dev, []Forecast{answer("transcode", HDRNone, "SubtitleCodecNotSupported")}, seen("DirectPlay", "1.0", day))
	s, ok := subOf(r)
	if !ok || s.Remedy != RemedyNone || s.Action != "" || r.Verdict != DirectPlay {
		t.Fatalf("%s %+v", r.Verdict, r.Findings)
	}
}

// Subtitle codecs are normalised like the others, and the slice is copied.
func TestNormalizeNamesSubtitles(t *testing.T) {
	in := File{Subtitles: []Subtitle{{Codec: " ASS "}}}
	out := NormalizeNames(in)
	if out.Subtitles[0].Codec != "ass" || in.Subtitles[0].Codec != " ASS " {
		t.Fatalf("%+v %+v", out.Subtitles, in.Subtitles)
	}
}

func TestSubtitleBlocksDirectPlayInTheChoice(t *testing.T) {
	if !blocking[FindingSubtitleBurnIn] {
		t.Fatal("subtitle_burn_in is not a blocking finding")
	}
}
